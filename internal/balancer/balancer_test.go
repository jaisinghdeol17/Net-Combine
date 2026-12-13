package balancer

import (
	"testing"
	"time"

	"netcombine/internal/model"
)

func sampleAdapters() []model.AdapterInfo {
	return []model.AdapterInfo{
		{IfIndex: 10, Name: "Ethernet", Kind: model.KindEthernet, IPv4: "192.168.1.50", Gateway: "192.168.1.1", LinkMbps: 1000, Up: true},
		{IfIndex: 20, Name: "Wi-Fi", Kind: model.KindWiFi, IPv4: "192.168.1.51", Gateway: "192.168.1.1", LinkMbps: 200, Up: true},
		{IfIndex: 30, Name: "USB Hotspot", Kind: model.KindCellular, IPv4: "192.168.43.10", Gateway: "192.168.43.1", LinkMbps: 100, Up: true},
	}
}

func sampleUniqueGatewayAdapters() []model.AdapterInfo {
	return []model.AdapterInfo{
		{IfIndex: 10, Name: "Ethernet", Kind: model.KindEthernet, IPv4: "192.168.1.50", Gateway: "192.168.1.1", LinkMbps: 1000, Up: true},
		{IfIndex: 20, Name: "Wi-Fi", Kind: model.KindWiFi, IPv4: "192.168.2.51", Gateway: "192.168.2.1", LinkMbps: 200, Up: true},
		{IfIndex: 30, Name: "USB Hotspot", Kind: model.KindCellular, IPv4: "192.168.43.10", Gateway: "192.168.43.1", LinkMbps: 100, Up: true},
	}
}

func TestEqualShareDistributionAcrossAllActiveAdapters(t *testing.T) {
	b := New(model.ModeEqual)
	b.SyncAdapters(sampleUniqueGatewayAdapters())
	b.SetHealth(10, true, 10, "")
	b.SetHealth(20, true, 15, "")
	b.SetHealth(30, true, 20, "")

	b.SetMeasuredSpeed(10, 300) // 300 Mbps
	b.SetMeasuredSpeed(20, 100) // 100 Mbps
	b.UpdateAdapterConfig(30, model.AdapterConfig{Enabled: false})

	counts := map[uint32]int{}
	for i := 0; i < 100; i++ {
		cands := b.SelectCandidates()
		if len(cands) != 2 {
			t.Fatalf("expected 2 eligible candidates, got %d", len(cands))
		}
		counts[cands[0].IfIndex]++
	}

	if counts[10] != 50 || counts[20] != 50 {
		t.Fatalf("expected exact 50/50 equal share across adapters 10 & 20, got %v", counts)
	}
	if counts[30] != 0 {
		t.Fatalf("disabled adapter 30 should never be picked, got %d", counts[30])
	}
}

func TestAllEnabledAdaptersStayActiveEvenOnSameGateway(t *testing.T) {
	b := New(model.ModeAuto)
	// Ethernet (10) and Wi-Fi (20) both on 192.168.1.1, plus USB (30) on 192.168.43.1
	b.SyncAdapters(sampleAdapters())
	b.SetHealth(10, true, 5, "")
	b.SetHealth(20, true, 12, "")
	b.SetHealth(30, true, 25, "")

	counts := map[uint32]int{}
	for i := 0; i < 60; i++ {
		cands := b.SelectCandidates()
		if len(cands) != 3 {
			t.Fatalf("expected all 3 adapters active, got %d", len(cands))
		}
		b.RecordConnStart(cands[0].IfIndex)
		counts[cands[0].IfIndex]++
	}

	if counts[10] == 0 || counts[20] == 0 || counts[30] == 0 {
		t.Fatalf("expected all 3 enabled adapters (including Wi-Fi 20) to receive flows, got %v", counts)
	}
}

func TestZeroStarvationUnderConcurrentSpeedtestStreams(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleAdapters())
	b.SetHealth(10, true, 14, "")
	b.SetHealth(20, true, 20, "")
	b.SetHealth(30, true, 60, "")
	b.SetMeasuredSpeed(10, 520) // Fast Ethernet
	b.SetMeasuredSpeed(20, 150) // Wi-Fi
	b.SetMeasuredSpeed(30, 50)  // 4G/5G USB

	// Simulate 8 concurrent Speedtest streams opening before any close
	picked := map[uint32]int{}
	for i := 0; i < 8; i++ {
		cands := b.SelectCandidates()
		chosen := cands[0].IfIndex
		b.RecordConnStart(chosen)
		picked[chosen]++
	}

	if picked[10] == 0 || picked[20] == 0 || picked[30] == 0 {
		t.Fatalf("expected all 3 adapters to receive at least 1 active stream out of 8, got %v", picked)
	}
}

func TestFirstThreeFlowsAlwaysUseAllThreeAdapters(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleAdapters())
	b.SetHealth(10, true, 14, "")
	b.SetHealth(20, true, 20, "")
	b.SetHealth(30, true, 60, "")
	b.SetMeasuredSpeed(10, 600)
	b.SetMeasuredSpeed(20, 150)
	b.SetMeasuredSpeed(30, 20)

	seen := map[uint32]bool{}
	for i := 0; i < 3; i++ {
		cands := b.SelectCandidates()
		chosen := cands[0].IfIndex
		b.RecordConnStart(chosen)
		seen[chosen] = true
	}
	if len(seen) != 3 {
		t.Fatalf("expected first 3 flows to use all 3 adapters simultaneously, got %v", seen)
	}
}

func TestSimultaneousDialReservationsUseAllThreeBeforeAnyHandshakeCompletes(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleAdapters())
	b.SetHealth(10, true, 14, "")
	b.SetHealth(20, true, 20, "")
	b.SetHealth(30, true, 60, "")
	b.SetMeasuredSpeed(10, 600)
	b.SetMeasuredSpeed(20, 150)
	b.SetMeasuredSpeed(30, 20)

	// Simulate 3 simultaneous TCP SYNs arriving before RecordConnStart is called on any of them
	seen := map[uint32]bool{}
	var releases []uint32
	for i := 0; i < 3; i++ {
		cands, res := b.SelectForDial()
		seen[cands[0].IfIndex] = true
		releases = append(releases, res)
	}
	for _, r := range releases {
		b.ReleaseDial(r)
	}
	if len(seen) != 3 {
		t.Fatalf("expected simultaneous SYNs to spread across all 3 adapters before handshake completes, got %v", seen)
	}
}

func TestAutoFailoverWhenAdapterFails(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleUniqueGatewayAdapters()[:2])
	b.SetHealth(10, true, 10, "")
	b.SetHealth(20, true, 15, "")
	b.SetMeasuredSpeed(10, 500)
	b.SetMeasuredSpeed(20, 100)

	// Mark adapter 10 unhealthy (requires probeFailsBeforePause consecutive failures)
	for i := 0; i < probeFailsBeforePause; i++ {
		b.SetHealth(10, false, -1, "timeout")
	}

	cands := b.SelectCandidates()
	if len(cands) != 1 || cands[0].IfIndex != 20 {
		t.Fatalf("expected automatic failover to adapter 20, got %+v", cands)
	}

	// Restore adapter 10 -> immediately eligible again
	b.SetHealth(10, true, 12, "")
	cands = b.SelectCandidates()
	if len(cands) != 2 {
		t.Fatalf("expected both adapters eligible after recovery, got %d", len(cands))
	}
}

func TestSingleProbeFailureDoesNotDropHealthyAdapter(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleAdapters()[:1])
	b.SetHealth(10, true, 10, "")

	b.SetHealth(10, false, -1, "transient timeout")
	if cands := b.SelectCandidates(); len(cands) != 1 {
		t.Fatalf("expected adapter 10 to remain healthy after 1 transient timeout")
	}
	b.RecordBytes(10, 500_000, 0)
	b.SampleRates(1 * time.Second)
	b.SetHealth(10, false, -1, "bufferbloat timeout")
	adapters, _, _, _, _, _, _ := b.Snapshot()
	if !adapters[0].Healthy {
		t.Fatalf("expected adapter with active traffic to stay healthy")
	}
}

func TestRateSamplingAndSnapshot(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleUniqueGatewayAdapters()[:2])
	b.SetHealth(10, true, 15, "")
	b.SetHealth(20, true, 45, "")

	b.RecordConnStart(10)
	b.RecordBytes(10, 1_250_000, 250_000)
	b.SampleRates(1 * time.Second)

	adapters, rxMbps, txMbps, rxBytes, txBytes, activeConns, activeCount := b.Snapshot()
	if len(adapters) != 2 || activeCount != 2 {
		t.Fatalf("unexpected adapter counts: len=%d active=%d", len(adapters), activeCount)
	}
	if activeConns != 1 || rxBytes != 1_250_000 || txBytes != 250_000 {
		t.Fatalf("unexpected totals: conns=%d rx=%d tx=%d", activeConns, rxBytes, txBytes)
	}
	if rxMbps <= 0 || txMbps <= 0 || adapters[0].EstimatedMbps <= 0 {
		t.Fatalf("expected positive sampled/estimated Mbps, got rx=%.2f tx=%.2f est=%.2f", rxMbps, txMbps, adapters[0].EstimatedMbps)
	}

	b.RecordConnEnd(10)
	_, _, _, _, _, activeConnsAfter, _ := b.Snapshot()
	if activeConnsAfter != 0 {
		t.Fatalf("expected 0 active conns after end, got %d", activeConnsAfter)
	}
}

func TestTwelveConcurrentStreamsCombineAllThreeEqually(t *testing.T) {
	b := New(model.ModeEqual)
	b.SyncAdapters(sampleAdapters())
	b.SetHealth(10, true, 16, "")
	b.SetHealth(20, true, 16, "")
	b.SetHealth(30, true, 84, "")
	b.SetMeasuredSpeed(10, 295) // Ethernet
	b.SetMeasuredSpeed(20, 105) // Wi-Fi
	b.SetMeasuredSpeed(30, 87)  // Jio 5G

	picked := map[uint32]int{}
	for i := 0; i < 12; i++ {
		cands, res := b.SelectForDial()
		chosen := cands[0].IfIndex
		b.RecordConnStart(chosen)
		b.ReleaseDial(res)
		picked[chosen]++
	}

	if picked[10] != 4 || picked[20] != 4 || picked[30] != 4 {
		t.Fatalf("expected equal 4/4/4 split across all 3 adapters, got %v", picked)
	}
	adapters, _, _, _, _, _, _ := b.Snapshot()
	for _, ad := range adapters {
		if ad.EffectiveShare < 33.0 || ad.EffectiveShare > 33.5 {
			t.Fatalf("expected ~33.3%% equal share for %s, got %.1f%%", ad.Info.Name, ad.EffectiveShare)
		}
	}
}

func TestIdleKeepAliveSocketsDoNotPreventThreeAdapterSpread(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleAdapters())
	b.SetHealth(10, true, 16, "")
	b.SetHealth(20, true, 16, "")
	b.SetHealth(30, true, 60, "")
	b.SetMeasuredSpeed(10, 300)
	b.SetMeasuredSpeed(20, 100)
	b.SetMeasuredSpeed(30, 50)

	// Simulate stale idle background keep-alive sockets on all 3 adapters (older than 3s, zero active traffic).
	stale := time.Now().Add(-10 * time.Second)
	b.RecordConnStart(10)
	b.RecordConnStart(20)
	b.RecordConnStart(30)
	b.mu.Lock()
	for _, ta := range b.adapters {
		ta.lastFlowStart = stale
		ta.recentAt = stale
		ta.activeTraffic = false
	}
	b.mu.Unlock()

	seen := map[uint32]bool{}
	var releases []uint32
	for i := 0; i < 3; i++ {
		cands, res := b.SelectForDial()
		seen[cands[0].IfIndex] = true
		releases = append(releases, res)
	}
	for _, r := range releases {
		b.ReleaseDial(r)
	}
	if len(seen) != 3 {
		t.Fatalf("expected next 3 flows to hit all 3 adapters despite idle keep-alive sockets, got %v", seen)
	}
}

func TestIPChangeAndHardDialFailureRecovery(t *testing.T) {
	b := New(model.ModeAuto)
	list := sampleAdapters()
	if dropped := b.SyncAdapters(list); len(dropped) != 0 {
		t.Fatalf("expected no initial drops, got %v", dropped)
	}
	b.SetHealth(10, true, 15, "")
	b.SetHealth(20, true, 15, "")
	b.SetHealth(30, true, 40, "")

	// Hard bind error on Wi-Fi (20) should mark it down immediately and request refresh.
	if !b.RecordDialFailure(20, "dial tcp4 192.168.1.51:0->1.1.1.1:443: bind: The requested address is not valid in its context.") {
		t.Fatalf("expected hard bind failure to trigger immediate refresh")
	}
	cands := b.SelectCandidates()
	for _, c := range cands {
		if c.IfIndex == 20 {
			t.Fatalf("expected failed adapter 20 to be excluded from healthy candidates")
		}
	}

	// Recover via IP change on adapter 20 -> SyncAdapters returns 20 so stale flows close cleanly.
	list[1].IPv4 = "192.168.1.99"
	dropped := b.SyncAdapters(list)
	if len(dropped) != 1 || dropped[0] != 20 {
		t.Fatalf("expected IP-changed adapter 20 in dropped slice, got %v", dropped)
	}
	b.SetHealth(20, true, 14, "")
	if got := len(b.SelectCandidates()); got != 3 {
		t.Fatalf("expected all 3 adapters healthy after recovery, got %d", got)
	}
}

func TestAutoModeCapacityWeightsAndLiveModeSwitch(t *testing.T) {
	b := New(model.ModeEqual)
	b.SyncAdapters(sampleUniqueGatewayAdapters())
	b.SetHealth(10, true, 12, "")
	b.SetHealth(20, true, 15, "")
	b.SetHealth(30, true, 40, "")
	b.SetMeasuredSpeed(10, 300)
	b.SetMeasuredSpeed(20, 100)
	b.SetMeasuredSpeed(30, 50)

	// Equal mode gives ~33.3% each
	adsEqual, _, _, _, _, _, _ := b.Snapshot()
	if adsEqual[0].EffectiveShare < 33.0 || adsEqual[0].EffectiveShare > 33.5 {
		t.Fatalf("expected equal share ~33.3%%, got %.1f%%", adsEqual[0].EffectiveShare)
	}

	// Switching to Auto mode immediately weights faster adapter 10 higher
	b.SetMode(model.ModeAuto)
	if b.Mode() != model.ModeAuto {
		t.Fatalf("expected ModeAuto after SetMode")
	}
	adsAuto, _, _, _, _, _, _ := b.Snapshot()
	if adsAuto[0].EffectiveShare <= adsAuto[1].EffectiveShare {
		t.Fatalf("expected faster adapter 10 > adapter 20 in Auto mode, got %.1f%% vs %.1f%%", adsAuto[0].EffectiveShare, adsAuto[1].EffectiveShare)
	}
}
