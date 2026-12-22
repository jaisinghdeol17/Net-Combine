//! Chooses which internet link each new connection uses.
use crate::model::{AdapterConfig, AdapterInfo, AdapterState, Mode};
use std::collections::BTreeMap;
use std::sync::atomic::{AtomicI64, AtomicU64, Ordering::Relaxed};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::{Duration, Instant};

/// Failed reachability probes in a row (one every ~4 s) that pause an idle link. Slow links
/// still pass probes; only a link with no internet at all is paused, and its next successful
/// probe brings it straight back.
const PROBE_FAILS_BEFORE_PAUSE: u32 = 3;
/// How close to its estimate a link must run before the estimate is raised.
const SATURATION_RATIO: f64 = 0.85;
/// Growth of the estimate per sample while the link is saturated.
const CAPACITY_PROBE_STEP: f64 = 1.10;

/// Compresses speed differences: one connection rarely fills a link, so sharing strictly by
/// speed left slower links (phones) with almost nothing.
const AUTO_CAPACITY_EXPONENT: f64 = 0.5;
/// How long a new connection keeps counting as load (time constant).
const AUTO_RECENT_TAU: Duration = Duration::from_secs(3);
/// A link whose recent-connection count decayed below this is served first.
const AUTO_UNTOUCHED_BELOW: f64 = 0.35;
const AUTO_FAIL_PENALTY: f64 = 0.6;
const AUTO_FAIL_COOLDOWN: Duration = Duration::from_secs(5);
/// How strongly current traffic lowers a link's spare-capacity score.
const AUTO_BUSY_WEIGHT: f64 = 0.8;
const EQUAL_FAIL_COOLDOWN: Duration = Duration::from_secs(10);

/// Per-link counters, updated without locks while relaying.
#[derive(Default)]
pub struct Counters {
    pub rx_bytes: AtomicU64,
    pub tx_bytes: AtomicU64,
    active: AtomicI64,
    pending: AtomicI64,
}

/// Holds a "still connecting" slot, so a burst of connections spreads over all links.
pub struct DialSlot(Arc<Counters>);

impl Drop for DialSlot {
    fn drop(&mut self) {
        self.0.pending.fetch_sub(1, Relaxed);
    }
}

/// Counts a connection as active on its link until dropped.
pub struct ConnGuard(Arc<Counters>);

impl ConnGuard {
    pub fn counters(&self) -> &Arc<Counters> {
        &self.0
    }
}

impl Drop for ConnGuard {
    fn drop(&mut self) {
        self.0.active.fetch_sub(1, Relaxed);
    }
}

struct Link {
    info: AdapterInfo,
    cfg: AdapterConfig,
    healthy: bool,
    latency_ms: Option<u32>,
    last_error: String,
    counters: Arc<Counters>,

    prev_rx: u64,
    prev_tx: u64,
    rx_mbps: f64,
    tx_mbps: f64,
    peak_mbps: f64,
    measured_mbps: f64,
    total_conns: u64,
    failed_conns: u64,

    round_robin: f64,
    last_fail: Option<Instant>,
    last_start: Option<Instant>,
    probe_fails: u32,
    busy: bool,
    recent_flows: f64,
    recent_at: Option<Instant>,
}

impl Link {
    fn new(info: AdapterInfo, cfg: AdapterConfig) -> Self {
        Self {
            healthy: info.up && info.gateway.is_some(),
            info,
            cfg,
            latency_ms: None,
            last_error: String::new(),
            counters: Arc::default(),
            prev_rx: 0,
            prev_tx: 0,
            rx_mbps: 0.0,
            tx_mbps: 0.0,
            peak_mbps: 0.0,
            measured_mbps: 0.0,
            total_conns: 0,
            failed_conns: 0,
            round_robin: 0.0,
            last_fail: None,
            last_start: None,
            probe_fails: 0,
            busy: false,
            recent_flows: 0.0,
            recent_at: None,
        }
    }

    fn active(&self) -> i64 {
        self.counters.active.load(Relaxed)
    }

    fn pending(&self) -> i64 {
        self.counters.pending.load(Relaxed)
    }

    fn failed_within(&self, now: Instant, span: Duration) -> bool {
        self.last_fail.is_some_and(|t| now.saturating_duration_since(t) < span)
    }

    /// Decayed count of connections handed to this link recently.
    fn recent_flows_at(&self, now: Instant) -> f64 {
        self.recent_at.map_or(0.0, |t| {
            let dt = now.saturating_duration_since(t).as_secs_f64();
            self.recent_flows * (-dt / AUTO_RECENT_TAU.as_secs_f64()).exp()
        })
    }

    fn capacity_mbps(&self) -> f64 {
        let cap = self.measured_mbps.max(self.peak_mbps).max(self.rx_mbps + self.tx_mbps);
        if cap >= 15.0 {
            cap
        } else if self.info.link_mbps > 0 {
            // Nothing measured yet: a modest guess, nudged by the reported link speed.
            (self.info.link_mbps as f64 * 0.25).clamp(15.0, 100.0)
        } else {
            25.0
        }
    }

    /// Spare capacity in Auto mode: the compressed speed estimate, lowered by how busy the link
    /// is, by latency, and briefly after a failed dial.
    fn auto_base(&self, now: Instant) -> f64 {
        let cap = self.capacity_mbps();
        let used = ((self.rx_mbps + self.tx_mbps) / cap).clamp(0.0, 1.0);
        let latency = match self.latency_ms {
            Some(ms) if ms > 0 => (110.0 / (f64::from(ms) + 70.0)).clamp(0.82, 1.15),
            _ => 1.0,
        };
        let penalty = if self.failed_within(now, AUTO_FAIL_COOLDOWN) { AUTO_FAIL_PENALTY } else { 1.0 };
        cap.powf(AUTO_CAPACITY_EXPONENT) * (1.0 - AUTO_BUSY_WEIGHT * used) * latency * penalty
    }

    fn auto_score(&self, now: Instant) -> f64 {
        self.auto_base(now) / (1.0 + self.recent_flows_at(now) + self.pending() as f64)
    }

    fn equal_weight(&self, now: Instant) -> f64 {
        if self.failed_within(now, EQUAL_FAIL_COOLDOWN) { 10.0 } else { 100.0 }
    }
}

#[derive(Default)]
struct Inner {
    mode: Mode,
    links: BTreeMap<u32, Link>,
    configs: BTreeMap<String, AdapterConfig>,
}

/// Totals and per-link state for the window.
#[derive(Clone, Debug, Default)]
pub struct Snapshot {
    pub adapters: Vec<AdapterState>,
    pub rx_mbps: f64,
    pub tx_mbps: f64,
    pub rx_bytes: u64,
    pub tx_bytes: u64,
    pub active_conns: i64,
    pub active_links: usize,
}

pub struct Balancer(Mutex<Inner>);

impl Balancer {
    pub fn new(mode: Mode) -> Self {
        Self(Mutex::new(Inner { mode, ..Default::default() }))
    }

    fn lock(&self) -> MutexGuard<'_, Inner> {
        self.0.lock().unwrap_or_else(|e| e.into_inner())
    }

    pub fn mode(&self) -> Mode {
        self.lock().mode
    }

    pub fn set_mode(&self, mode: Mode) {
        let mut g = self.lock();
        g.mode = mode;
        g.links.values_mut().for_each(|l| l.round_robin = 0.0);
    }

    pub fn set_configs(&self, configs: &BTreeMap<String, AdapterConfig>) {
        let mut g = self.lock();
        g.configs.extend(configs.iter().map(|(k, v)| (k.clone(), *v)));
        for l in g.links.values_mut() {
            if let Some(c) = configs.get(&l.info.name) {
                l.cfg = *c;
            }
        }
    }

    pub fn configs(&self) -> BTreeMap<String, AdapterConfig> {
        self.lock().configs.clone()
    }

    /// Switches one link on or off. Returns false if it no longer exists.
    pub fn set_enabled(&self, if_index: u32, enabled: bool) -> bool {
        let mut g = self.lock();
        let Some(l) = g.links.get_mut(&if_index) else { return false };
        l.cfg.enabled = enabled;
        if enabled {
            l.probe_fails = 0;
            l.round_robin = 0.0;
            l.last_fail = None;
            l.last_start = None;
            l.last_error.clear();
            if l.info.usable() {
                l.healthy = true;
            }
        } else {
            l.rx_mbps = 0.0;
            l.tx_mbps = 0.0;
            l.busy = false;
        }
        let name = l.info.name.clone();
        g.configs.insert(name, AdapterConfig { enabled });
        true
    }

    pub fn is_enabled(&self, if_index: u32) -> bool {
        self.lock().links.get(&if_index).is_some_and(|l| l.cfg.enabled)
    }

    pub fn adapter(&self, if_index: u32) -> Option<AdapterInfo> {
        self.lock().links.get(&if_index).map(|l| l.info.clone())
    }

    /// Takes a fresh adapter scan, keeping statistics and on/off choices. Returns the links whose
    /// connections must be closed because they went down, changed address or disappeared.
    pub fn sync_adapters(&self, list: Vec<AdapterInfo>) -> Vec<u32> {
        let mut g = self.lock();
        let g = &mut *g;
        let mut dropped = Vec::new();
        g.links.retain(|idx, _| {
            let keep = list.iter().any(|a| a.if_index == *idx);
            if !keep {
                dropped.push(*idx);
            }
            keep
        });
        for info in list {
            let idx = info.if_index;
            if let Some(l) = g.links.get_mut(&idx) {
                let was_up = l.info.up && l.info.gateway.is_some();
                let moved = was_up && l.info.ipv4.is_some() && l.info.ipv4 != info.ipv4;
                let down = !info.usable();
                l.info = info;
                if down || moved {
                    l.healthy = false;
                    l.rx_mbps = 0.0;
                    l.tx_mbps = 0.0;
                    l.busy = false;
                    dropped.push(idx);
                }
            } else {
                let default = AdapterConfig { enabled: info.up && info.gateway.is_some() };
                let cfg = *g.configs.entry(info.name.clone()).or_insert(default);
                g.links.insert(idx, Link::new(info, cfg));
            }
        }
        dropped
    }

    /// Stores a link's measured download speed.
    pub fn set_measured_speed(&self, if_index: u32, mbps: f64) {
        if mbps > 0.0
            && let Some(l) = self.lock().links.get_mut(&if_index)
        {
            l.measured_mbps = mbps;
            l.peak_mbps = l.peak_mbps.max(mbps);
        }
    }

    /// Records a probe: `Ok(latency)` or `Err(reason)`.
    pub fn set_health(&self, if_index: u32, probe: Result<u32, &str>) {
        let mut g = self.lock();
        let Some(l) = g.links.get_mut(&if_index) else { return };
        if !l.info.up || l.info.gateway.is_none() {
            l.healthy = false;
            l.probe_fails = 0;
            l.last_error = "Adapter disconnected".into();
            return;
        }
        match probe {
            Ok(ms) => {
                l.healthy = true;
                l.probe_fails = 0;
                l.latency_ms = Some(ms);
                l.last_error.clear();
            }
            Err(why) => {
                l.probe_fails += 1;
                if l.healthy && (l.busy || l.probe_fails < PROBE_FAILS_BEFORE_PAUSE) {
                    return;
                }
                l.healthy = false;
                l.latency_ms = None;
                l.last_error = why.into();
            }
        }
    }

    /// Updates live speeds from the byte counters.
    pub fn sample_rates(&self, elapsed: Duration) {
        const ALPHA: f64 = 0.55;
        let secs = elapsed.as_secs_f64();
        if secs <= 0.05 {
            return;
        }
        let mut g = self.lock();
        let mode = g.mode;
        for l in g.links.values_mut() {
            let rx = l.counters.rx_bytes.load(Relaxed);
            let tx = l.counters.tx_bytes.load(Relaxed);
            let (d_rx, d_tx) = (rx - l.prev_rx, tx - l.prev_tx);
            (l.prev_rx, l.prev_tx) = (rx, tx);
            l.busy = d_rx + d_tx > 16 * 1024;

            let smooth = |old: f64, bytes: u64| {
                let inst = bytes as f64 * 8.0 / (secs * 1e6);
                let v = if old == 0.0 { inst } else { ALPHA * inst + (1.0 - ALPHA) * old };
                if v < 0.001 { 0.0 } else { v }
            };
            l.rx_mbps = smooth(l.rx_mbps, d_rx);
            l.tx_mbps = smooth(l.tx_mbps, d_tx);

            let ceiling = if l.info.link_mbps > 0 { l.info.link_mbps as f64 } else { f64::INFINITY };
            let total = (l.rx_mbps + l.tx_mbps).min(ceiling);
            if total > l.peak_mbps {
                l.peak_mbps = total;
            } else {
                l.peak_mbps *= 0.997;
            }

            // Ask for more: a link running near its estimate may have headroom not seen yet.
            // If it can't deliver, traffic stays below the new estimate and the peak decays.
            if mode == Mode::Auto && l.cfg.enabled && l.healthy && l.active() > 0 {
                let cap = l.capacity_mbps();
                if total >= cap * SATURATION_RATIO {
                    l.peak_mbps = l.peak_mbps.max((cap * CAPACITY_PROBE_STEP).min(ceiling));
                }
            }
        }
    }

    /// Links to try for a new connection, best first.
    pub fn candidates(&self) -> Vec<AdapterInfo> {
        self.select(false).0
    }

    /// Like [`candidates`](Self::candidates), and reserves a slot on the first link. Keep the
    /// slot until dialing finishes.
    pub fn select_for_dial(&self) -> (Vec<AdapterInfo>, Option<DialSlot>) {
        self.select(true)
    }

    fn select(&self, reserve: bool) -> (Vec<AdapterInfo>, Option<DialSlot>) {
        let mut g = self.lock();
        let mode = g.mode;
        let any_healthy = g.links.values().any(|l| l.cfg.enabled && l.info.usable() && l.healthy);
        // With no healthy link, still try the enabled ones rather than giving up.
        let mut links: Vec<&mut Link> = g
            .links
            .values_mut()
            .filter(|l| l.cfg.enabled && l.info.usable() && (l.healthy || !any_healthy))
            .collect();
        if links.is_empty() {
            return (Vec::new(), None);
        }
        let now = Instant::now();
        let best = match mode {
            Mode::Auto => pick_auto(&links, now),
            Mode::Equal => pick_equal(&mut links, now),
        };
        let slot = reserve.then(|| {
            let l = &mut links[best];
            l.last_start = Some(now);
            l.counters.pending.fetch_add(1, Relaxed);
            DialSlot(l.counters.clone())
        });
        let mut out: Vec<AdapterInfo> = links.iter().map(|l| l.info.clone()).collect();
        out[..=best].rotate_right(1);
        (out, slot)
    }

    /// Counts a new connection on a link until the guard is dropped.
    pub fn conn_start(&self, if_index: u32) -> Option<ConnGuard> {
        let mut g = self.lock();
        let l = g.links.get_mut(&if_index)?;
        let now = Instant::now();
        l.recent_flows = l.recent_flows_at(now) + 1.0;
        l.recent_at = Some(now);
        l.last_start = Some(now);
        l.total_conns += 1;
        l.counters.active.fetch_add(1, Relaxed);
        Some(ConnGuard(l.counters.clone()))
    }

    /// Records a failed dial. Timeouts and refusals only lower the link's priority briefly, so
    /// slow and flaky links keep adding their bandwidth. Only `address_gone` (the link's own
    /// address no longer exists) takes it out until the next adapter scan and probe.
    pub fn dial_failed(&self, if_index: u32, why: &str, address_gone: bool) {
        let mut g = self.lock();
        let Some(l) = g.links.get_mut(&if_index) else { return };
        l.failed_conns += 1;
        l.last_fail = Some(Instant::now());
        l.last_error = why.into();
        if address_gone {
            l.healthy = false;
            l.latency_ms = None;
        }
    }

    pub fn snapshot(&self) -> Snapshot {
        let g = self.lock();
        let now = Instant::now();
        let weight = |l: &Link| match (l.cfg.enabled && l.info.usable() && l.healthy, g.mode) {
            (false, _) => 0.0,
            (_, Mode::Equal) => l.equal_weight(now),
            (_, Mode::Auto) => l.auto_base(now),
        };
        let sum: f64 = g.links.values().map(weight).sum();
        let round = |v: f64, k: f64| (v * k).round() / k;

        let mut s = Snapshot::default();
        for l in g.links.values() {
            let w = weight(l);
            let (rx, tx) = (l.counters.rx_bytes.load(Relaxed), l.counters.tx_bytes.load(Relaxed));
            s.active_links += usize::from(w > 0.0);
            s.rx_mbps += l.rx_mbps;
            s.tx_mbps += l.tx_mbps;
            s.rx_bytes += rx;
            s.tx_bytes += tx;
            s.active_conns += l.active();
            s.adapters.push(AdapterState {
                info: l.info.clone(),
                config: l.cfg,
                healthy: l.healthy,
                latency_ms: l.latency_ms,
                estimated_mbps: round(l.measured_mbps.max(l.peak_mbps), 10.0),
                rx_mbps: round(l.rx_mbps, 100.0),
                tx_mbps: round(l.tx_mbps, 100.0),
                rx_bytes: rx,
                tx_bytes: tx,
                active_conns: l.active(),
                total_conns: l.total_conns,
                failed_conns: l.failed_conns,
                effective_share: if sum > 0.0 { round(w / sum * 100.0, 10.0) } else { 0.0 },
                last_error: l.last_error.clone(),
            });
        }
        s.rx_mbps = round(s.rx_mbps, 100.0);
        s.tx_mbps = round(s.tx_mbps, 100.0);
        s
    }
}

/// Auto: serve a link that has had no new connection for a few seconds, so every link keeps
/// working; otherwise the link with the most spare capacity per recent connection.
fn pick_auto(links: &[&mut Link], now: Instant) -> usize {
    let best_of = |only_untouched: bool| {
        links
            .iter()
            .enumerate()
            .filter(|(_, l)| !only_untouched || (l.recent_flows_at(now) < AUTO_UNTOUCHED_BELOW && l.pending() == 0))
            .map(|(i, l)| (i, l.auto_score(now)))
            .reduce(|a, b| if b.1 > a.1 { b } else { a })
            .map(|(i, _)| i)
    };
    best_of(true).or_else(|| best_of(false)).unwrap_or(0)
}

/// Equal: fill an idle link first, else the link with the fewest connections, ties round-robin.
fn pick_equal(links: &mut [&mut Link], now: Instant) -> usize {
    let is_busy = |l: &Link| {
        let just_started =
            l.active() > 0 && l.last_start.is_some_and(|t| now.saturating_duration_since(t) < Duration::from_secs(3));
        l.pending() > 0 || l.busy || just_started
    };
    let any_busy = links.iter().any(|l| is_busy(l));
    let any_idle = links.iter().any(|l| !is_busy(l));
    let idle_only = any_busy && any_idle;

    let mut total = 0.0;
    for l in links.iter_mut() {
        let w = l.equal_weight(now);
        total += w;
        l.round_robin += w;
    }
    let load = |l: &Link| {
        if idle_only {
            return 0;
        }
        l.active() + l.pending() + if l.failed_within(now, EQUAL_FAIL_COOLDOWN) { 100 } else { 0 }
    };
    let mut best: Option<usize> = None;
    for i in 0..links.len() {
        if idle_only && is_busy(links[i]) {
            continue;
        }
        let better = best.is_none_or(|b| {
            let (li, lb) = (load(links[i]), load(links[b]));
            li < lb || (li == lb && links[i].round_robin > links[b].round_robin)
        });
        if better {
            best = Some(i);
        }
    }
    let best = best.unwrap_or(0);
    links[best].round_robin -= total;
    best
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::AdapterKind;
    use std::net::Ipv4Addr;

    fn adapter(if_index: u32, name: &str, kind: AdapterKind, net: u8, link_mbps: u64) -> AdapterInfo {
        AdapterInfo {
            if_index,
            name: name.into(),
            kind,
            ipv4: Some(Ipv4Addr::new(192, 168, net, 50)),
            gateway: Some(Ipv4Addr::new(192, 168, net, 1)),
            link_mbps,
            up: true,
            ..Default::default()
        }
    }

    fn three() -> Vec<AdapterInfo> {
        vec![
            adapter(10, "Ethernet", AdapterKind::Ethernet, 1, 1000),
            adapter(20, "Wi-Fi", AdapterKind::WiFi, 2, 200),
            adapter(30, "USB Hotspot", AdapterKind::Cellular, 43, 100),
        ]
    }

    /// Latencies and speeds of the real PC: Ethernet 184, Wi-Fi 113, iPhone 58 Mbps.
    fn ready(mode: Mode) -> Balancer {
        let b = Balancer::new(mode);
        assert!(b.sync_adapters(three()).is_empty());
        for (i, ms, mbps) in [(10, 14, 184.0), (20, 47, 113.0), (30, 56, 58.0)] {
            b.set_health(i, Ok(ms));
            b.set_measured_speed(i, mbps);
        }
        b
    }

    fn has(b: &Balancer, idx: u32) -> bool {
        b.candidates().iter().any(|a| a.if_index == idx)
    }

    fn add_bytes(b: &Balancer, idx: u32, rx: u64) {
        b.lock().links[&idx].counters.rx_bytes.fetch_add(rx, Relaxed);
    }

    /// Opens n connections at once and returns how many each link got.
    fn burst(b: &Balancer, n: usize) -> [usize; 3] {
        let mut got = [0; 3];
        let mut slots = Vec::new();
        for _ in 0..n {
            let (c, slot) = b.select_for_dial();
            got[c[0].if_index as usize / 10 - 1] += 1;
            slots.push(slot);
        }
        got
    }

    #[test]
    fn equal_splits_exactly_and_skips_disabled() {
        let b = ready(Mode::Equal);
        b.set_enabled(30, false);
        let mut got = [0; 4];
        for _ in 0..100 {
            let c = b.candidates();
            assert_eq!(c.len(), 2);
            got[c[0].if_index as usize / 10] += 1;
        }
        assert_eq!(got, [0, 50, 50, 0]);
    }

    #[test]
    fn equal_gives_twelve_connections_four_each() {
        let b = ready(Mode::Equal);
        let mut conns = Vec::new();
        let mut got = [0; 4];
        for _ in 0..12 {
            let (c, _slot) = b.select_for_dial();
            conns.push(b.conn_start(c[0].if_index));
            got[c[0].if_index as usize / 10] += 1;
        }
        assert_eq!(got, [0, 4, 4, 4]);
        assert!(b.snapshot().adapters.iter().all(|a| (33.0..33.5).contains(&a.effective_share)));
    }

    #[test]
    fn auto_burst_uses_every_link_and_favours_faster_ones() {
        for n in [3, 6, 8, 16] {
            let [eth, wifi, phone] = burst(&ready(Mode::Auto), n);
            assert!(phone > 0 && eth >= wifi && wifi >= phone, "burst {n}: {eth}/{wifi}/{phone}");
        }
        assert!(burst(&ready(Mode::Auto), 16)[2] >= 3);
    }

    #[test]
    fn auto_sends_new_connections_to_spare_capacity() {
        for phone_failed in [false, true] {
            let b = ready(Mode::Auto);
            let mut conns: Vec<_> = [(10, 5), (20, 7), (30, 1)]
                .iter()
                .flat_map(|&(i, n)| (0..n).map(move |_| i))
                .map(|i| b.conn_start(i))
                .collect();
            for (i, n) in [(10, 20_000_000), (20, 8_000_000), (30, 2_000_000)] {
                add_bytes(&b, i, n);
            }
            b.sample_rates(Duration::from_secs(1));
            if phone_failed {
                b.dial_failed(30, "timed out", false);
            }
            let mut got = [0; 4];
            for _ in 0..12 {
                let (c, _slot) = b.select_for_dial();
                got[c[0].if_index as usize / 10] += 1;
                conns.push(b.conn_start(c[0].if_index));
            }
            assert!(got[3] >= 3 && got[1] > 0 && got[2] > 0, "failed={phone_failed}: {got:?}");
        }
    }

    #[test]
    fn auto_serves_a_neglected_link_first() {
        let b = ready(Mode::Auto);
        let _c: Vec<_> = (0..4).flat_map(|_| [b.conn_start(10), b.conn_start(20)]).collect();
        assert_eq!(b.candidates()[0].if_index, 30);
    }

    #[test]
    fn timeouts_never_drop_a_slow_link() {
        let b = ready(Mode::Auto);
        for _ in 0..10 {
            b.dial_failed(30, "timed out", false);
        }
        assert!(has(&b, 30));
    }

    #[test]
    fn lost_address_removes_a_link_until_it_returns() {
        let b = ready(Mode::Auto);
        b.dial_failed(20, "address not valid", true);
        assert!(!has(&b, 20));
        let mut list = three();
        list[1].ipv4 = Some(Ipv4Addr::new(192, 168, 2, 99));
        assert_eq!(b.sync_adapters(list), [20]);
        b.set_health(20, Ok(14));
        assert_eq!(b.candidates().len(), 3);
    }

    #[test]
    fn dead_link_pauses_after_three_probes_and_returns() {
        let b = ready(Mode::Auto);
        for _ in 1..PROBE_FAILS_BEFORE_PAUSE {
            b.set_health(30, Err("no internet"));
            assert!(has(&b, 30));
        }
        b.set_health(30, Err("no internet"));
        assert!(!has(&b, 30));
        b.set_health(30, Ok(300));
        assert!(has(&b, 30));
    }

    #[test]
    fn link_carrying_traffic_ignores_failed_probes() {
        let b = ready(Mode::Auto);
        add_bytes(&b, 10, 500_000);
        b.sample_rates(Duration::from_secs(1));
        (0..5).for_each(|_| b.set_health(10, Err("slow")));
        assert!(has(&b, 10));
    }

    #[test]
    fn all_links_down_still_tries_enabled_ones() {
        let b = ready(Mode::Auto);
        for i in [10, 20, 30] {
            (0..3).for_each(|_| b.set_health(i, Err("no internet")));
        }
        assert_eq!(b.candidates().len(), 3);
    }

    #[test]
    fn unplugged_link_is_reported_and_its_connections_end_cleanly() {
        let b = ready(Mode::Auto);
        let old = b.conn_start(30);
        assert_eq!(b.sync_adapters(three()[..2].to_vec()), [30]);
        b.sync_adapters(three());
        let new = b.conn_start(30);
        drop(old);
        assert_eq!(b.snapshot().active_conns, 1);
        drop(new);
        assert_eq!(b.snapshot().active_conns, 0);
    }

    #[test]
    fn saturated_link_is_asked_for_more_but_bounded() {
        let b = Balancer::new(Mode::Auto);
        let mut list = three();
        list[2].link_mbps = 0;
        b.sync_adapters(list);
        b.set_health(30, Ok(20));
        b.set_measured_speed(30, 20.0);
        let _c = b.conn_start(30);
        for _ in 0..20 {
            add_bytes(&b, 30, 2_500_000); // 40 Mbps
            b.sample_rates(Duration::from_millis(500));
        }
        let est = b.lock().links[&30].capacity_mbps();
        assert!((44.0..=40.0 * CAPACITY_PROBE_STEP / SATURATION_RATIO + 0.5).contains(&est), "{est}");
    }

    #[test]
    fn snapshot_reports_totals() {
        let b = ready(Mode::Auto);
        let c = b.conn_start(10);
        add_bytes(&b, 10, 1_250_000);
        b.sample_rates(Duration::from_secs(1));
        let s = b.snapshot();
        assert_eq!((s.active_links, s.active_conns, s.rx_bytes, s.rx_mbps), (3, 1, 1_250_000, 10.0));
        assert!(s.adapters[0].effective_share > s.adapters[1].effective_share);
        drop(c);
        assert_eq!(b.snapshot().active_conns, 0);
    }

    #[test]
    fn on_off_choice_survives_replugging() {
        let b = ready(Mode::Auto);
        b.set_enabled(30, false);
        b.sync_adapters(three()[..2].to_vec());
        b.sync_adapters(three());
        assert!(!b.is_enabled(30));
    }
}
