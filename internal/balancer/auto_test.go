package balancer

import (
	"testing"
	"time"

	"netcombine/internal/model"
)

// newCalibratedAuto mirrors the live setup: Ethernet 184, Wi-Fi 113 and an iPhone link at 58 Mbps.
func newCalibratedAuto() *Balancer {
	b := New(model.ModeAuto)
	b.SyncAdapters(sampleUniqueGatewayAdapters())
	b.SetHealth(10, true, 14, "")
	b.SetHealth(20, true, 47, "")
	b.SetHealth(30, true, 56, "")
	b.SetMeasuredSpeed(10, 184)
	b.SetMeasuredSpeed(20, 113)
	b.SetMeasuredSpeed(30, 58)
	return b
}

func burst(b *Balancer, n int) map[uint32]int {
	picked := map[uint32]int{}
	var res []uint32
	for i := 0; i < n; i++ {
		c, r := b.SelectForDial()
		picked[c[0].IfIndex]++
		res = append(res, r)
	}
	for _, r := range res {
		b.RecordConnStart(r)
		b.ReleaseDial(r)
	}
	return picked
}

// A speed test opening a handful of connections at once must use every link, weighted by speed.
func TestAutoBurstUsesEveryLinkWeightedBySpeed(t *testing.T) {
	for _, n := range []int{3, 6, 8, 16} {
		got := burst(newCalibratedAuto(), n)
		if got[10] == 0 || got[20] == 0 || got[30] == 0 {
			t.Fatalf("burst of %d left a link unused: %v", n, got)
		}
		if got[10] < got[20] || got[20] < got[30] {
			t.Fatalf("burst of %d should favour faster links: %v", n, got)
		}
	}
	got := burst(newCalibratedAuto(), 16)
	if got[30] < 3 {
		t.Fatalf("slowest link should still get a fair share of 16 connections, got %v", got)
	}
}

// Under steady load, new connections go to the link with the most spare capacity, and a link
// that just had a failed dial keeps getting connections.
func TestAutoSendsNewConnectionsToSpareCapacity(t *testing.T) {
	for _, phoneFailed := range []bool{false, true} {
		b := newCalibratedAuto()
		for i := 0; i < 5; i++ {
			b.RecordConnStart(10)
		}
		for i := 0; i < 7; i++ {
			b.RecordConnStart(20)
		}
		b.RecordConnStart(30)
		// Ethernet and Wi-Fi run near capacity; the phone link has room to spare.
		b.RecordBytes(10, 20e6, 0)
		b.RecordBytes(20, 8e6, 0)
		b.RecordBytes(30, 2e6, 0)
		b.SampleRates(time.Second)
		if phoneFailed {
			b.RecordDialFailure(30, "i/o timeout")
		}
		got := map[uint32]int{}
		for i := 0; i < 12; i++ {
			c, r := b.SelectForDial()
			got[c[0].IfIndex]++
			b.RecordConnStart(c[0].IfIndex)
			b.ReleaseDial(r)
		}
		if got[30] < 3 {
			t.Fatalf("phoneFailed=%v: link with spare capacity got only %d of 12 new connections: %v", phoneFailed, got[30], got)
		}
		if got[10] == 0 || got[20] == 0 {
			t.Fatalf("phoneFailed=%v: every link should keep getting new connections: %v", phoneFailed, got)
		}
	}
}

// A link that got no new connection for a few seconds is served next, whatever its speed.
func TestAutoServesNeglectedLinkFirst(t *testing.T) {
	b := newCalibratedAuto()
	for i := 0; i < 4; i++ {
		b.RecordConnStart(10)
		b.RecordConnStart(20)
	}
	b.mu.Lock()
	b.adapters[30].recentFlows = 0
	b.mu.Unlock()
	c, r := b.SelectForDial()
	b.ReleaseDial(r)
	if c[0].IfIndex != 30 {
		t.Fatalf("neglected link should be served first, got %d", c[0].IfIndex)
	}
}
