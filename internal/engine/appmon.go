package engine

import (
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"netcombine/internal/model"
	"netcombine/internal/netwin"
)

// AppCounters holds lock-free atomic byte/connection counters for an application (or app+adapter pair).
type AppCounters struct {
	RxBytes     atomic.Uint64
	TxBytes     atomic.Uint64
	ActiveConns atomic.Int64
}

type trackedAppIf struct {
	ifIndex    uint32
	counters   AppCounters
	prevTickRx uint64
	prevTickTx uint64
	rateMbps   float64
}

type trackedApp struct {
	name       string
	exePath    string
	counters   AppCounters
	prevTickRx uint64
	prevTickTx uint64
	rxMbps     float64
	txMbps     float64
	lastSeen   time.Time
	byIf       map[uint32]*trackedAppIf
}

// AppTracker aggregates real-time per-application bandwidth and per-adapter share across all WANs.
type AppTracker struct {
	mu   sync.RWMutex
	apps map[string]*trackedApp
}

// NewAppTracker creates a real-time per-application bandwidth tracker.
func NewAppTracker() *AppTracker {
	return &AppTracker{
		apps: make(map[string]*trackedApp),
	}
}

// RecordFlowStart increments active flow count for appName and returns total and per-adapter atomic counters.
func (t *AppTracker) RecordFlowStart(appName, exePath string, ifIndex uint32) (*AppCounters, *AppCounters) {
	if appName == "" {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ta, ok := t.apps[appName]
	if !ok {
		ta = &trackedApp{
			name:    appName,
			exePath: exePath,
			byIf:    make(map[uint32]*trackedAppIf),
		}
		t.apps[appName] = ta
	} else if ta.exePath == "" && exePath != "" {
		ta.exePath = exePath
	}
	ta.lastSeen = time.Now()
	ta.counters.ActiveConns.Add(1)

	var ifCounters *AppCounters
	if ifIndex != 0 {
		ti, exists := ta.byIf[ifIndex]
		if !exists {
			ti = &trackedAppIf{ifIndex: ifIndex}
			ta.byIf[ifIndex] = ti
		}
		ti.counters.ActiveConns.Add(1)
		ifCounters = &ti.counters
	}
	return &ta.counters, ifCounters
}

// RecordFlowEnd decrements active flow counts for an app and its adapter counters.
func (t *AppTracker) RecordFlowEnd(c, ifC *AppCounters) {
	if c != nil {
		if c.ActiveConns.Add(-1) < 0 {
			c.ActiveConns.Store(0)
		}
	}
	if ifC != nil {
		if ifC.ActiveConns.Add(-1) < 0 {
			ifC.ActiveConns.Store(0)
		}
	}
}

// Reset zeroes active rates and active flow counts when combining stops.
func (t *AppTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, ta := range t.apps {
		ta.rxMbps = 0
		ta.txMbps = 0
		ta.counters.ActiveConns.Store(0)
		for _, ti := range ta.byIf {
			ti.rateMbps = 0
			ti.counters.ActiveConns.Store(0)
		}
	}
}

// SampleRates updates EMA-smoothed Rx/Tx Mbps per tracked app and per adapter over elapsed.
func (t *AppTracker) SampleRates(elapsed time.Duration) {
	secs := elapsed.Seconds()
	if secs <= 0.05 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	const alpha = 0.55
	now := time.Now()
	for name, ta := range t.apps {
		rx := ta.counters.RxBytes.Load()
		tx := ta.counters.TxBytes.Load()
		dRx := rx - ta.prevTickRx
		dTx := tx - ta.prevTickTx
		ta.prevTickRx = rx
		ta.prevTickTx = tx

		instRx := (float64(dRx) * 8.0) / (secs * 1_000_000.0)
		instTx := (float64(dTx) * 8.0) / (secs * 1_000_000.0)

		if ta.rxMbps == 0 {
			ta.rxMbps = instRx
		} else {
			ta.rxMbps = alpha*instRx + (1-alpha)*ta.rxMbps
		}
		if ta.txMbps == 0 {
			ta.txMbps = instTx
		} else {
			ta.txMbps = alpha*instTx + (1-alpha)*ta.txMbps
		}
		if ta.rxMbps < 0.001 {
			ta.rxMbps = 0
		}
		if ta.txMbps < 0.001 {
			ta.txMbps = 0
		}

		for _, ti := range ta.byIf {
			irx := ti.counters.RxBytes.Load()
			itx := ti.counters.TxBytes.Load()
			di := (irx - ti.prevTickRx) + (itx - ti.prevTickTx)
			ti.prevTickRx = irx
			ti.prevTickTx = itx
			inst := (float64(di) * 8.0) / (secs * 1_000_000.0)
			if ti.rateMbps == 0 {
				ti.rateMbps = inst
			} else {
				ti.rateMbps = alpha*inst + (1-alpha)*ti.rateMbps
			}
			if ti.rateMbps < 0.001 {
				ti.rateMbps = 0
			}
		}

		if dRx+dTx > 0 || ta.counters.ActiveConns.Load() > 0 {
			ta.lastSeen = now
		} else if !ta.lastSeen.IsZero() && now.Sub(ta.lastSeen) > 5*time.Minute {
			delete(t.apps, name)
		}
	}
}

// Top returns the top limit applications sorted by live bandwidth, active connections, and total volume.
func (t *AppTracker) Top(limit int, running bool, idleFallback []netwin.IdleAppInfo, adapters []model.AdapterState) []model.AppUsageState {
	if limit <= 0 {
		return nil
	}

	adMeta := make(map[uint32]model.AdapterInfo, len(adapters))
	for _, a := range adapters {
		adMeta[a.Info.IfIndex] = a.Info
	}

	t.mu.RLock()
	items := make([]model.AppUsageState, 0, len(t.apps))
	var totalRate float64
	for _, ta := range t.apps {
		rxB := ta.counters.RxBytes.Load()
		txB := ta.counters.TxBytes.Load()
		conns := ta.counters.ActiveConns.Load()
		if !running && rxB == 0 && txB == 0 {
			continue
		}

		var shares []model.AppAdapterShare
		var sumIfRate float64
		var sumIfBytes uint64
		for _, ti := range ta.byIf {
			sumIfRate += ti.rateMbps
			sumIfBytes += ti.counters.RxBytes.Load() + ti.counters.TxBytes.Load()
		}
		for _, ti := range ta.byIf {
			var pct float64
			if sumIfRate > 0.05 {
				pct = (ti.rateMbps / sumIfRate) * 100.0
			} else if sumIfBytes > 0 {
				b := ti.counters.RxBytes.Load() + ti.counters.TxBytes.Load()
				pct = (float64(b) / float64(sumIfBytes)) * 100.0
			}
			if pct < 0.5 {
				continue
			}
			info, ok := adMeta[ti.ifIndex]
			if !ok {
				continue
			}
			shares = append(shares, model.AppAdapterShare{
				IfIndex: ti.ifIndex,
				Name:    info.Name,
				Kind:    info.Kind,
				Percent: math.Round(pct*10) / 10,
			})
		}
		sort.Slice(shares, func(i, j int) bool {
			return shares[i].IfIndex < shares[j].IfIndex
		})

		rate := ta.rxMbps + ta.txMbps
		totalRate += rate
		items = append(items, model.AppUsageState{
			Name:          ta.name,
			ExePath:       ta.exePath,
			RxMbps:        math.Round(ta.rxMbps*100) / 100,
			TxMbps:        math.Round(ta.txMbps*100) / 100,
			RxBytes:       rxB,
			TxBytes:       txB,
			ActiveConns:   conns,
			AdapterShares: shares,
		})
	}
	t.mu.RUnlock()

	if len(items) == 0 && len(idleFallback) > 0 {
		for _, a := range idleFallback {
			if a.Conns <= 0 {
				continue
			}
			items = append(items, model.AppUsageState{
				Name:        a.Name,
				ExePath:     a.ExePath,
				ActiveConns: a.Conns,
			})
		}
	}

	if len(items) == 0 {
		return nil
	}

	sort.Slice(items, func(i, j int) bool {
		ri := items[i].RxMbps + items[i].TxMbps
		rj := items[j].RxMbps + items[j].TxMbps
		if math.Abs(ri-rj) > 0.05 {
			return ri > rj
		}
		if items[i].ActiveConns != items[j].ActiveConns {
			return items[i].ActiveConns > items[j].ActiveConns
		}
		bi := items[i].RxBytes + items[i].TxBytes
		bj := items[j].RxBytes + items[j].TxBytes
		if bi != bj {
			return bi > bj
		}
		return items[i].Name < items[j].Name
	})

	if len(items) > limit {
		items = items[:limit]
	}

	var shownConns int64
	var shownBytes uint64
	for _, it := range items {
		shownConns += it.ActiveConns
		shownBytes += it.RxBytes + it.TxBytes
	}

	for i := range items {
		rate := items[i].RxMbps + items[i].TxMbps
		var share float64
		switch {
		case totalRate > 0.05:
			share = (rate / totalRate) * 100.0
		case shownBytes > 0:
			share = (float64(items[i].RxBytes+items[i].TxBytes) / float64(shownBytes)) * 100.0
		case shownConns > 0:
			share = (float64(items[i].ActiveConns) / float64(shownConns)) * 100.0
		}
		items[i].Share = math.Round(share*10) / 10
	}
	return items
}
