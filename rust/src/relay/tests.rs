//! Plays the part of Windows: a second TCP/IP stack talks to the relay in raw packets, and the
//! relay reaches real servers on this PC.
use super::*;
use crate::model::{AdapterInfo, Mode};
use smoltcp::iface::{Config, Interface, SocketHandle, SocketSet};
use smoltcp::phy::{Device, DeviceCapabilities, Medium, RxToken, TxToken};
use smoltcp::socket::tcp::{Socket, SocketBuffer, State};
use smoltcp::time::Instant as NetInstant;
use smoltcp::wire::{HardwareAddress, IpCidr};
use std::collections::VecDeque;
use std::io::{Read, Write};
use std::net::{Shutdown, SocketAddr, TcpListener, TcpStream, UdpSocket};
use std::time::Instant;

const LINK: u32 = 1;

#[derive(Default)]
struct Queue(Mutex<VecDeque<Vec<u8>>>);

impl Sink for Queue {
    fn send(&self, len: usize, fill: &mut dyn FnMut(&mut [u8])) {
        let mut p = vec![0; len];
        fill(&mut p);
        self.0.lock().unwrap().push_back(p);
    }
}

struct Quiet;
impl Events for Quiet {
    fn log(&self, _: &'static str, _: String) {}
}

struct Card {
    relay: Arc<Relay>,
    queue: Arc<Queue>,
}
struct Rx(Vec<u8>);
struct Tx(Arc<Relay>);

impl RxToken for Rx {
    fn consume<R, F: FnOnce(&[u8]) -> R>(self, f: F) -> R {
        f(&self.0)
    }
}
impl TxToken for Tx {
    fn consume<R, F: FnOnce(&mut [u8]) -> R>(self, len: usize, f: F) -> R {
        let mut p = vec![0; len];
        let r = f(&mut p);
        self.0.handle(&p);
        r
    }
}
impl Device for Card {
    type RxToken<'a> = Rx;
    type TxToken<'a> = Tx;
    fn receive(&mut self, _: NetInstant) -> Option<(Rx, Tx)> {
        let p = self.queue.0.lock().unwrap().pop_front()?;
        Some((Rx(p), Tx(self.relay.clone())))
    }
    fn transmit(&mut self, _: NetInstant) -> Option<Tx> {
        Some(Tx(self.relay.clone()))
    }
    fn capabilities(&self) -> DeviceCapabilities {
        let mut c = DeviceCapabilities::default();
        c.medium = Medium::Ip;
        c.max_transmission_unit = MTU;
        c
    }
}

struct Windows {
    _rt: tokio::runtime::Runtime,
    card: Card,
    iface: Interface,
    sockets: SocketSet<'static>,
    start: Instant,
}

impl Windows {
    fn new() -> Self {
        let rt = tokio::runtime::Builder::new_multi_thread().enable_all().build().unwrap();
        let ip = Some(Ipv4Addr::LOCALHOST);
        let balancer = Arc::new(Balancer::new(Mode::Auto));
        balancer.sync_adapters(vec![AdapterInfo { if_index: LINK, ipv4: ip, gateway: ip, up: true, ..Default::default() }]);
        balancer.set_health(LINK, Ok(1));
        let queue = Arc::new(Queue::default());
        let relay = Relay::new(
            Parts {
                balancer,
                links: Arc::default(),
                dns_cache: Arc::new(Cache::new()),
                apps: Arc::default(),
                events: Arc::new(Quiet),
                sink: queue.clone(),
                allow_loopback: true,
            },
            rt.handle().clone(),
        );
        let mut card = Card { relay, queue };
        let mut iface = Interface::new(Config::new(HardwareAddress::Ip), &mut card, NetInstant::ZERO);
        iface.update_ip_addrs(|a| a.push(IpCidr::new(TUNNEL_IP.into(), 24)).unwrap());
        iface.routes_mut().add_default_ipv4_route(TUNNEL_IP).unwrap();
        Self { _rt: rt, card, iface, sockets: SocketSet::new(vec![]), start: Instant::now() }
    }

    fn connect(&mut self, to: SocketAddr, port: u16) -> SocketHandle {
        let SocketAddr::V4(to) = to else { panic!() };
        let buf = || SocketBuffer::new(vec![0; 1 << 20]);
        let mut s = Socket::new(buf(), buf());
        s.set_nagle_enabled(false);
        s.set_ack_delay(None);
        s.connect(self.iface.context(), (*to.ip(), to.port()), port).unwrap();
        self.sockets.add(s)
    }

    fn socket(&mut self, h: SocketHandle) -> &mut Socket<'static> {
        self.sockets.get_mut(h)
    }

    fn poll(&mut self) {
        let now = NetInstant::from_micros(self.start.elapsed().as_micros() as i64);
        self.iface.poll(now, &mut self.card, &mut self.sockets);
    }

    /// Runs the network until `done`.
    fn until(&mut self, what: &str, secs: u64, mut done: impl FnMut(&mut Self) -> bool) {
        let end = Instant::now() + Duration::from_secs(secs);
        loop {
            self.poll();
            if done(self) {
                self.poll();
                return;
            }
            assert!(Instant::now() < end, "timed out: {what}");
            if self.card.queue.0.lock().unwrap().is_empty() {
                std::thread::sleep(Duration::from_micros(50));
            }
        }
    }

    fn open(&mut self, to: SocketAddr, port: u16) -> SocketHandle {
        let h = self.connect(to, port);
        self.until("connect", 5, |w| w.socket(h).may_send());
        h
    }

    /// Reads until the server ends the connection.
    fn read_all(&mut self, h: SocketHandle, secs: u64) -> Vec<u8> {
        let mut out = Vec::new();
        self.until("read to the end", secs, |w| {
            let s = w.socket(h);
            while s.can_recv() {
                s.recv(|b| (b.len(), out.extend_from_slice(b))).unwrap();
            }
            !s.may_recv()
        });
        out
    }

    fn no_flows_left(&mut self, secs: u64) {
        self.until("connections forgotten", secs, |w| w.card.relay.flow_count() == 0);
        self.until("connections uncounted", 2, |w| w.card.relay.parts.balancer.snapshot().active_conns == 0);
    }
}

fn server(f: impl Fn(TcpStream) + Send + Sync + 'static) -> SocketAddr {
    let l = TcpListener::bind("127.0.0.1:0").unwrap();
    let at = l.local_addr().unwrap();
    let f = Arc::new(f);
    std::thread::spawn(move || {
        for s in l.incoming().flatten() {
            let f = f.clone();
            std::thread::spawn(move || f(s));
        }
    });
    at
}

fn echo_server() -> SocketAddr {
    server(|mut s| {
        let mut b = [0; 65536];
        while let Ok(n @ 1..) = s.read(&mut b) {
            if s.write_all(&b[..n]).is_err() {
                return;
            }
        }
    })
}

fn pattern(len: usize) -> Vec<u8> {
    (0..len as u32).map(|i| (i.wrapping_mul(2_654_435_761) >> 24) as u8).collect()
}

#[test]
fn data_arrives_intact_both_ways() {
    let mut w = Windows::new();
    let h = w.open(echo_server(), 5000);
    let data = pattern(20_000_000);
    let (mut sent, mut got) = (0, Vec::with_capacity(data.len()));
    w.until("echo", 40, |w| {
        let s = w.socket(h);
        if sent < data.len() && s.can_send() {
            sent += s.send_slice(&data[sent..]).unwrap();
        }
        while s.can_recv() {
            s.recv(|b| (b.len(), got.extend_from_slice(b))).unwrap();
        }
        got.len() == data.len()
    });
    assert!(got == data);
    let snap = w.card.relay.parts.balancer.snapshot();
    assert_eq!((snap.rx_bytes, snap.tx_bytes), (20_000_000, 20_000_000));
    w.socket(h).close();
    w.no_flows_left(5);
}

/// The Go version cut replies off 5 seconds after the app finished sending.
#[test]
fn a_slow_reply_after_the_app_stops_sending_is_complete() {
    let at = server(|mut s| {
        let mut question = Vec::new();
        s.read_to_end(&mut question).unwrap();
        for b in question {
            std::thread::sleep(Duration::from_secs(1));
            s.write_all(&[b]).unwrap();
        }
    });
    let mut w = Windows::new();
    let h = w.open(at, 5000);
    w.socket(h).send_slice(b"8 bytes!").unwrap();
    w.socket(h).close();
    assert_eq!(w.read_all(h, 15), b"8 bytes!");
    w.no_flows_left(3);
}

#[test]
fn an_app_may_keep_sending_after_the_server_stops() {
    let (tx, rx) = std::sync::mpsc::channel();
    let at = server(move |mut s| {
        s.write_all(b"bye").unwrap();
        s.shutdown(Shutdown::Write).unwrap();
        let mut rest = Vec::new();
        s.read_to_end(&mut rest).unwrap();
        tx.send(rest).unwrap();
    });
    let mut w = Windows::new();
    let h = w.open(at, 5000);
    assert_eq!(w.read_all(h, 5), b"bye");
    let data = pattern(500_000);
    let mut sent = 0;
    w.until("send", 5, |w| {
        sent += w.socket(h).send_slice(&data[sent..]).unwrap();
        sent == data.len()
    });
    w.socket(h).close();
    w.no_flows_left(5);
    assert!(rx.recv_timeout(Duration::from_secs(5)).unwrap() == data);
}

#[test]
fn a_refused_connection_fails_at_once() {
    let dead = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap();
    let mut w = Windows::new();
    let h = w.connect(dead, 5000);
    w.until("refusal", 6, |w| w.socket(h).state() == State::Closed);
    w.no_flows_left(2);
    let link = &w.card.relay.parts.balancer.snapshot().adapters[0];
    assert_eq!(link.failed_conns, 0, "a server that refuses is not the link's fault");
}

#[test]
fn a_link_that_fails_where_another_works_is_blamed() {
    let w = Windows::new();
    let relay = w.card.relay.clone();
    let bal = &relay.parts.balancer;
    let link = |if_index, ip: [u8; 4]| AdapterInfo {
        if_index,
        name: format!("Link {if_index}"),
        ipv4: Some(ip.into()),
        gateway: Some(ip.into()),
        up: true,
        ..Default::default()
    };
    bal.sync_adapters(vec![link(LINK, [127, 0, 0, 1]), link(LINK + 1, [127, 0, 0, 2])]);
    bal.set_health(LINK, Ok(1));
    bal.set_health(LINK + 1, Ok(1));
    let src = "10.99.0.1:1".parse().unwrap();
    let dst = "10.99.0.2:80".parse().unwrap();
    let opened = w._rt.block_on(async {
        let mut on = Vec::new();
        for _ in 0..4 {
            let d = relay.dial(crate::apps::Proto::Tcp, src, dst, |l: AdapterInfo, _| async move {
                if l.if_index == LINK { Ok(l.if_index) } else {
                    Err(crate::win::socket::DialError { source: std::io::ErrorKind::TimedOut.into(), address_gone: false })
                }
            });
            on.push(d.await.map(|d| d.conn));
        }
        on
    });
    assert_eq!(opened, [Some(LINK); 4], "every connection falls over to the working link");
    let failed: Vec<_> = bal.snapshot().adapters.iter().map(|a| a.failed_conns).collect();
    assert!(failed[0] == 0 && failed[1] > 0, "{failed:?}");
}

#[test]
fn a_server_reset_reaches_the_app() {
    let at = server(|s| {
        socket2::SockRef::from(&s).set_linger(Some(Duration::ZERO)).unwrap();
        std::thread::sleep(Duration::from_millis(100));
    });
    let mut w = Windows::new();
    let h = w.open(at, 5000);
    w.until("reset", 3, |w| w.socket(h).state() == State::Closed);
    w.no_flows_left(2);
}

#[test]
fn switching_a_link_off_ends_its_connections() {
    let mut w = Windows::new();
    let h = w.open(echo_server(), 5000);
    let relay = w.card.relay.clone();
    relay.parts.balancer.set_enabled(LINK, false);
    relay.parts.links.cut(LINK);
    w.until("cut", 2, |w| w.socket(h).state() == State::Closed);
    w.no_flows_left(2);
}

#[test]
fn a_port_can_be_reused_straight_away() {
    let mut w = Windows::new();
    let at = echo_server();
    for i in 0..20u8 {
        let h = w.open(at, 5000);
        w.socket(h).send_slice(&[i]).unwrap();
        w.until("reply", 2, |w| w.socket(h).can_recv());
        let mut b = [0];
        w.socket(h).recv_slice(&mut b).unwrap();
        assert_eq!(b, [i]);
        // Odd rounds vanish without a goodbye, like an app that crashed.
        if i % 2 == 0 {
            w.socket(h).abort();
            w.poll();
        }
        w.sockets.remove(h);
    }
}

#[test]
fn five_hundred_connections_at_once() {
    let mut w = Windows::new();
    let at = echo_server();
    let all: Vec<_> = (0..500).map(|i| w.connect(at, 6000 + i)).collect();
    w.until("all connected", 20, |w| all.iter().all(|h| w.sockets.get::<Socket>(*h).may_send()));
    for (i, h) in all.iter().enumerate() {
        w.socket(*h).send_slice(&(i as u32).to_be_bytes()).unwrap();
    }
    w.until("all answered", 20, |w| all.iter().all(|h| w.sockets.get::<Socket>(*h).recv_queue() == 4));
    for (i, h) in all.iter().enumerate() {
        let mut b = [0; 4];
        w.socket(*h).recv_slice(&mut b).unwrap();
        assert_eq!(u32::from_be_bytes(b), i as u32);
        w.socket(*h).close();
    }
    w.no_flows_left(10);
}

#[test]
fn udp_goes_out_and_back_at_any_size() {
    let srv = UdpSocket::bind("127.0.0.1:0").unwrap();
    let SocketAddr::V4(at) = srv.local_addr().unwrap() else { panic!() };
    std::thread::spawn(move || {
        let mut b = [0; 65536];
        while let Ok((n, from)) = srv.recv_from(&mut b) {
            srv.send_to(&b[..n], from).unwrap();
        }
    });
    let w = Windows::new();
    let me = SocketAddrV4::new(TUNNEL_IP, 7000);
    for size in [1, 1200, 1472, 5000] {
        let data = pattern(size);
        for p in packet::udp(me, at, &data, MTU, 9) {
            w.card.relay.handle(&p);
        }
        let mut whole = Reassembler::default();
        let end = Instant::now() + Duration::from_secs(3);
        let reply = loop {
            assert!(Instant::now() < end, "no reply to {size} bytes");
            let Some(raw) = w.card.queue.0.lock().unwrap().pop_front() else { continue };
            let p = packet::parse(&raw).unwrap();
            if p.fragment.is_none() {
                assert_eq!(p.endpoints().unwrap(), (at, me));
                break p.udp_payload().unwrap().to_vec();
            }
            if let Some(b) = whole.add(&p) {
                break b[8..].to_vec();
            }
        };
        assert!(reply == data);
    }
    assert_eq!(w.card.relay.flow_count(), 1);
}

/// `cargo test --release relay_speed -- --ignored --nocapture`
#[test]
#[ignore = "a measurement, not a check"]
fn relay_speed() {
    let sink = server(|mut s| {
        let mut b = vec![0; 1 << 20];
        let mut total = 0u64;
        while let Ok(n @ 1..) = s.read(&mut b) {
            total += n as u64;
        }
        let _ = s.write_all(&total.to_be_bytes());
    });
    let source = server(|mut s| {
        let b = vec![7; 1 << 20];
        while s.write_all(&b).is_ok() {}
    });
    for conns in [1u16, 8] {
        let mut w = Windows::new();
        let all: Vec<_> = (0..conns).map(|i| w.open(source, 5000 + i)).collect();
        let (t, mut got) = (Instant::now(), 0u64);
        w.until("download", 30, |w| {
            for h in &all {
                let s = w.socket(*h);
                while s.can_recv() {
                    got += s.recv(|b| (b.len(), b.len())).unwrap() as u64;
                }
            }
            t.elapsed() > Duration::from_secs(4)
        });
        println!("download, {conns} connections: {:.0} Mbps", got as f64 * 8e-6 / t.elapsed().as_secs_f64());

        let mut w = Windows::new();
        let all: Vec<_> = (0..conns).map(|i| w.open(sink, 5000 + i)).collect();
        let (t, data) = (Instant::now(), vec![1; 1 << 20]);
        w.until("upload", 30, |w| {
            for h in &all {
                if w.socket(*h).can_send() {
                    w.socket(*h).send_slice(&data).unwrap();
                }
            }
            t.elapsed() > Duration::from_secs(4)
        });
        let sent = w.card.relay.parts.balancer.snapshot().tx_bytes;
        println!("upload, {conns} connections: {:.0} Mbps", sent as f64 * 8e-6 / t.elapsed().as_secs_f64());
    }
}
