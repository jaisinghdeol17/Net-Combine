//! Starts and stops combining, and keeps an eye on the links.
use crate::apps::{AppUsage, Apps};
use crate::balancer::{Balancer, Snapshot};
use crate::config;
use crate::dnscache::Cache;
use crate::log::{Entry, Log};
use crate::measure;
use crate::model::{AdapterInfo, AppConfig, DEFAULT_DNS, Mode, ethernet_to_put_first};
use crate::relay::{Events, Links, Parts, Relay, Sink};
use crate::win::wintun::{self, ADAPTER_ID, Adapter, Session};
use crate::win::{TUNNEL_NAME, adapters, nla, routes, sys};
use std::collections::{HashMap, HashSet};
use std::net::Ipv4Addr;
use std::sync::{Arc, Mutex};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};
use tokio::runtime::Runtime;
use tokio::sync::Notify;
use tokio::task::JoinSet;
use tokio::time::{MissedTickBehavior, interval};

const RATE_EVERY: Duration = Duration::from_millis(500);
const SCAN_EVERY: Duration = Duration::from_millis(1500);
const PROBE_EVERY: Duration = Duration::from_secs(4);
/// A phone link can stall for a few seconds, so a link that gave no reading is measured again.
const MEASURE_ATTEMPTS: u32 = 3;
const MEASURE_RETRY: Duration = Duration::from_secs(20);
/// How long a measured speed is reused, so stopping and starting again costs no mobile data.
const MEASURE_REUSE: Duration = Duration::from_secs(30 * 60);
/// An adapter that fails more often than this in a short time is left off.
const MAX_REPAIRS: usize = 3;
const REPAIR_SPAN: Duration = Duration::from_secs(120);
const TOP_APPS: usize = 3;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Phase {
    Stopped,
    /// What is being done right now.
    Starting(&'static str),
    Running(Instant),
    Stopping,
}

/// Everything the window shows.
#[derive(Clone)]
pub struct Status {
    pub phase: Phase,
    pub elevated: bool,
    pub last_error: String,
    pub mode: Mode,
    pub links: Snapshot,
    pub apps: Vec<AppUsage>,
}

impl Sink for Session {
    fn send(&self, len: usize, fill: &mut dyn FnMut(&mut [u8])) {
        self.send_with(len, fill);
    }
}

struct Reporter {
    log: Arc<Log>,
    rescan: Arc<Notify>,
}

impl Events for Reporter {
    fn log(&self, level: &'static str, message: String) {
        self.log.add(level, message);
    }

    fn link_lost(&self) {
        self.rescan.notify_one();
    }
}

struct Running {
    session: Arc<Session>,
    relay: Arc<Relay>,
    reader: JoinHandle<()>,
    luid: u64,
}

type LinkKey = (String, Option<Ipv4Addr>);

struct State {
    phase: Phase,
    last_error: String,
}

struct Shared {
    balancer: Arc<Balancer>,
    links: Arc<Links>,
    dns_cache: Arc<Cache>,
    apps: Arc<Apps>,
    log: Arc<Log>,
    rescan: Arc<Notify>,
    config: Mutex<AppConfig>,
    state: Mutex<State>,
    /// When each link was last measured, and its speed in Mbps.
    speeds: Mutex<HashMap<LinkKey, (Instant, f64)>>,
    /// The steps of the current start and when each began.
    stages: Mutex<Vec<(&'static str, Instant)>>,
    /// When the virtual adapter was started again after a failure.
    repairs: Mutex<Vec<Instant>>,
    /// Links already put first in Windows, with the metric they had to beat.
    reordered: Mutex<HashSet<(u32, u32)>>,
    elevated: bool,
}

/// The virtual adapter and what runs on it. Locked while starting or stopping.
#[derive(Default)]
struct Tunnel {
    adapter: Option<Arc<Adapter>>,
    running: Option<Running>,
}

pub struct Engine {
    shared: Arc<Shared>,
    tunnel: Mutex<Tunnel>,
    runtime: Option<Runtime>,
}

impl Engine {
    pub fn new() -> std::io::Result<Self> {
        let config = config::load();
        let balancer = Arc::new(Balancer::new(config.mode));
        balancer.set_configs(&config.adapters);
        let shared = Arc::new(Shared {
            balancer,
            links: Arc::default(),
            dns_cache: Arc::new(Cache::new()),
            apps: Arc::new(Apps::new()),
            log: Arc::new(Log::open()),
            rescan: Arc::new(Notify::new()),
            config: Mutex::new(config),
            state: Mutex::new(State { phase: Phase::Stopped, last_error: String::new() }),
            speeds: Mutex::default(),
            stages: Mutex::default(),
            repairs: Mutex::default(),
            reordered: Mutex::default(),
            elevated: sys::is_elevated(),
        });
        if let Err(e) = wintun::ready() {
            shared.log.add("warn", format!("Wintun driver preload warning: {e}"));
        }
        if shared.elevated {
            // After a crash or power cut the old routes may still be there and block the internet.
            routes::remove_stale();
            shared.log.add("info", "Running with Administrator privileges. Ready to combine connections.");
        } else {
            shared.log.add("warn", "Administrator privileges required to start the virtual network adapter.");
        }
        shared.scan();
        let runtime = tokio::runtime::Builder::new_multi_thread().thread_name("network").enable_all().build()?;
        runtime.spawn(watch_links(shared.clone()));
        runtime.spawn(sample_rates(shared.clone()));
        Ok(Self { shared, tunnel: Mutex::default(), runtime: Some(runtime) })
    }

    fn runtime(&self) -> &Runtime {
        self.runtime.as_ref().expect("the runtime lives as long as the engine")
    }

    pub fn status(&self) -> Status {
        let s = &self.shared;
        let (phase, last_error) = {
            let st = s.state.lock().unwrap();
            (st.phase, st.last_error.clone())
        };
        Status {
            phase,
            elevated: s.elevated,
            last_error,
            mode: s.balancer.mode(),
            links: s.balancer.snapshot(),
            apps: s.apps.top(TOP_APPS, matches!(phase, Phase::Running(_))),
        }
    }

    pub fn log(&self) -> &Log {
        &self.shared.log
    }

    pub fn log_entries(&self) -> Vec<Entry> {
        self.shared.log.entries()
    }

    /// Starts combining. Takes a few seconds, so call it away from the window's thread.
    pub fn start(&self) -> Result<(), String> {
        let mut tunnel = self.tunnel.lock().unwrap();
        if tunnel.running.is_some() {
            return Ok(());
        }
        let r = self.start_locked(&mut tunnel);
        self.finish_start(&r);
        r
    }

    fn finish_start(&self, r: &Result<(), String>) {
        let mut st = self.shared.state.lock().unwrap();
        match r {
            Ok(()) => st.phase = Phase::Running(Instant::now()),
            Err(e) => {
                st.phase = Phase::Stopped;
                st.last_error = e.clone();
                self.shared.log.add("error", e.clone());
            }
        }
    }

    fn start_locked(&self, tunnel: &mut Tunnel) -> Result<(), String> {
        let s = &self.shared;
        if !s.elevated {
            return Err("administrator privileges are required to create the Wintun virtual adapter".into());
        }
        s.state.lock().unwrap().last_error.clear();
        s.stages.lock().unwrap().clear();
        s.stage("Checking this PC...");
        sys::check_supported_pc()?;
        wintun::ready().map_err(|e| format!("Wintun load failed: {e}"))?;
        s.stage("Scanning network adapters...");
        s.scan();
        s.stage("Checking internet reachability & latency...");
        self.runtime().block_on(probe_all(s));
        let links = s.balancer.candidates();
        if links.is_empty() {
            return Err("no enabled healthy internet adapters available".into());
        }

        s.stage("Preparing virtual adapter...");
        // A leftover profile named "NetCombine" would make Windows call this one "NetCombine 2".
        nla::remove_profiles(false);
        let reusable = tunnel.adapter.take().filter(|a| routes::index_of(a.luid).is_ok());
        let (adapter, session) = match reusable.and_then(|a| Some((a.clone(), a.start().ok()?))) {
            Some(both) => both,
            None => {
                let a = Adapter::create().map_err(|e| format!("Creating the virtual adapter failed: {e}"))?;
                routes::ensure_name(a.luid);
                let session = a.start().map_err(|e| format!("Starting the virtual adapter failed: {e}"))?;
                (a, session)
            }
        };
        let luid = adapter.luid;
        tunnel.adapter = Some(adapter);
        let session = Arc::new(session);
        s.dns_cache.clear();

        // Ready to carry traffic before Windows starts sending any.
        let relay = Relay::new(
            Parts {
                balancer: s.balancer.clone(),
                links: s.links.clone(),
                dns_cache: s.dns_cache.clone(),
                apps: s.apps.clone(),
                events: Arc::new(Reporter { log: s.log.clone(), rescan: s.rescan.clone() }),
                sink: session.clone(),
                allow_loopback: false,
            },
            self.runtime().handle().clone(),
        );
        let reader = {
            let (session, relay, log) = (session.clone(), relay.clone(), s.log.clone());
            std::thread::Builder::new()
                .name("packets".into())
                .spawn(move || read_packets(&session, &relay, &log))
                .map_err(|e| e.to_string())?
        };
        tunnel.running = Some(Running { session, relay, reader, luid });

        s.stage("Switching Windows over...");
        let dns = DEFAULT_DNS.map(|d| d.parse().expect("a valid address"));
        if let Err(e) = routes::configure(luid, &dns) {
            self.stop_locked(tunnel);
            return Err(format!("Setting up the virtual adapter failed: {e}"));
        }
        sys::flush_dns();
        sys::set_high_priority(true);
        self.runtime().spawn(keep_name(s.clone()));
        s.save_config(|c| c.dns_servers = DEFAULT_DNS.map(String::from).to_vec());
        if s.balancer.mode() == Mode::Auto {
            self.runtime().spawn(measure_links(s.clone(), links));
        }
        let mode = s.balancer.mode();
        s.log.add("info", format!("Combining started on {TUNNEL_NAME} (mode: {mode:?}) in {}", s.start_times()));
        Ok(())
    }

    /// Stops combining and restores normal internet.
    pub fn stop(&self) {
        let mut tunnel = self.tunnel.lock().unwrap();
        if tunnel.running.is_none() {
            return;
        }
        self.shared.state.lock().unwrap().phase = Phase::Stopping;
        self.stop_locked(&mut tunnel);
        self.shared.state.lock().unwrap().phase = Phase::Stopped;
        self.shared.log.add("info", "Combining stopped and Windows routing restored.");
    }

    fn stop_locked(&self, tunnel: &mut Tunnel) {
        let Some(Running { session, relay, reader, luid }) = tunnel.running.take() else { return };
        // Routes first: from here on Windows uses the real links again.
        routes::remove(luid);
        relay.stop();
        session.shutdown();
        let _ = reader.join();
        // Connections let go of the session as they end; it must be over before the next start.
        let limit = Instant::now() + Duration::from_secs(3);
        while Arc::strong_count(&relay) > 1 && Instant::now() < limit {
            std::thread::sleep(Duration::from_millis(5));
        }
        drop((relay, session));
        nla::remove_profiles(false);
        sys::set_high_priority(false);
        self.shared.apps.reset();
    }

    /// Starts combining again if the virtual adapter stopped working, for example because it was
    /// switched off in Windows. Otherwise Windows would send traffic nowhere. Call it regularly.
    pub fn repair(&self) {
        let Ok(mut tunnel) = self.tunnel.try_lock() else { return };
        if tunnel.running.as_ref().is_none_or(|r| !r.reader.is_finished() && routes::active(r.luid)) {
            return;
        }
        let s = &self.shared;
        let again = {
            let mut r = s.repairs.lock().unwrap();
            r.retain(|t| t.elapsed() < REPAIR_SPAN);
            r.push(Instant::now());
            r.len() <= MAX_REPAIRS
        };
        self.stop_locked(&mut tunnel);
        let result = if again {
            s.log.add("warn", "The virtual adapter stopped working; starting it again.");
            tunnel.adapter = None;
            self.start_locked(&mut tunnel)
        } else {
            Err("The virtual adapter keeps stopping. Normal internet is back; press GO to try again.".into())
        };
        self.finish_start(&result);
    }

    pub fn set_mode(&self, mode: Mode) {
        let s = &self.shared;
        if s.balancer.mode() == mode {
            return;
        }
        s.balancer.set_mode(mode);
        s.save_config(|c| c.mode = mode);
        s.log.add("info", format!("Scheduling mode switched to {mode:?}"));
        if mode == Mode::Auto && s.running() {
            self.runtime().spawn(measure_links(s.clone(), s.balancer.candidates()));
        }
    }

    pub fn set_link_enabled(&self, if_index: u32, enabled: bool) {
        let s = &self.shared;
        if !s.balancer.set_enabled(if_index, enabled) {
            return;
        }
        if !enabled {
            s.links.cut(if_index);
        }
        let configs = s.balancer.configs();
        s.save_config(|c| c.adapters = configs);
        if enabled && s.running() {
            let s = s.clone();
            self.runtime().spawn(async move {
                probe_all(&s).await;
                if let Some(l) = s.balancer.adapter(if_index).filter(|_| s.balancer.mode() == Mode::Auto) {
                    measure_links(s, vec![l]).await;
                }
            });
        }
    }
}

impl Drop for Engine {
    fn drop(&mut self) {
        self.stop();
        self.tunnel.lock().unwrap().adapter = None;
        if let Some(rt) = self.runtime.take() {
            rt.shutdown_timeout(Duration::from_secs(1));
        }
    }
}

impl Shared {
    fn stage(&self, what: &'static str) {
        self.stages.lock().unwrap().push((what, Instant::now()));
        self.state.lock().unwrap().phase = Phase::Starting(what);
    }

    /// How long starting took and which step took longest, to explain slow starts.
    fn start_times(&self) -> String {
        let stages = self.stages.lock().unwrap();
        let Some((_, began)) = stages.first() else { return String::new() };
        let ends = stages.iter().skip(1).map(|s| s.1).chain([Instant::now()]);
        let slowest = stages.iter().zip(ends).map(|((what, at), end)| (end - *at, *what)).max();
        let (took, what) = slowest.expect("there is a first step");
        let what = what.trim_end_matches('.');
        format!("{:.1} s (longest: {what}, {:.1} s)", began.elapsed().as_secs_f64(), took.as_secs_f64())
    }

    fn running(&self) -> bool {
        matches!(self.state.lock().unwrap().phase, Phase::Running(_) | Phase::Starting(_))
    }

    fn save_config(&self, change: impl FnOnce(&mut AppConfig)) {
        let mut c = self.config.lock().unwrap();
        change(&mut c);
        if let Err(e) = config::save(&c) {
            self.log.add("warn", format!("Settings couldn't be saved: {e}"));
        }
    }

    /// Looks for adapters that appeared, vanished or changed address.
    fn scan(&self) {
        match adapters::list() {
            Ok(list) => {
                for gone in self.balancer.sync_adapters(list) {
                    self.links.cut(gone);
                }
            }
            Err(e) => self.log.add("warn", format!("Adapter scan failed: {e}")),
        }
    }
}

fn read_packets(session: &Session, relay: &Arc<Relay>, log: &Log) {
    loop {
        match session.try_recv(|p| relay.handle(p)) {
            Ok(Some(())) => {}
            Ok(None) => {
                if !session.wait() {
                    return;
                }
            }
            Err(e) => {
                log.add("error", format!("The virtual adapter stopped working: {e}"));
                return;
            }
        }
    }
}

async fn sample_rates(s: Arc<Shared>) {
    let mut tick = interval(RATE_EVERY);
    tick.set_missed_tick_behavior(MissedTickBehavior::Delay);
    let mut last = Instant::now();
    loop {
        tick.tick().await;
        let elapsed = last.elapsed();
        last = Instant::now();
        s.balancer.sample_rates(elapsed);
        s.apps.sample(elapsed);
    }
}

async fn watch_links(s: Arc<Shared>) {
    let mut scan = interval(SCAN_EVERY);
    let mut probe = interval(PROBE_EVERY);
    for t in [&mut scan, &mut probe] {
        t.set_missed_tick_behavior(MissedTickBehavior::Delay);
    }
    loop {
        tokio::select! {
            _ = scan.tick() => {
                if !s.running() {
                    s.apps.refresh_idle();
                }
                scan_away(&s).await;
            }
            () = s.rescan.notified() => scan_away(&s).await,
            _ = probe.tick() => {
                let s = s.clone();
                tokio::spawn(async move {
                    probe_all(&s).await;
                    let _ = tokio::task::spawn_blocking(move || put_ethernet_first(&s)).await;
                });
            }
        }
    }
}

/// Scans without holding up traffic.
async fn scan_away(s: &Arc<Shared>) {
    let s = s.clone();
    let _ = tokio::task::spawn_blocking(move || s.scan()).await;
}

/// While NetCombine is off, Windows picks the link itself. Puts a wired link with internet first.
fn put_ethernet_first(s: &Shared) {
    // Held for the whole change, so two checks never do it twice.
    let mut tried = s.reordered.lock().unwrap();
    if !s.elevated || s.state.lock().unwrap().phase != Phase::Stopped {
        return;
    }
    let links = s.balancer.snapshot().adapters;
    let Some(e) = ethernet_to_put_first(&links) else { return };
    let rivals = links.iter().filter(|l| l.info.if_index != e.if_index && l.info.usable());
    let best = rivals.map(|l| l.info.metric).min().unwrap_or(u32::MAX);
    // If Windows or another program insists on its own order, don't fight over it.
    if !tried.insert((e.if_index, best)) {
        return;
    }
    let name = &e.name;
    match routes::put_first(e.if_index, e.luid, best) {
        Ok(()) => {
            s.scan();
            if ethernet_to_put_first(&s.balancer.snapshot().adapters).is_some() {
                return s.log.add("warn", format!("Windows kept its own order instead of putting {name} first."));
            }
            s.log.add("info", format!("{name} is now Windows' first choice while NetCombine is off."));
        }
        Err(why) => s.log.add("warn", format!("{name} couldn't be made Windows' first choice: {why}")),
    }
}

async fn probe_all(s: &Arc<Shared>) {
    let mut set = JoinSet::new();
    for l in s.balancer.snapshot().adapters {
        let s = s.clone();
        set.spawn(async move {
            let r = measure::probe(&l.info).await;
            s.balancer.set_health(l.info.if_index, r);
        });
    }
    set.join_all().await;
}

/// Measures links so Auto mode knows what each can carry.
async fn measure_links(s: Arc<Shared>, mut links: Vec<AdapterInfo>) {
    for attempt in 1..=MEASURE_ATTEMPTS {
        let mut set = JoinSet::new();
        for l in links {
            let key = (l.name.clone(), l.gateway);
            let known = s.speeds.lock().unwrap().get(&key).copied().filter(|(at, _)| at.elapsed() < MEASURE_REUSE);
            if let Some((_, mbps)) = known {
                s.balancer.set_measured_speed(l.if_index, mbps);
                continue;
            }
            let s = s.clone();
            set.spawn(async move {
                let Some(mbps) = measure::speed(&l).await else { return Some(l) };
                s.balancer.set_measured_speed(l.if_index, mbps);
                s.speeds.lock().unwrap().insert(key, (Instant::now(), mbps));
                s.log.add("info", format!("Auto-calibrated {}: ~{mbps:.1} Mbps", l.name));
                None
            });
        }
        links = set.join_all().await.into_iter().flatten().collect();
        for l in &links {
            if attempt < MEASURE_ATTEMPTS {
                s.log.add("info", format!("Couldn't measure {}'s speed; trying again shortly", l.name));
            } else {
                let m = format!("Couldn't measure {}'s speed; using an estimate until it carries traffic", l.name);
                s.log.add("warn", m);
            }
        }
        if links.is_empty() || attempt == MEASURE_ATTEMPTS {
            return;
        }
        tokio::time::sleep(MEASURE_RETRY).await;
        if !s.running() || s.balancer.mode() != Mode::Auto {
            return;
        }
        links = links
            .iter()
            .filter(|l| s.balancer.is_enabled(l.if_index))
            .filter_map(|l| s.balancer.adapter(l.if_index))
            .filter(AdapterInfo::usable)
            .collect();
    }
}

/// Windows names the network a moment after it appears, so the name is checked a few times.
async fn keep_name(s: Arc<Shared>) {
    for ms in [150, 600, 1500] {
        tokio::time::sleep(Duration::from_millis(ms)).await;
        if !s.running() {
            return;
        }
        let done = tokio::task::spawn_blocking(|| {
            nla::remove_profiles(true);
            nla::name_network(ADAPTER_ID)
        });
        if let Ok(Err(e)) = done.await {
            s.log.add("warn", format!("The network couldn't be named {TUNNEL_NAME}: {e}"));
        }
    }
}
