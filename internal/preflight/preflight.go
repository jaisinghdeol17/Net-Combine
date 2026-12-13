package preflight

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"netcombine/internal/model"
	"netcombine/internal/netwin"
)

// VerifyAdapter tests live internet reachability and measures RTT concurrently over a physical adapter.
func VerifyAdapter(ctx context.Context, info model.AdapterInfo) (bool, int64, string) {
	if !info.Up || info.Gateway == "" || info.IPv4 == "" {
		return false, -1, "Adapter disconnected"
	}

	targets := []string{"1.1.1.1:443", "8.8.8.8:443", "9.9.9.9:443"}
	dialer := netwin.DialerForAdapter(info, 1800*time.Millisecond)

	var mu sync.Mutex
	bestMs := int64(-1)
	var wg sync.WaitGroup

	for _, target := range targets {
		wg.Add(1)
		go func(t string) {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
			start := time.Now()
			conn, err := dialer.DialContext(pCtx, "tcp4", t)
			cancel()
			if err == nil {
				rtt := time.Since(start).Milliseconds()
				_ = conn.Close()
				mu.Lock()
				if bestMs < 0 || rtt < bestMs {
					bestMs = rtt
				}
				mu.Unlock()
			}
		}(target)
	}
	wg.Wait()

	if bestMs >= 0 {
		return true, bestMs, ""
	}
	return false, -1, "No internet reachability"
}

// Calibration shape. Mobile links (phone tethering, hotspots) have long round trips and
// ramp up slowly: a USB-tethered iPhone measured 3.6-26 Mbps in the old 1.6 s two-stream
// burst yet sustained 74-96 Mbps a few seconds later, so Auto mode starved it. Three streams
// over ~3 s, scored by the best one-second stretch, report what the link can really carry.
// Each stream stops at calibrationStreamBytes, capping data use at ~36 MB per link.
const (
	calibrationStreams     = 3
	calibrationStreamBytes = 12 * 1024 * 1024
	calibrationDuration    = 3200 * time.Millisecond
	calibrationSampleEvery = 100 * time.Millisecond
	calibrationWindow      = time.Second
	// CalibrationBudget is how long a caller should allow CalibrateAll to run.
	CalibrationBudget = 5 * time.Second
)

// CalibrateAdapterSpeed measures download capacity (Mbps) through a single physical adapter.
func CalibrateAdapterSpeed(ctx context.Context, info model.AdapterInfo) float64 {
	endpoints := []struct {
		url      string
		rangeHdr string
	}{
		{url: fmt.Sprintf("https://speed.cloudflare.com/__down?bytes=%d", calibrationStreamBytes)},
		{url: "https://dl.google.com/go/go1.24.0.windows-amd64.zip", rangeHdr: fmt.Sprintf("bytes=0-%d", calibrationStreamBytes-1)},
	}

	for _, ep := range endpoints {
		if mbps := measureStreamsMbps(ctx, info, ep.url, ep.rangeHdr); mbps > 0 {
			return mbps
		}
	}
	return 0
}

func measureStreamsMbps(ctx context.Context, info model.AdapterInfo, url, rangeHdr string) float64 {
	dialer := netwin.DialerForAdapter(info, 1800*time.Millisecond)
	tr := &http.Transport{
		DialContext:         dialer.DialContext,
		DisableKeepAlives:   true,
		DisableCompression:  true,
		TLSHandshakeTimeout: 1500 * time.Millisecond,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   calibrationDuration + time.Second,
	}

	start := time.Now()
	deadline := start.Add(calibrationDuration)

	var totalBytes atomic.Int64
	var firstByteNs atomic.Int64 // offset from start of the first received byte; 0 = none yet
	var okCount atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < calibrationStreams; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return
			}
			if rangeHdr != "" {
				req.Header.Set("Range", rangeHdr)
			}
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
				return
			}
			okCount.Add(1)

			buf := make([]byte, 64*1024)
			for time.Now().Before(deadline) {
				n, rerr := resp.Body.Read(buf)
				if n > 0 {
					firstByteNs.CompareAndSwap(0, int64(time.Since(start)))
					totalBytes.Add(int64(n))
				}
				if rerr != nil {
					break
				}
			}
		}()
	}

	// Record the running byte count every 100 ms so the ramp-up can be skipped afterwards.
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	var samples []rateSample
	tick := time.NewTicker(calibrationSampleEvery)
	defer tick.Stop()
sampling:
	for {
		select {
		case <-done:
			break sampling
		case now := <-tick.C:
			samples = append(samples, rateSample{at: now.Sub(start), bytes: totalBytes.Load()})
		}
	}
	samples = append(samples, rateSample{at: time.Since(start), bytes: totalBytes.Load()})

	if okCount.Load() == 0 {
		return 0
	}
	if mbps := bestWindowMbps(samples, time.Duration(firstByteNs.Load()), calibrationWindow); mbps > 0 {
		return mbps
	}
	// Too little data for a full window (very slow link): fall back to the overall average.
	tb := totalBytes.Load()
	elapsed := time.Since(start)
	if tb < 64*1024 || elapsed < 50*time.Millisecond {
		return 0
	}
	return (float64(tb) * 8.0) / (elapsed.Seconds() * 1_000_000.0)
}

// rateSample is the cumulative byte count observed at a time offset from the start.
type rateSample struct {
	at    time.Duration
	bytes int64
}

// bestWindowMbps returns the highest throughput over any window-long stretch that starts at
// or after firstByte, which skips connection setup and the start of TCP slow start. It
// returns 0 when no stretch of that length was observed or it carried under 64 KB.
func bestWindowMbps(samples []rateSample, firstByte, window time.Duration) float64 {
	if firstByte <= 0 {
		return 0
	}
	best := 0.0
	for i, s := range samples {
		if s.at < firstByte {
			continue
		}
		for j := i + 1; j < len(samples); j++ {
			span := samples[j].at - s.at
			if span < window {
				continue
			}
			got := samples[j].bytes - s.bytes
			if got >= 64*1024 {
				if mbps := float64(got) * 8.0 / (span.Seconds() * 1_000_000.0); mbps > best {
					best = mbps
				}
			}
			break
		}
	}
	return best
}

// CalibrateAll benchmarks real download throughput across all given adapters in parallel.
func CalibrateAll(ctx context.Context, adapters []model.AdapterInfo) map[uint32]float64 {
	out := make(map[uint32]float64, len(adapters))
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, a := range adapters {
		wg.Add(1)
		go func(info model.AdapterInfo) {
			defer wg.Done()
			mbps := CalibrateAdapterSpeed(ctx, info)
			if mbps > 0 {
				mu.Lock()
				out[info.IfIndex] = mbps
				mu.Unlock()
			}
		}(a)
	}
	wg.Wait()
	return out
}
