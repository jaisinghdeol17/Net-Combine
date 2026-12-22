//! Carries the traffic Windows sends into the virtual adapter out through the real links.
//!
//! Each TCP connection is ended here and opened again through the link the balancer picks, so
//! every link's own speed is used in full.
pub mod dns;
pub mod packet;
mod tcp;
mod udp;

use crate::apps::{Apps, Flow, Proto};
use crate::balancer::{Balancer, ConnGuard};
use crate::dnscache::Cache;
use crate::model::AdapterInfo;
use crate::win::TUNNEL_IP;
use crate::win::socket::DialError;
use packet::{Packet, Reassembler};
use std::collections::HashMap;
use std::net::{Ipv4Addr, SocketAddrV4};
use std::sync::atomic::{AtomicU16, AtomicU32, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, Weak};
use std::time::Duration;
use tokio::runtime::Handle;
use tokio::sync::{mpsc, watch};

/// Where packets for Windows go.
pub trait Sink: Send + Sync + 'static {
    /// Has `fill` write one packet of `len` bytes. A full queue may drop it.
    fn send(&self, len: usize, fill: &mut dyn FnMut(&mut [u8]));

    fn send_slice(&self, p: &[u8]) {
        self.send(p.len(), &mut |b| b.copy_from_slice(p));
    }
}

/// What a relay reports to the rest of the app.
pub trait Events: Send + Sync + 'static {
    fn log(&self, level: &'static str, message: String);
    /// A link's address looks gone; Windows' adapters should be scanned again.
    fn link_lost(&self) {}
}

/// Ends the connections of a link the moment it is switched off or unplugged.
#[derive(Default)]
pub struct Links(Mutex<HashMap<u32, watch::Sender<()>>>);

/// Held by a connection; resolves when its link is cut.
pub struct Cut(watch::Receiver<()>);

impl Cut {
    pub async fn wait(&mut self) {
        while self.0.changed().await.is_ok() {}
    }
}

impl Links {
    pub fn watch(&self, if_index: u32) -> Cut {
        let mut m = self.0.lock().unwrap();
        Cut(m.entry(if_index).or_insert_with(|| watch::channel(()).0).subscribe())
    }

    pub fn cut(&self, if_index: u32) {
        self.0.lock().unwrap().remove(&if_index);
    }

    pub fn cut_all(&self) {
        self.0.lock().unwrap().clear();
    }
}

type FlowKey = (Proto, SocketAddrV4, SocketAddrV4);

struct FlowEntry {
    id: u64,
    /// First sequence number of a TCP connection; tells a repeated request from a new one.
    seq: u32,
    packets: mpsc::Sender<Box<[u8]>>,
}

/// Everything a relay works with.
pub struct Parts {
    pub balancer: Arc<Balancer>,
    pub links: Arc<Links>,
    pub dns_cache: Arc<Cache>,
    pub apps: Arc<Apps>,
    pub events: Arc<dyn Events>,
    pub sink: Arc<dyn Sink>,
    pub allow_loopback: bool,
}

pub struct Relay {
    parts: Parts,
    runtime: Handle,
    flows: Mutex<HashMap<FlowKey, FlowEntry>>,
    fragments: Mutex<Reassembler>,
    next_id: AtomicU64,
    packet_id: AtomicU16,
    failures_logged: AtomicU32,
}

const MAX_FLOWS: usize = 16_384;
/// Packets waiting for one connection. More than its receive window can hold.
const FLOW_QUEUE: usize = 512;
pub(crate) const MTU: usize = crate::win::TUNNEL_MTU as usize;

/// A connection that leaves through one link.
struct Dialed<T> {
    conn: T,
    flow: Flow,
    cut: Cut,
}

impl Relay {
    pub fn new(parts: Parts, runtime: Handle) -> Arc<Self> {
        Arc::new(Self {
            parts,
            runtime,
            flows: Mutex::default(),
            fragments: Mutex::default(),
            next_id: AtomicU64::new(1),
            packet_id: AtomicU16::new(1),
            failures_logged: AtomicU32::new(0),
        })
    }

    /// Ends every connection.
    pub fn stop(&self) {
        self.flows.lock().unwrap().clear();
        self.parts.links.cut_all();
    }

    pub fn flow_count(&self) -> usize {
        self.flows.lock().unwrap().len()
    }

    /// Takes one packet that Windows sent into the virtual adapter.
    pub fn handle(self: &Arc<Self>, raw: &[u8]) {
        let Some(p) = packet::parse(raw) else { return };
        if p.fragment.is_some() {
            let whole = self.fragments.lock().unwrap().add(&p);
            if let Some(body) = whole
                && p.proto == packet::UDP
            {
                self.udp_packet(raw, &Packet { body: &body, fragment: None, ..p });
            }
            return;
        }
        match p.proto {
            packet::TCP => self.tcp_packet(raw, &p),
            packet::UDP => self.udp_packet(raw, &p),
            _ => {
                if let Some(r) = packet::echo_reply(&p) {
                    self.parts.sink.send_slice(&r);
                }
            }
        }
    }

    fn refuse(&self, raw: &[u8], p: &Packet) {
        if let Some(r) = packet::reject(raw, p) {
            self.parts.sink.send_slice(&r);
        }
    }

    fn routable(&self, ip: Ipv4Addr) -> bool {
        if ip.is_loopback() {
            return self.parts.allow_loopback;
        }
        !(ip.is_multicast() || ip.is_unspecified() || ip.is_broadcast() || ip == TUNNEL_IP)
    }

    fn tcp_packet(self: &Arc<Self>, raw: &[u8], p: &Packet) {
        let Some((seq, flags)) = p.tcp() else { return };
        let Some((src, dst)) = p.endpoints().filter(|(_, d)| self.routable(*d.ip())) else {
            return self.refuse(raw, p);
        };
        let opening = flags & (packet::SYN | packet::ACK | packet::RST) == packet::SYN;
        let key = (Proto::Tcp, src, dst);
        let mut flows = self.flows.lock().unwrap();
        if let Some(f) = flows.get(&key)
            && (!opening || f.seq == seq)
        {
            // A full queue drops the packet and Windows sends it again.
            if !matches!(f.packets.try_send(raw.into()), Err(mpsc::error::TrySendError::Closed(_))) {
                return;
            }
        }
        if !opening || flows.len() >= MAX_FLOWS {
            drop(flows);
            return self.refuse(raw, p);
        }
        // A new connection, possibly from a port whose earlier connection is still closing.
        let (guard, packets) = self.open_flow(&mut flows, key, seq);
        drop(flows);
        self.runtime.spawn(tcp::run(self.clone(), guard, packets, src, dst, raw.into()));
    }

    fn udp_packet(self: &Arc<Self>, raw: &[u8], p: &Packet) {
        let Some((src, dst)) = p.endpoints().filter(|(_, d)| self.routable(*d.ip())) else {
            return self.refuse(raw, p);
        };
        let Some(payload) = p.udp_payload() else { return };
        if dst.port() == 53 {
            self.runtime.spawn(dns::answer(self.clone(), src, dst, payload.into()));
            return;
        }
        let key = (Proto::Udp, src, dst);
        let mut flows = self.flows.lock().unwrap();
        if let Some(f) = flows.get(&key)
            && !matches!(f.packets.try_send(payload.into()), Err(mpsc::error::TrySendError::Closed(_)))
        {
            return;
        }
        if flows.len() >= MAX_FLOWS {
            return;
        }
        let (guard, packets) = self.open_flow(&mut flows, key, 0);
        let _ = flows[&key].packets.try_send(payload.into());
        drop(flows);
        self.runtime.spawn(udp::run(self.clone(), guard, packets, src, dst));
    }

    fn open_flow(
        self: &Arc<Self>,
        flows: &mut HashMap<FlowKey, FlowEntry>,
        key: FlowKey,
        seq: u32,
    ) -> (FlowGuard, mpsc::Receiver<Box<[u8]>>) {
        let id = self.next_id.fetch_add(1, Ordering::Relaxed);
        let (tx, rx) = mpsc::channel(FLOW_QUEUE);
        flows.insert(key, FlowEntry { id, seq, packets: tx });
        (FlowGuard { relay: Arc::downgrade(self), key, id }, rx)
    }

    /// Opens a connection through the best link, trying up to three.
    async fn dial<T, F>(
        &self,
        proto: Proto,
        src: SocketAddrV4,
        dst: SocketAddrV4,
        connect: impl Fn(AdapterInfo, Duration) -> F,
    ) -> Option<Dialed<T>>
    where
        F: Future<Output = Result<T, DialError>>,
    {
        let bal = &self.parts.balancer;
        // The slot counts this connection against its link until it is really open.
        let (links, _slot) = bal.select_for_dial();
        let tries = links.len().min(3);
        // A failure only counts against a link once another link gets through. If none does, the
        // server is the problem.
        let mut failed: Vec<(u32, String)> = Vec::new();
        let timeout = Duration::from_millis(if tries > 1 { 1500 } else { 4000 });
        for link in links.into_iter().take(tries) {
            let (index, name) = (link.if_index, link.name.clone());
            // Watch before checking, so switching the link off at any moment is noticed.
            let mut cut = self.parts.links.watch(index);
            if !bal.is_enabled(index) {
                continue;
            }
            let dialed = tokio::select! {
                r = connect(link, timeout) => r,
                () = cut.wait() => continue,
            };
            match dialed {
                Ok(conn) => {
                    let Some(guard) = self.count(index) else { continue };
                    for (i, why) in failed {
                        bal.dial_failed(i, &why, false);
                    }
                    return Some(Dialed { conn, flow: self.parts.apps.flow(proto, src, index, guard), cut });
                }
                Err(e) => {
                    if e.address_gone {
                        bal.dial_failed(index, &e.to_string(), true);
                        self.parts.events.link_lost();
                    } else {
                        failed.push((index, e.to_string()));
                    }
                    if self.failures_logged.fetch_add(1, Ordering::Relaxed) < 5 {
                        self.parts.events.log("warn", format!("{proto} dial failed on {name} -> {dst}: {e}"));
                    }
                }
            }
        }
        None
    }

    fn count(&self, index: u32) -> Option<ConnGuard> {
        let bal = &self.parts.balancer;
        bal.is_enabled(index).then(|| bal.conn_start(index)).flatten()
    }

    fn send_udp(&self, from: SocketAddrV4, to: SocketAddrV4, payload: &[u8]) {
        let id = self.packet_id.fetch_add(1, Ordering::Relaxed);
        for p in packet::udp(from, to, payload, MTU, id) {
            self.parts.sink.send_slice(&p);
        }
    }
}

/// Forgets a connection when its task ends.
struct FlowGuard {
    relay: Weak<Relay>,
    key: FlowKey,
    id: u64,
}

impl Drop for FlowGuard {
    fn drop(&mut self) {
        let Some(relay) = self.relay.upgrade() else { return };
        let mut flows = relay.flows.lock().unwrap();
        // The entry may already belong to a newer connection from the same port.
        if flows.get(&self.key).is_some_and(|f| f.id == self.id) {
            flows.remove(&self.key);
        }
    }
}

#[cfg(test)]
mod tests;
