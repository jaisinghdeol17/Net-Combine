//! How much each program uses, and over which links.
use crate::balancer::ConnGuard;
use crate::win::procs::{Program, Resolver};
use std::collections::{BTreeMap, HashMap};
use std::fmt;
use std::net::SocketAddrV4;
use std::sync::atomic::{AtomicI64, AtomicU64, Ordering::Relaxed};
use std::sync::{Arc, Mutex, OnceLock, Weak, mpsc};
use std::time::{Duration, Instant};

/// Weight of the newest sample in the displayed rates.
const SMOOTHING: f64 = 0.55;
const FORGET_AFTER: Duration = Duration::from_secs(300);

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Proto {
    Tcp,
    Udp,
}

impl fmt::Display for Proto {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(if *self == Self::Tcp { "TCP" } else { "UDP" })
    }
}

#[derive(Default)]
struct Usage {
    rx: AtomicU64,
    tx: AtomicU64,
    active: AtomicI64,
}

/// One connection's place in the totals of its program.
struct AppSlot {
    app: Arc<Usage>,
    link: Arc<Usage>,
}

impl AppSlot {
    fn new(app: Arc<Usage>, link: Arc<Usage>) -> Self {
        app.active.fetch_add(1, Relaxed);
        link.active.fetch_add(1, Relaxed);
        Self { app, link }
    }
}

impl Drop for AppSlot {
    fn drop(&mut self) {
        self.app.active.fetch_sub(1, Relaxed);
        self.link.active.fetch_sub(1, Relaxed);
    }
}

/// Counts one connection's traffic for its link and, once known, its program.
pub struct Flow {
    guard: ConnGuard,
    app: Arc<OnceLock<AppSlot>>,
}

impl Flow {
    pub fn received(&self, n: usize) {
        self.guard.counters().rx_bytes.fetch_add(n as u64, Relaxed);
        if let Some(a) = self.app.get() {
            a.app.rx.fetch_add(n as u64, Relaxed);
            a.link.rx.fetch_add(n as u64, Relaxed);
        }
    }

    pub fn sent(&self, n: usize) {
        self.guard.counters().tx_bytes.fetch_add(n as u64, Relaxed);
        if let Some(a) = self.app.get() {
            a.app.tx.fetch_add(n as u64, Relaxed);
            a.link.tx.fetch_add(n as u64, Relaxed);
        }
    }
}

#[derive(Default)]
struct Rate {
    usage: Arc<Usage>,
    last: (u64, u64),
    rx_mbps: f64,
    tx_mbps: f64,
}

impl Rate {
    /// Updates the rates and tells whether anything moved.
    fn sample(&mut self, secs: f64) -> bool {
        let now = (self.usage.rx.load(Relaxed), self.usage.tx.load(Relaxed));
        let moved = now != self.last;
        for (rate, bytes) in [(&mut self.rx_mbps, now.0 - self.last.0), (&mut self.tx_mbps, now.1 - self.last.1)] {
            let mbps = bytes as f64 * 8.0 / (secs * 1e6);
            *rate = if *rate == 0.0 { mbps } else { SMOOTHING * mbps + (1.0 - SMOOTHING) * *rate };
            if *rate < 0.001 {
                *rate = 0.0;
            }
        }
        self.last = now;
        moved
    }

    fn mbps(&self) -> f64 {
        self.rx_mbps + self.tx_mbps
    }

    fn bytes(&self) -> u64 {
        self.usage.rx.load(Relaxed) + self.usage.tx.load(Relaxed)
    }
}

struct App {
    path: String,
    total: Rate,
    links: BTreeMap<u32, Rate>,
    last_seen: Instant,
}

/// One program's row on the dashboard.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct AppUsage {
    pub name: String,
    pub path: String,
    pub rx_mbps: f64,
    pub tx_mbps: f64,
    pub bytes: u64,
    pub active_conns: i64,
    /// Percent of all current traffic.
    pub share: f64,
    /// Interface index and percent of this program's traffic.
    pub links: Vec<(u32, f64)>,
}

type AppMap = Mutex<HashMap<String, App>>;

struct Request {
    proto: Proto,
    local: SocketAddrV4,
    link: u32,
    seen: Instant,
    slot: Weak<OnceLock<AppSlot>>,
}

pub struct Apps {
    apps: Arc<AppMap>,
    idle: Arc<Mutex<Vec<(Program, i64)>>>,
    /// `None` asks for the list of connected programs.
    requests: mpsc::Sender<Option<Request>>,
}

impl Default for Apps {
    fn default() -> Self {
        Self::new()
    }
}

impl Apps {
    pub fn new() -> Self {
        let (requests, rx) = mpsc::channel::<Option<Request>>();
        let (apps, idle) = (Arc::new(AppMap::default()), Arc::new(Mutex::new(Vec::new())));
        let (a, i) = (apps.clone(), idle.clone());
        // One thread answers in order, so lookups never hold up traffic. It ends with `requests`.
        std::thread::Builder::new()
            .name("app-names".into())
            .spawn(move || {
                let mut resolver = Resolver::default();
                for r in rx {
                    match r {
                        Some(r) => resolve(&mut resolver, &a, &r),
                        None => *i.lock().unwrap() = resolver.connected_programs(),
                    }
                }
            })
            .expect("a thread can be started");
        Self { apps, idle, requests }
    }

    /// Starts counting a connection. Its program is filled in as soon as it is found.
    pub fn flow(&self, proto: Proto, local: SocketAddrV4, link: u32, guard: ConnGuard) -> Flow {
        let app = Arc::new(OnceLock::new());
        let slot = Arc::downgrade(&app);
        let _ = self.requests.send(Some(Request { proto, local, link, seen: Instant::now(), slot }));
        Flow { guard, app }
    }

    /// Looks up connected programs in the background, for display while not combining.
    pub fn refresh_idle(&self) {
        let _ = self.requests.send(None);
    }

    /// Clears the rates when combining stops.
    pub fn reset(&self) {
        for a in self.apps.lock().unwrap().values_mut() {
            for r in std::iter::once(&mut a.total).chain(a.links.values_mut()) {
                (r.rx_mbps, r.tx_mbps) = (0.0, 0.0);
            }
        }
    }

    pub fn sample(&self, elapsed: Duration) {
        let secs = elapsed.as_secs_f64();
        if secs <= 0.05 {
            return;
        }
        self.apps.lock().unwrap().retain(|_, a| {
            for l in a.links.values_mut() {
                l.sample(secs);
            }
            if a.total.sample(secs) || a.total.usage.active.load(Relaxed) > 0 {
                a.last_seen = Instant::now();
            }
            a.last_seen.elapsed() < FORGET_AFTER
        });
    }

    /// The busiest programs.
    pub fn top(&self, limit: usize, running: bool) -> Vec<AppUsage> {
        let apps = self.apps.lock().unwrap();
        let mut rows: Vec<AppUsage> = apps
            .iter()
            .filter(|(_, a)| running || a.total.bytes() > 0)
            .map(|(name, a)| AppUsage {
                name: name.clone(),
                path: a.path.clone(),
                rx_mbps: a.total.rx_mbps,
                tx_mbps: a.total.tx_mbps,
                bytes: a.total.bytes(),
                active_conns: a.total.usage.active.load(Relaxed),
                share: 0.0,
                links: link_shares(&a.links),
            })
            .collect();
        drop(apps);
        if rows.is_empty() {
            rows = self.idle.lock().unwrap().iter().map(|(p, n)| AppUsage {
                name: p.name.clone(),
                path: p.path.clone(),
                active_conns: *n,
                ..Default::default()
            }).collect();
        }
        let total: f64 = rows.iter().map(|r| r.rx_mbps + r.tx_mbps).sum();
        rows.sort_by(|a, b| {
            // Rates closer than this look the same, so other facts decide and rows don't jump.
            let rate = |r: &AppUsage| ((r.rx_mbps + r.tx_mbps) / 0.05) as u64;
            rate(b)
                .cmp(&rate(a))
                .then(b.active_conns.cmp(&a.active_conns))
                .then(b.bytes.cmp(&a.bytes))
                .then_with(|| a.name.cmp(&b.name))
        });
        rows.truncate(limit);
        let (bytes, conns): (u64, i64) = rows.iter().fold((0, 0), |(b, c), r| (b + r.bytes, c + r.active_conns));
        for r in &mut rows {
            r.share = if total > 0.05 {
                (r.rx_mbps + r.tx_mbps) / total * 100.0
            } else if bytes > 0 {
                r.bytes as f64 / bytes as f64 * 100.0
            } else if conns > 0 {
                r.active_conns as f64 / conns as f64 * 100.0
            } else {
                0.0
            };
        }
        rows
    }
}

fn resolve(resolver: &mut Resolver, apps: &AppMap, r: &Request) {
    let found = match r.proto {
        Proto::Tcp => resolver.tcp_owner(r.local, r.seen),
        Proto::Udp => resolver.udp_owner(r.local, r.seen),
    };
    let (Some(p), Some(slot)) = (found.filter(|p| !p.name.is_empty()), r.slot.upgrade()) else { return };
    let mut apps = apps.lock().unwrap();
    let app = apps.entry(p.name).or_insert_with(|| App {
        path: String::new(),
        total: Rate::default(),
        links: BTreeMap::new(),
        last_seen: Instant::now(),
    });
    if app.path.is_empty() {
        app.path = p.path;
    }
    app.last_seen = Instant::now();
    let link = app.links.entry(r.link).or_default().usage.clone();
    let _ = slot.set(AppSlot::new(app.total.usage.clone(), link));
}

fn link_shares(links: &BTreeMap<u32, Rate>) -> Vec<(u32, f64)> {
    let rate: f64 = links.values().map(Rate::mbps).sum();
    let bytes: u64 = links.values().map(Rate::bytes).sum();
    links
        .iter()
        .map(|(i, l)| {
            let part = if rate > 0.05 {
                l.mbps() / rate
            } else if bytes > 0 {
                l.bytes() as f64 / bytes as f64
            } else {
                0.0
            };
            (*i, part * 100.0)
        })
        .filter(|(_, p)| *p >= 0.5)
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::balancer::Balancer;
    use crate::model::{AdapterInfo, Mode};
    use std::net::{SocketAddr, TcpListener};

    fn link(i: u32) -> AdapterInfo {
        AdapterInfo {
            if_index: i,
            ipv4: Some([10, 0, i as u8, 2].into()),
            gateway: Some([10, 0, i as u8, 1].into()),
            up: true,
            ..Default::default()
        }
    }

    #[test]
    fn traffic_is_credited_to_the_right_program_and_link() {
        let bal = Balancer::new(Mode::Auto);
        bal.sync_adapters(vec![link(1), link(2)]);
        let apps = Apps::new();
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        let SocketAddr::V4(local) = l.local_addr().unwrap() else { panic!() };
        let flows: Vec<Flow> =
            [1, 2].map(|i| apps.flow(Proto::Tcp, local, i, bal.conn_start(i).unwrap())).into();
        for _ in 0..200 {
            if flows.iter().all(|f| f.app.get().is_some()) {
                break;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        flows[0].received(3_000_000);
        flows[1].sent(1_000_000);
        apps.sample(Duration::from_secs(1));
        let top = apps.top(3, true);
        assert_eq!(top.len(), 1);
        assert_eq!((top[0].bytes, top[0].active_conns), (4_000_000, 2));
        assert!((top[0].rx_mbps - 24.0).abs() < 0.01 && (top[0].tx_mbps - 8.0).abs() < 0.01);
        assert_eq!(top[0].links, [(1, 75.0), (2, 25.0)]);
        assert!((top[0].share - 100.0).abs() < 0.01);
        drop(flows);
        assert_eq!(apps.top(3, true)[0].active_conns, 0);
    }
}
