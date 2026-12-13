package preflight

import (
	"context"
	"math"
	"os"
	"testing"
	"time"

	"netcombine/internal/netwin"
)

// ramp builds 100 ms samples for a link whose per-second rate (Mbps) follows rates,
// with the first byte arriving at firstByte.
func ramp(firstByte time.Duration, rates []float64) []rateSample {
	var out []rateSample
	var bytes float64
	at := time.Duration(0)
	out = append(out, rateSample{at: 0, bytes: 0})
	for at < firstByte {
		at += 100 * time.Millisecond
		out = append(out, rateSample{at: at, bytes: 0})
	}
	for _, r := range rates {
		for k := 0; k < 10; k++ {
			at += 100 * time.Millisecond
			bytes += r * 1e6 / 8 / 10
			out = append(out, rateSample{at: at, bytes: int64(bytes)})
		}
	}
	return out
}

func TestBestWindowSkipsSlowStart(t *testing.T) {
	// The iPhone link seen on 2026-12-13: slow first second, then near full speed.
	s := ramp(400*time.Millisecond, []float64{10, 60, 90})
	got := bestWindowMbps(s, 400*time.Millisecond, time.Second)
	if math.Abs(got-90) > 1 {
		t.Fatalf("best window = %.1f Mbps, want ~90", got)
	}
	// The old whole-burst average would have reported far less.
	avg := float64(s[len(s)-1].bytes) * 8 / 1e6 / s[len(s)-1].at.Seconds()
	if avg > 60 {
		t.Fatalf("test setup: average %.1f should be well under the peak", avg)
	}
}

func TestBestWindowNeedsFullWindow(t *testing.T) {
	s := ramp(200*time.Millisecond, []float64{50}) // only 1 s of data after the first byte
	if got := bestWindowMbps(s, 200*time.Millisecond, 2*time.Second); got != 0 {
		t.Fatalf("got %.1f, want 0 when no full window was observed", got)
	}
	if got := bestWindowMbps(s, 0, time.Second); got != 0 {
		t.Fatalf("got %.1f, want 0 when no byte ever arrived", got)
	}
}

func TestBestWindowIgnoresTinyTransfers(t *testing.T) {
	s := ramp(100*time.Millisecond, []float64{0.1, 0.1}) // 25 KB in total
	if got := bestWindowMbps(s, 100*time.Millisecond, time.Second); got != 0 {
		t.Fatalf("got %.3f, want 0 for under 64 KB", got)
	}
}

// TestLiveCalibration measures every connected adapter for real. It downloads up to ~36 MB
// per adapter, so it only runs when NETCOMBINE_LIVE=1.
func TestLiveCalibration(t *testing.T) {
	if os.Getenv("NETCOMBINE_LIVE") != "1" {
		t.Skip("set NETCOMBINE_LIVE=1 to measure the real adapters")
	}
	list, err := netwin.ListPhysicalAdapters()
	if err != nil {
		t.Fatal(err)
	}
	var up []string
	ctx, cancel := context.WithTimeout(context.Background(), CalibrationBudget)
	defer cancel()
	for _, a := range list {
		if a.Up && a.Gateway != "" && a.IPv4 != "" {
			up = append(up, a.Name)
		}
	}
	res := CalibrateAll(ctx, list)
	for _, a := range list {
		if mbps, ok := res[a.IfIndex]; ok {
			t.Logf("%-12s %7.1f Mbps", a.Name, mbps)
		}
	}
	if len(res) == 0 && len(up) > 0 {
		t.Fatalf("no adapter calibrated (up: %v)", up)
	}
}
