package balancer

import (
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"netcombine/internal/model"
)

// AdapterCounters holds lock-free atomic counters for hot-path packet relaying.
type AdapterCounters struct {
	RxBytes     atomic.Uint64
	TxBytes     atomic.Uint64
	ActiveConns atomic.Int64
}

type trackedAdapter struct {
	info      model.AdapterInfo
	cfg       model.AdapterConfig
	healthy   bool
	latencyMs int64
	lastError string

	counters AdapterCounters

	// Throughput & automatic capacity estimation
	prevTickRx   uint64
	prevTickTx   uint64
	rxMbps       float64
	txMbps       float64
	peakMbps     float64
	measuredMbps float64 // from pre-flight speed calibration

	totalConns  atomic.Uint64
	failedConns atomic.Uint64

	// Smooth weighted round-robin & in-flight dial reservation
	currentWeight    float64
	lastFailTime     time.Time
	lastFlowStart    time.Time
	probeFailCount   int
	consecDialFails  int
	activeTraffic    bool
	pendingDials     atomic.Int64

	// Auto mode: decaying count of connections handed to this link recently (see recentFlowsAt).
	recentFlows float64
	recentAt    time.Time
}

// Balancer automatically measures adapter capacities and distributes flows
// to saturate all healthy connections with zero manual weights.
type Balancer struct {
	mu       sync.RWMutex
	mode     model.BalancerMode
	adapters map[uint32]*trackedAdapter
	order    []uint32
	configs  map[string]model.AdapterConfig
}

// New creates a multi-WAN load balancer in the requested mode (ModeAuto or ModeEqual).
func New(mode model.BalancerMode) *Balancer {
	if mode != model.ModeEqual {
		mode = model.ModeAuto
	}
	return &Balancer{
		mode:     mode,
		adapters: make(map[uint32]*trackedAdapter),
		configs:  make(map[string]model.AdapterConfig),
	}
}

// Mode returns the current scheduling mode (ModeAuto or ModeEqual).
func (b *Balancer) Mode() model.BalancerMode {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.mode
}

// SetMode switches between ModeEqual and ModeAuto immediately and resets round-robin accumulators.
func (b *Balancer) SetMode(mode model.BalancerMode) {
	if mode != model.ModeEqual {
		mode = model.ModeAuto
	}
	b.mu.Lock()
	b.mode = mode
	for _, ta := range b.adapters {
		ta.currentWeight = 0
	}
	b.mu.Unlock()
}

// SetConfigs updates per-adapter configuration keyed by adapter name.
func (b *Balancer) SetConfigs(configs map[string]model.AdapterConfig) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for name, cfg := range configs {
		b.configs[name] = cfg
	}
	for _, ta := range b.adapters {
		if cfg, ok := b.configs[ta.info.Name]; ok {
			ta.cfg = cfg
		}
	}
	b.rebuildOrderLocked()
}

// UpdateAdapterConfig updates a single adapter's enabled toggle by IfIndex immediately.
func (b *Balancer) UpdateAdapterConfig(ifIndex uint32, cfg model.AdapterConfig) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	ta, ok := b.adapters[ifIndex]
	if !ok {
		return false
	}
	ta.cfg = cfg
	b.configs[ta.info.Name] = cfg
	if !cfg.Enabled {
		ta.rxMbps = 0
		ta.txMbps = 0
		ta.activeTraffic = false
		ta.pendingDials.Store(0)
	} else {
		ta.probeFailCount = 0
		ta.consecDialFails = 0
		ta.currentWeight = 0
		ta.lastFailTime = time.Time{}
		ta.lastFlowStart = time.Time{}
		ta.lastError = ""
		ta.pendingDials.Store(0)
		if ta.info.Up && ta.info.Gateway != "" && ta.info.IPv4 != "" {
			ta.healthy = true
		}
	}
	b.rebuildOrderLocked()
	return true
}

// IsEnabled reports whether the specified adapter currently exists and is enabled.
func (b *Balancer) IsEnabled(ifIndex uint32) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	ta, ok := b.adapters[ifIndex]
	return ok && ta.cfg.Enabled
}

// AdapterInfo returns the latest metadata snapshot for a tracked adapter.
func (b *Balancer) AdapterInfo(ifIndex uint32) (model.AdapterInfo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	ta, ok := b.adapters[ifIndex]
	if !ok {
		return model.AdapterInfo{}, false
	}
	return ta.info, true
}

// SyncAdapters refreshes the known Windows adapters while preserving telemetry & user toggles.
// Returns interface indices whose active connections must be closed immediately (IP changed, down, or removed).
func (b *Balancer) SyncAdapters(list []model.AdapterInfo) []uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()

	var dropped []uint32
	seen := make(map[uint32]bool, len(list))
	for _, info := range list {
		seen[info.IfIndex] = true
		ta, exists := b.adapters[info.IfIndex]
		if !exists {
			cfg, hasCfg := b.configs[info.Name]
			if !hasCfg {
				cfg = model.AdapterConfig{
					Enabled: info.Up && info.Gateway != "",
				}
				b.configs[info.Name] = cfg
			}
			ta = &trackedAdapter{
				info:      info,
				cfg:       cfg,
				healthy:   info.Up && info.Gateway != "",
				latencyMs: -1,
			}
			b.adapters[info.IfIndex] = ta
		} else {
			prevIP := ta.info.IPv4
			prevUp := ta.info.Up && ta.info.Gateway != ""
			nowUp := info.Up && info.Gateway != "" && info.IPv4 != ""
			ta.info = info
			if !nowUp || (prevUp && prevIP != "" && prevIP != info.IPv4) {
				ta.healthy = false
				ta.rxMbps = 0
				ta.txMbps = 0
				ta.activeTraffic = false
				dropped = append(dropped, info.IfIndex)
			}
		}
	}

	for idx := range b.adapters {
		if !seen[idx] {
			delete(b.adapters, idx)
			dropped = append(dropped, idx)
		}
	}
	b.rebuildOrderLocked()
	return dropped
}

func (b *Balancer) rebuildOrderLocked() {
	order := make([]uint32, 0, len(b.adapters))
	for idx := range b.adapters {
		order = append(order, idx)
	}
	sort.Slice(order, func(i, j int) bool {
		return order[i] < order[j]
	})
	b.order = order
}

// SetMeasuredSpeed stores the pre-flight calibrated real internet capacity (Mbps) for an adapter.
func (b *Balancer) SetMeasuredSpeed(ifIndex uint32, mbps float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ta, ok := b.adapters[ifIndex]; ok && mbps > 0 {
		ta.measuredMbps = mbps
		if mbps > ta.peakMbps {
			ta.peakMbps = mbps
		}
	}
}

// probeFailsBeforePause is how many consecutive failed reachability probes (one every ~4 s)
// pause an idle link. Slow or jittery links pass probes; only a link with no internet at all
// is paused, and the next successful probe brings it straight back.
const probeFailsBeforePause = 3

// SetHealth updates the probed health and latency of an adapter.
// A healthy adapter is paused only after probeFailsBeforePause consecutive failures while it
// carries no traffic.
func (b *Balancer) SetHealth(ifIndex uint32, healthy bool, latencyMs int64, errMsg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ta, ok := b.adapters[ifIndex]
	if !ok {
		return
	}
	if !ta.info.Up || ta.info.Gateway == "" {
		ta.healthy = false
		ta.probeFailCount = 0
		ta.lastError = "Adapter disconnected"
		return
	}
	if healthy {
		ta.healthy = true
		ta.probeFailCount = 0
		ta.consecDialFails = 0
		ta.latencyMs = latencyMs
		ta.lastError = ""
		return
	}

	ta.probeFailCount++
	if ta.healthy && (ta.activeTraffic || ta.probeFailCount < probeFailsBeforePause) {
		return
	}
	ta.healthy = false
	ta.latencyMs = -1
	ta.lastError = errMsg
}

// SampleRates computes Rx/Tx Mbps over the elapsed interval and updates live peak capacity.
func (b *Balancer) SampleRates(elapsed time.Duration) {
	secs := elapsed.Seconds()
	if secs <= 0.05 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	const alpha = 0.55
	for _, ta := range b.adapters {
		rx := ta.counters.RxBytes.Load()
		tx := ta.counters.TxBytes.Load()
		dRx := rx - ta.prevTickRx
		dTx := tx - ta.prevTickTx
		ta.prevTickRx = rx
		ta.prevTickTx = tx
		ta.activeTraffic = (dRx + dTx) > 16*1024

		instRxMbps := (float64(dRx) * 8.0) / (secs * 1_000_000.0)
		instTxMbps := (float64(dTx) * 8.0) / (secs * 1_000_000.0)

		if ta.rxMbps == 0 {
			ta.rxMbps = instRxMbps
		} else {
			ta.rxMbps = alpha*instRxMbps + (1-alpha)*ta.rxMbps
		}
		if ta.txMbps == 0 {
			ta.txMbps = instTxMbps
		} else {
			ta.txMbps = alpha*instTxMbps + (1-alpha)*ta.txMbps
		}
		if ta.rxMbps < 0.001 {
			ta.rxMbps = 0
		}
		if ta.txMbps < 0.001 {
			ta.txMbps = 0
		}

		smoothedTotal := ta.rxMbps + ta.txMbps
		if ta.info.LinkMbps > 0 && smoothedTotal > float64(ta.info.LinkMbps) {
			smoothedTotal = float64(ta.info.LinkMbps)
		}
		if smoothedTotal > ta.peakMbps {
			ta.peakMbps = smoothedTotal
		} else if ta.peakMbps > 0 {
			ta.peakMbps *= 0.997
		}

		// Ask for more: a link running near its estimated capacity probably has headroom we
		// haven't seen yet, so raise the estimate and let Auto mode hand it more connections.
		// If it can't deliver, live traffic stays below the new estimate and the peak decays.
		if b.mode == model.ModeAuto && ta.cfg.Enabled && ta.healthy && ta.counters.ActiveConns.Load() > 0 {
			capNow := b.estimatedCapacityMbps(ta)
			if smoothedTotal >= capNow*saturationRatio {
				raised := capNow * capacityProbeStep
				if ta.info.LinkMbps > 0 && raised > float64(ta.info.LinkMbps) {
					raised = float64(ta.info.LinkMbps)
				}
				if raised > ta.peakMbps {
					ta.peakMbps = raised
				}
			}
		}
	}
}

const (
	// saturationRatio is how close to its estimated capacity a link must run to be probed upward.
	saturationRatio = 0.85
	// capacityProbeStep is the factor the estimate grows by each sample while saturated.
	capacityProbeStep = 1.10
)

// SelectCandidates picks the best adapter for a new flow to maximize total multi-WAN throughput,
// returning backup adapters right behind it for instant failover.
func (b *Balancer) SelectCandidates() []model.AdapterInfo {
	cands, _ := b.selectInternal(false)
	return cands
}

// SelectForDial atomically selects candidates and reserves a pending dial slot on the primary
// candidate so simultaneous connection bursts spread across all active adapters immediately.
// Callers must invoke ReleaseDial(reservedIfIndex) once dialing completes.
func (b *Balancer) SelectForDial() ([]model.AdapterInfo, uint32) {
	return b.selectInternal(true)
}

// ReleaseDial releases a dial slot reserved by SelectForDial.
func (b *Balancer) ReleaseDial(ifIndex uint32) {
	if ifIndex == 0 {
		return
	}
	b.mu.RLock()
	ta, ok := b.adapters[ifIndex]
	b.mu.RUnlock()
	if ok {
		if ta.pendingDials.Add(-1) < 0 {
			ta.pendingDials.Store(0)
		}
	}
}

func (b *Balancer) selectInternal(reserve bool) ([]model.AdapterInfo, uint32) {
	b.mu.Lock()
	defer b.mu.Unlock()

	eligible := make([]*trackedAdapter, 0, len(b.order))
	for _, idx := range b.order {
		ta := b.adapters[idx]
		if ta.cfg.Enabled && ta.info.Up && ta.info.Gateway != "" && ta.info.IPv4 != "" && ta.healthy {
			eligible = append(eligible, ta)
		}
	}
	if len(eligible) == 0 {
		for _, idx := range b.order {
			ta := b.adapters[idx]
			if ta.cfg.Enabled && ta.info.Up && ta.info.Gateway != "" && ta.info.IPv4 != "" {
				eligible = append(eligible, ta)
			}
		}
	}
	if len(eligible) == 0 {
		return nil, 0
	}

	now := time.Now()
	var bestIdx int
	if b.mode == model.ModeEqual {
		bestIdx = b.pickEqualLocked(eligible, now)
	} else {
		bestIdx = b.pickAutoLocked(eligible, now)
	}

	var reserved uint32
	if reserve {
		chosen := eligible[bestIdx]
		chosen.pendingDials.Add(1)
		chosen.lastFlowStart = now
		reserved = chosen.info.IfIndex
	}

	res := make([]model.AdapterInfo, 0, len(eligible))
	res = append(res, eligible[bestIdx].info)
	for i, ta := range eligible {
		if i != bestIdx {
			res = append(res, ta.info)
		}
	}
	return res, reserved
}

// pickAutoLocked chooses the link a new connection should use in Auto mode.
//
// A link nobody has given a new connection for a few seconds is served first, so every
// enabled link keeps carrying traffic. Otherwise the link with the highest score wins: its
// spare capacity (estimate minus what it carries right now), divided by the connections it
// was handed in the last few seconds. Idle keep-alive sockets don't count as load, and the
// recent-connection count decays, so the choice tracks what each link is actually doing.
func (b *Balancer) pickAutoLocked(eligible []*trackedAdapter, now time.Time) int {
	bestIdx, bestScore := -1, -math.MaxFloat64
	for i, ta := range eligible {
		if ta.recentFlowsAt(now) >= autoUntouchedBelow || ta.pendingDials.Load() > 0 {
			continue
		}
		if s := b.autoScoreLocked(ta); s > bestScore {
			bestIdx, bestScore = i, s
		}
	}
	if bestIdx >= 0 {
		return bestIdx
	}
	bestIdx, bestScore = 0, -math.MaxFloat64
	for i, ta := range eligible {
		if s := b.autoScoreLocked(ta); s > bestScore {
			bestIdx, bestScore = i, s
		}
	}
	return bestIdx
}

// pickEqualLocked chooses the link a new connection should use in Equal mode:
//  1. Fill any idle healthy adapter first (ignoring stale keep-alive sockets).
//  2. Otherwise pick the healthy adapter with the lowest active load (breaking ties via equal smooth round-robin)
//     so every enabled healthy adapter receives an equal share of connections while failing links step back cleanly.
func (b *Balancer) pickEqualLocked(eligible []*trackedAdapter, now time.Time) int {
	hasBusy := false
	bestIdleIdx := -1
	bestIdleWeight := -math.MaxFloat64
	for i, ta := range eligible {
		activeConns := ta.counters.ActiveConns.Load()
		pending := ta.pendingDials.Load()
		recentStart := activeConns > 0 && !ta.lastFlowStart.IsZero() && now.Sub(ta.lastFlowStart) < 3*time.Second
		busy := pending > 0 || ta.activeTraffic || recentStart
		if busy {
			hasBusy = true
		} else {
			w := b.autoScoreLocked(ta)
			score := ta.currentWeight + w
			if score > bestIdleWeight {
				bestIdleWeight = score
				bestIdleIdx = i
			}
		}
	}

	bestIdx := 0
	if hasBusy && bestIdleIdx >= 0 {
		bestIdx = bestIdleIdx
		var totalWeight float64
		for _, ta := range eligible {
			w := b.autoScoreLocked(ta)
			totalWeight += w
			ta.currentWeight += w
		}
		eligible[bestIdx].currentWeight -= totalWeight
	} else {
		// Pick the healthy adapter with fewest active flows and break ties evenly.
		minAdjustedLoad := math.MaxFloat64
		bestRR := -math.MaxFloat64
		var totalWeight float64
		for i, ta := range eligible {
			w := b.autoScoreLocked(ta)
			totalWeight += w
			ta.currentWeight += w

			load := float64(ta.counters.ActiveConns.Load() + ta.pendingDials.Load())
			effLoad := load
			if !ta.lastFailTime.IsZero() && now.Sub(ta.lastFailTime) < 10*time.Second {
				effLoad += 100.0
			}
			if effLoad < minAdjustedLoad || (effLoad == minAdjustedLoad && ta.currentWeight > bestRR) {
				minAdjustedLoad = effLoad
				bestRR = ta.currentWeight
				bestIdx = i
			}
		}
		eligible[bestIdx].currentWeight -= totalWeight
	}
	return bestIdx
}

// Auto-mode tuning.
const (
	// autoCapacityExponent compresses speed differences: one connection rarely fills a link,
	// so strict speed-proportional sharing left slower links (phones) with almost nothing.
	autoCapacityExponent = 0.5
	// autoRecentTau is how long a newly handed-out connection keeps counting as load (time constant).
	autoRecentTau = 3 * time.Second
	// autoUntouchedBelow: a link whose recent-connection count decayed below this is served first.
	autoUntouchedBelow = 0.35
	// autoFailPenalty and autoFailCooldown soften a link right after a failed dial.
	autoFailPenalty  = 0.6
	autoFailCooldown = 5 * time.Second
	// autoBusyWeight is how strongly current traffic lowers a link's spare-capacity score.
	autoBusyWeight = 0.8
)

// recentFlowsAt returns the decayed count of connections handed to this link recently.
func (ta *trackedAdapter) recentFlowsAt(now time.Time) float64 {
	if ta.recentFlows == 0 || ta.recentAt.IsZero() {
		return 0
	}
	dt := now.Sub(ta.recentAt)
	if dt <= 0 {
		return ta.recentFlows
	}
	return ta.recentFlows * math.Exp(-dt.Seconds()/autoRecentTau.Seconds())
}

func (b *Balancer) estimatedCapacityMbps(ta *trackedAdapter) float64 {
	live := ta.rxMbps + ta.txMbps
	capMbps := math.Max(ta.measuredMbps, math.Max(ta.peakMbps, live))
	if capMbps < 15.0 {
		// Before calibration/traffic, give a modest baseline influenced gently by physical link speed
		if ta.info.LinkMbps > 0 {
			capMbps = math.Max(15.0, math.Min(float64(ta.info.LinkMbps)*0.25, 100.0))
		} else {
			capMbps = 25.0
		}
	}
	return capMbps
}

func (b *Balancer) autoScoreLocked(ta *trackedAdapter) float64 {
	if b.mode == model.ModeEqual {
		w := 100.0
		if !ta.lastFailTime.IsZero() && time.Since(ta.lastFailTime) < 10*time.Second {
			w = 10.0
		}
		return w
	}

	// Auto: what a new connection could get here, shared with the connections this link was
	// handed in the last few seconds.
	// Dials still connecting count too, so a burst of simultaneous connections spreads out.
	now := time.Now()
	return b.autoBaseScoreLocked(ta, now) / (1 + ta.recentFlowsAt(now) + float64(ta.pendingDials.Load()))
}

// autoBaseScoreLocked rates a link's spare capacity in Auto mode: its (compressed) speed
// estimate, lowered by how busy it is right now, by latency, and briefly after a failed dial.
func (b *Balancer) autoBaseScoreLocked(ta *trackedAdapter, now time.Time) float64 {
	capMbps := b.estimatedCapacityMbps(ta)

	util := (ta.rxMbps + ta.txMbps) / capMbps
	if util > 1 {
		util = 1
	} else if util < 0 {
		util = 0
	}
	headroom := 1 - autoBusyWeight*util

	latencyFactor := 1.0
	if ta.latencyMs > 0 {
		latencyFactor = math.Max(0.82, math.Min(1.15, 110.0/float64(ta.latencyMs+70)))
	}

	penalty := 1.0
	if !ta.lastFailTime.IsZero() && now.Sub(ta.lastFailTime) < autoFailCooldown {
		penalty = autoFailPenalty
	}

	return math.Pow(capMbps, autoCapacityExponent) * headroom * latencyFactor * penalty
}

// shareWeightLocked is the weight shown as each link's traffic share: Equal's flat weights,
// or Auto's spare-capacity score without the short-lived per-connection part, so the share
// on screen doesn't jump with every new connection.
func (b *Balancer) shareWeightLocked(ta *trackedAdapter) float64 {
	if b.mode == model.ModeEqual {
		return b.autoScoreLocked(ta)
	}
	return b.autoBaseScoreLocked(ta, time.Now())
}

// RecordConnStart increments active & total connection counters and returns lock-free atomic counters.
func (b *Balancer) RecordConnStart(ifIndex uint32) *AdapterCounters {
	b.mu.Lock()
	ta, ok := b.adapters[ifIndex]
	if ok {
		now := time.Now()
		ta.lastFlowStart = now
		ta.consecDialFails = 0
		ta.recentFlows = ta.recentFlowsAt(now) + 1
		ta.recentAt = now
	}
	b.mu.Unlock()
	if !ok {
		return nil
	}
	ta.counters.ActiveConns.Add(1)
	ta.totalConns.Add(1)
	return &ta.counters
}

// RecordConnEnd decrements the active connection counter.
func (b *Balancer) RecordConnEnd(ifIndex uint32) {
	b.mu.RLock()
	ta, ok := b.adapters[ifIndex]
	b.mu.RUnlock()
	if ok {
		ta.counters.ActiveConns.Add(-1)
	}
}

// RecordDialFailure records a connection dial error and applies a temporary cooldown (a lower
// weight for a few seconds). Timeouts and refused or reset connections never take a link out
// of rotation: slow and flaky links (phone tethering) keep adding their bandwidth.
// A link is only marked down when the error shows its IP address or interface is gone, and the
// caller then re-scans Windows adapters to confirm. Returns true in that case.
func (b *Balancer) RecordDialFailure(ifIndex uint32, errMsg string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	ta, ok := b.adapters[ifIndex]
	if !ok {
		return false
	}
	ta.failedConns.Add(1)
	ta.lastFailTime = time.Now()
	ta.lastError = errMsg
	ta.consecDialFails++

	if interfaceGone(errMsg) {
		ta.healthy = false
		ta.latencyMs = -1
		return true
	}
	return false
}

// interfaceGone reports whether a dial error means the adapter's address or interface no
// longer exists (as opposed to a slow, lossy or briefly unreachable path).
func interfaceGone(errMsg string) bool {
	lower := strings.ToLower(errMsg)
	return strings.Contains(lower, "not valid in its context") ||
		strings.Contains(lower, "network is unreachable") ||
		strings.Contains(lower, "bind:")
}

// RecordBytes adds relayed bytes to an adapter's counters.
func (b *Balancer) RecordBytes(ifIndex uint32, rx, tx uint64) {
	b.mu.RLock()
	ta, ok := b.adapters[ifIndex]
	b.mu.RUnlock()
	if ok {
		if rx > 0 {
			ta.counters.RxBytes.Add(rx)
		}
		if tx > 0 {
			ta.counters.TxBytes.Add(tx)
		}
	}
}

// Snapshot returns a UI-ready copy of all adapters and aggregate metrics.
func (b *Balancer) Snapshot() (adapters []model.AdapterState, totalRxMbps, totalTxMbps float64, totalRxBytes, totalTxBytes uint64, totalActive int64, activeCount int) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	var weightSum float64
	rawWeights := make(map[uint32]float64, len(b.order))
	for _, idx := range b.order {
		ta := b.adapters[idx]
		if ta.cfg.Enabled && ta.info.Up && ta.info.Gateway != "" && ta.healthy {
			activeCount++
			w := b.shareWeightLocked(ta)
			rawWeights[idx] = w
			weightSum += w
		}
	}

	adapters = make([]model.AdapterState, 0, len(b.order))
	for _, idx := range b.order {
		ta := b.adapters[idx]
		rxB := ta.counters.RxBytes.Load()
		txB := ta.counters.TxBytes.Load()
		act := ta.counters.ActiveConns.Load()

		share := 0.0
		if weightSum > 0 {
			if w, ok := rawWeights[idx]; ok {
				share = (w / weightSum) * 100.0
			}
		}

		est := math.Max(ta.measuredMbps, ta.peakMbps)
		adapters = append(adapters, model.AdapterState{
			Info:           ta.info,
			Config:         ta.cfg,
			Healthy:        ta.healthy,
			LatencyMs:      ta.latencyMs,
			EstimatedMbps:  math.Round(est*10) / 10,
			RxMbps:         math.Round(ta.rxMbps*100) / 100,
			TxMbps:         math.Round(ta.txMbps*100) / 100,
			RxBytes:        rxB,
			TxBytes:        txB,
			ActiveConns:    act,
			TotalConns:     ta.totalConns.Load(),
			FailedConns:    ta.failedConns.Load(),
			EffectiveShare: math.Round(share*10) / 10,
			LastError:      ta.lastError,
		})

		totalRxMbps += ta.rxMbps
		totalTxMbps += ta.txMbps
		totalRxBytes += rxB
		totalTxBytes += txB
		totalActive += act
	}

	totalRxMbps = math.Round(totalRxMbps*100) / 100
	totalTxMbps = math.Round(totalTxMbps*100) / 100
	return
}

// GetConfigs returns a copy of stored adapter configurations.
func (b *Balancer) GetConfigs() map[string]model.AdapterConfig {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make(map[string]model.AdapterConfig, len(b.configs))
	for k, v := range b.configs {
		out[k] = v
	}
	return out
}
