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

// SetHealth updates the probed health and latency of an adapter.
// Requires 2 consecutive probe failures (or zero active traffic) before marking a healthy adapter down.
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
	if ta.healthy && (ta.activeTraffic || ta.probeFailCount < 2) {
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
	}
}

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

	// Equal-share scheduling:
	// 1. Fill any idle healthy adapter first (ignoring stale keep-alive sockets).
	// 2. Otherwise pick the healthy adapter with the lowest active load (breaking ties via equal smooth round-robin)
	//    so every enabled healthy adapter receives an equal share of connections while failing links step back cleanly.
	hasBusy := false
	bestIdleIdx := -1
	bestIdleWeight := -math.MaxFloat64
	now := time.Now()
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
	} else if b.mode == model.ModeEqual {
		// Equal mode: pick the healthy adapter with fewest active flows and break ties evenly.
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
	} else {
		// Auto mode: distribute via Smooth Weighted Round-Robin using capacity/latency/load scores.
		bestScore := -math.MaxFloat64
		var totalWeight float64
		for i, ta := range eligible {
			w := b.autoScoreLocked(ta)
			totalWeight += w
			ta.currentWeight += w
			if ta.currentWeight > bestScore {
				bestScore = ta.currentWeight
				bestIdx = i
			}
		}
		eligible[bestIdx].currentWeight -= totalWeight
	}

	var reserved uint32
	if reserve {
		eligible[bestIdx].pendingDials.Add(1)
		eligible[bestIdx].lastFlowStart = now
		reserved = eligible[bestIdx].info.IfIndex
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

	capMbps := b.estimatedCapacityMbps(ta)
	capScore := math.Pow(capMbps, 0.85) * 3.0

	latencyFactor := 1.0
	if ta.latencyMs > 0 {
		latencyFactor = math.Max(0.82, math.Min(1.15, 110.0/float64(ta.latencyMs+70)))
	}

	penalty := 1.0
	if !ta.lastFailTime.IsZero() && time.Since(ta.lastFailTime) < 10*time.Second {
		penalty = 0.2
	}

	active := ta.counters.ActiveConns.Load()
	conns := float64(active + ta.pendingDials.Load())
	loadDivisor := 1.0 + conns*0.65
	idleBoost := 1.0
	if conns == 0 {
		idleBoost = 1.6
	}

	congestionFactor := 1.0
	if active >= 2 && !ta.lastFlowStart.IsZero() && time.Since(ta.lastFlowStart) > 2*time.Second {
		live := ta.rxMbps + ta.txMbps
		if live < capMbps*0.25 {
			congestionFactor = 0.7
		}
	}

	w := (capScore * latencyFactor * penalty * idleBoost * congestionFactor) / loadDivisor
	if w < 1.0 {
		w = 1.0
	}
	return w
}

// RecordConnStart increments active & total connection counters and returns lock-free atomic counters.
func (b *Balancer) RecordConnStart(ifIndex uint32) *AdapterCounters {
	b.mu.Lock()
	ta, ok := b.adapters[ifIndex]
	if ok {
		ta.lastFlowStart = time.Now()
		ta.consecDialFails = 0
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

// RecordDialFailure records a connection dial error, applies a temporary cooldown,
// and marks an adapter offline immediately when its IP/interface disappears or fails repeatedly.
// Returns true when callers should refresh Windows adapter state immediately.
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

	lower := strings.ToLower(errMsg)
	hardDrop := strings.Contains(lower, "not valid in its context") ||
		strings.Contains(lower, "unreachable host") ||
		strings.Contains(lower, "network is unreachable") ||
		strings.Contains(lower, "bind:")
	if hardDrop || ta.consecDialFails >= 3 {
		ta.healthy = false
		ta.latencyMs = -1
		return true
	}
	return false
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
			w := b.autoScoreLocked(ta)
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
