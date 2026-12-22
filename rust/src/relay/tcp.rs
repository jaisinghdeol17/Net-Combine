//! One TCP connection: a small TCP endpoint facing Windows, joined to a socket on a real link.
//!
//! Every connection has its own endpoint and task, so thousands of them don't slow each other
//! down and all processor cores are used.
use super::packet;
use super::{Dialed, FlowGuard, MTU, Relay, Sink};
use crate::apps::{Flow, Proto};
use crate::win::socket::connect_tcp;
use smoltcp::iface::{Config, Interface, PollIngressSingleResult, PollResult, SocketSet, SocketStorage};
use smoltcp::phy::{Checksum, ChecksumCapabilities, Device, DeviceCapabilities, Medium, RxToken, TxToken};
use smoltcp::socket::tcp::{Socket, SocketBuffer, State};
use smoltcp::time::Instant as NetInstant;
use smoltcp::wire::{HardwareAddress, IpCidr};
use std::hash::{BuildHasher, RandomState};
use std::io::ErrorKind::{Interrupted, WouldBlock};
use std::net::SocketAddrV4;
use std::sync::Arc;
use std::time::Duration;
use tokio::io::AsyncWriteExt;
use tokio::net::TcpStream;
use tokio::sync::mpsc;
use tokio::time::Instant;

/// Per direction. It only has to cover the trip to Windows and back, well under a millisecond;
/// the real link's own socket does the long-distance buffering.
const BUFFER: usize = 256 * 1024;
/// How long to wait for a reply once the app has finished sending. Counted from the last data,
/// so a long reply is never cut short.
const REPLY_WAIT: Duration = Duration::from_secs(120);
/// How long an app may keep a connection its server has already closed.
const CLOSE_WAIT: Duration = Duration::from_secs(10);

/// The endpoint's network card: packets in from the queue, out to the virtual adapter.
struct Wire {
    incoming: Option<Box<[u8]>>,
    sink: Arc<dyn Sink>,
}

struct Rx(Box<[u8]>);
struct Tx<'a>(&'a dyn Sink);

impl RxToken for Rx {
    fn consume<R, F: FnOnce(&[u8]) -> R>(self, f: F) -> R {
        f(&self.0)
    }
}

impl TxToken for Tx<'_> {
    fn consume<R, F: FnOnce(&mut [u8]) -> R>(self, len: usize, f: F) -> R {
        let (mut f, mut out) = (Some(f), None);
        self.0.send(len, &mut |b| out = f.take().map(|f| f(b)));
        out.expect("a sink always has the packet written")
    }
}

impl Device for Wire {
    type RxToken<'a> = Rx;
    type TxToken<'a> = Tx<'a>;

    fn receive(&mut self, _: NetInstant) -> Option<(Rx, Tx<'_>)> {
        let p = self.incoming.take()?;
        Some((Rx(p), Tx(&*self.sink)))
    }

    fn transmit(&mut self, _: NetInstant) -> Option<Tx<'_>> {
        Some(Tx(&*self.sink))
    }

    fn capabilities(&self) -> DeviceCapabilities {
        let mut c = DeviceCapabilities::default();
        c.medium = Medium::Ip;
        c.max_transmission_unit = MTU;
        // Packets come from this PC's memory, so only outgoing checksums need work.
        c.checksum = ChecksumCapabilities::ignored();
        c.checksum.ipv4 = Checksum::Tx;
        c.checksum.tcp = Checksum::Tx;
        c
    }
}

struct Endpoint {
    wire: Wire,
    iface: Interface,
    sockets: SocketSet<'static>,
    handle: smoltcp::iface::SocketHandle,
    start: Instant,
}

impl Endpoint {
    fn new(dst: SocketAddrV4, sink: Arc<dyn Sink>) -> Self {
        let mut wire = Wire { incoming: None, sink };
        let mut config = Config::new(HardwareAddress::Ip);
        config.random_seed = RandomState::new().hash_one(dst);
        let mut iface = Interface::new(config, &mut wire, NetInstant::ZERO);
        iface.update_ip_addrs(|a| a.push(IpCidr::new((*dst.ip()).into(), 32)).expect("room for one address"));
        iface.routes_mut().add_default_ipv4_route(*dst.ip()).expect("room for one route");
        let buffer = || SocketBuffer::new(vec![0; BUFFER]);
        let mut socket = Socket::new(buffer(), buffer());
        socket.set_nagle_enabled(false);
        socket.set_ack_delay(None);
        socket.listen((*dst.ip(), dst.port())).expect("the port is never zero");
        let mut sockets = SocketSet::new(vec![SocketStorage::EMPTY]);
        let handle = sockets.add(socket);
        Self { wire, iface, sockets, handle, start: Instant::now() }
    }

    fn now(&self) -> NetInstant {
        NetInstant::from_micros(self.start.elapsed().as_micros() as i64)
    }

    fn socket(&mut self) -> &mut Socket<'static> {
        self.sockets.get_mut(self.handle)
    }

    fn receive(&mut self, packet: Box<[u8]>) {
        self.wire.incoming = Some(packet);
        let now = self.now();
        while self.iface.poll_ingress_single(now, &mut self.wire, &mut self.sockets) != PollIngressSingleResult::None {}
    }

    /// Sends everything that may be sent now.
    fn transmit(&mut self) {
        let now = self.now();
        while self.iface.poll_egress(now, &mut self.wire, &mut self.sockets) != PollResult::None {}
    }

    fn next_timer(&mut self) -> Option<Duration> {
        let now = self.now();
        self.iface.poll_delay(now, &self.sockets).map(Into::into)
    }
}

pub(super) async fn run(
    relay: Arc<Relay>,
    _guard: FlowGuard,
    packets: mpsc::Receiver<Box<[u8]>>,
    src: SocketAddrV4,
    dst: SocketAddrV4,
    syn: Box<[u8]>,
) {
    let connect = |link, timeout| async move { connect_tcp(&link, dst, timeout).await };
    // Windows is only told "connected" once a real link is.
    let Some(Dialed { conn, flow, mut cut }) = relay.dial(Proto::Tcp, src, dst, connect).await else {
        if let Some(p) = packet::parse(&syn) {
            relay.refuse(&syn, &p);
        }
        return;
    };
    let mut end = Endpoint::new(dst, relay.parts.sink.clone());
    end.receive(syn);
    end.transmit();
    tokio::select! {
        () = join(&mut end, conn, packets, &flow) => {}
        () = cut.wait() => {}
    }
    if end.socket().is_open() && end.socket().state() != State::TimeWait {
        end.socket().abort();
        end.transmit();
    }
}

/// Moves data both ways until the connection ends.
async fn join(end: &mut Endpoint, mut remote: TcpStream, mut packets: mpsc::Receiver<Box<[u8]>>, flow: &Flow) {
    let (mut app_done, mut server_done) = (false, false);
    let mut last_data = Instant::now();
    let mut busy_rounds = 0;
    loop {
        let mut moved = false;
        for _ in 0..super::FLOW_QUEUE {
            match packets.try_recv() {
                Ok(p) => {
                    end.receive(p);
                    moved = true;
                }
                Err(mpsc::error::TryRecvError::Empty) => break,
                Err(mpsc::error::TryRecvError::Disconnected) => return,
            }
        }

        // App to server, straight from the endpoint's buffer.
        while !app_done && end.socket().can_recv() {
            match end.socket().recv(|b| match remote.try_write(b) {
                Ok(n) => (n, Ok(n)),
                Err(e) => (0, Err(e)),
            }) {
                Ok(Ok(n)) => {
                    flow.sent(n);
                    moved = true;
                }
                Ok(Err(e)) if matches!(e.kind(), WouldBlock | Interrupted) => break,
                _ => return,
            }
        }
        match end.socket().state() {
            State::Closed | State::TimeWait => return,
            State::CloseWait | State::LastAck | State::Closing if !app_done && !end.socket().can_recv() => {
                app_done = true;
                last_data = Instant::now();
                if remote.shutdown().await.is_err() {
                    return;
                }
            }
            _ => {}
        }

        // Server to app, straight into the endpoint's buffer.
        while !server_done && end.socket().can_send() {
            match end.socket().send(|b| match remote.try_read(b) {
                Ok(n) => (n, Ok(n)),
                Err(e) => (0, Err(e)),
            }) {
                Ok(Ok(0)) => {
                    server_done = true;
                    last_data = Instant::now();
                    end.socket().close();
                }
                Ok(Ok(n)) => {
                    flow.received(n);
                    moved = true;
                }
                Ok(Err(e)) if matches!(e.kind(), WouldBlock | Interrupted) => break,
                _ => return,
            }
        }
        end.transmit();

        if moved {
            last_data = Instant::now();
            busy_rounds += 1;
            if busy_rounds < 32 {
                continue;
            }
            busy_rounds = 0;
            tokio::task::yield_now().await; // let other connections have a turn
            continue;
        }
        busy_rounds = 0;

        let limit = match (app_done, server_done) {
            (_, true) => Some(CLOSE_WAIT),
            (true, false) => Some(REPLY_WAIT),
            _ => None,
        };
        let give_up = limit.map(|l| last_data + l);
        let timer = end.next_timer().map(|d| Instant::now() + d);
        let wake = [give_up, timer].into_iter().flatten().min();
        let want_read = !server_done && end.socket().can_send();
        let want_write = !app_done && end.socket().can_recv();
        tokio::select! {
            p = packets.recv() => match p {
                Some(p) => end.receive(p),
                None => return,
            },
            r = remote.readable(), if want_read => if r.is_err() { return },
            r = remote.writable(), if want_write => if r.is_err() { return },
            () = tokio::time::sleep_until(wake.unwrap_or_else(Instant::now)), if wake.is_some() => {
                if give_up.is_some_and(|g| Instant::now() >= g) {
                    return;
                }
            }
        }
    }
}
