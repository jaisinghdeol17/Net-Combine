package balancer

import (
	"testing"
	"time"

	"netcombine/internal/model"
)

func isCandidate(b *Balancer, idx uint32) bool {
	for _, c := range b.SelectCandidates() {
		if c.IfIndex == idx {
			return true
		}
	}
	return false
}

// A slow or flaky phone link must stay in rotation however many dials time out.
func TestDialTimeoutsNeverDropSlowLink(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleUniqueGatewayAdapters())
	for _, idx := range []uint32{10, 20, 30} {
		b.SetHealth(idx, true, 20, "")
	}
	for i := 0; i < 10; i++ {
		if b.RecordDialFailure(30, "dial tcp4 172.20.10.3:0->103.30.235.171:443: i/o timeout") {
			t.Fatalf("timeout #%d asked for an adapter refresh", i+1)
		}
	}
	if !isCandidate(b, 30) {
		t.Fatalf("slow link was dropped after dial timeouts")
	}
	// The same goes for a transient "unreachable host" (seen when two routers share a subnet).
	b.RecordDialFailure(20, "connectex: A socket operation was attempted to an unreachable host.")
	if !isCandidate(b, 20) {
		t.Fatalf("link was dropped after a transient unreachable-host error")
	}
}

func TestLostAddressStillMarksLinkDown(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleUniqueGatewayAdapters())
	for _, idx := range []uint32{10, 20, 30} {
		b.SetHealth(idx, true, 20, "")
	}
	if !b.RecordDialFailure(30, "bind: The requested address is not valid in its context.") {
		t.Fatalf("lost address should ask for an adapter refresh")
	}
	if isCandidate(b, 30) {
		t.Fatalf("link whose address is gone should leave rotation")
	}
}

func TestDeadLinkPausesAfterThreeProbesAndReturns(t *testing.T) {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleUniqueGatewayAdapters())
	for _, idx := range []uint32{10, 20, 30} {
		b.SetHealth(idx, true, 20, "")
	}
	for i := 1; i < probeFailsBeforePause; i++ {
		b.SetHealth(30, false, -1, "No internet reachability")
		if !isCandidate(b, 30) {
			t.Fatalf("link paused after only %d failed probe(s)", i)
		}
	}
	b.SetHealth(30, false, -1, "No internet reachability")
	if isCandidate(b, 30) {
		t.Fatalf("link with no internet for %d probes should pause", probeFailsBeforePause)
	}
	b.SetHealth(30, true, 300, "")
	if !isCandidate(b, 30) {
		t.Fatalf("link should rejoin on its first successful probe")
	}
}

// A link that keeps running at its estimated speed gets its estimate raised so Auto hands it
// more connections, but the estimate stays bounded near what it really carries.
func TestSaturatedLinkIsAskedForMore(t *testing.T) {
	b := New(model.ModeAuto)
	list := sampleUniqueGatewayAdapters()
	list[2].LinkMbps = 0 // no reported link speed to cap the estimate
	b.SyncAdapters(list)
	for _, idx := range []uint32{10, 20, 30} {
		b.SetHealth(idx, true, 20, "")
	}
	b.SetMeasuredSpeed(30, 20) // calibrated low during a bad moment
	b.RecordConnStart(30)

	// The link actually carries 40 Mbps steadily for 10 s.
	for i := 0; i < 20; i++ {
		b.RecordBytes(30, 40e6/8/2, 0)
		b.SampleRates(500 * time.Millisecond)
	}
	b.mu.RLock()
	est := b.estimatedCapacityMbps(b.adapters[30])
	b.mu.RUnlock()
	if est < 44 {
		t.Fatalf("estimate %.1f Mbps should have grown past the 40 Mbps the link carries", est)
	}
	// Growth stops once live traffic falls under saturationRatio of the estimate, so the
	// overshoot is bounded by capacityProbeStep/saturationRatio (~1.29x).
	if est > 40*capacityProbeStep/saturationRatio+0.5 {
		t.Fatalf("estimate %.1f Mbps grew too far above the 40 Mbps the link carries", est)
	}
}
