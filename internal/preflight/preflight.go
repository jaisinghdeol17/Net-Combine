package preflight

import (
	"context"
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

// CalibrateAdapterSpeed performs a fast (~1.6s) dual-stream download burst bound to a single
// physical adapter so even higher-RTT 5G links exit TCP slow-start and report true capacity (Mbps).
func CalibrateAdapterSpeed(ctx context.Context, info model.AdapterInfo) float64 {
	endpoints := []struct {
		url      string
		rangeHdr string
	}{
		{url: "https://speed.cloudflare.com/__down?bytes=8388608"},
		{url: "https://dl.google.com/go/go1.24.0.windows-amd64.zip", rangeHdr: "bytes=0-8388607"},
	}

	for _, ep := range endpoints {
		if mbps := measureDualStreamMbps(ctx, info, ep.url, ep.rangeHdr); mbps > 0 {
			return mbps
		}
	}
	return 0
}

func measureDualStreamMbps(ctx context.Context, info model.AdapterInfo, url, rangeHdr string) float64 {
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
		Timeout:   2800 * time.Millisecond,
	}

	const streams = 2
	start := time.Now()
	warmupAt := start.Add(350 * time.Millisecond)
	deadline := start.Add(1600 * time.Millisecond)

	var totalBytes atomic.Int64
	var steadyBytes atomic.Int64
	var okCount atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < streams; i++ {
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
				now := time.Now()
				if n > 0 {
					totalBytes.Add(int64(n))
					if now.After(warmupAt) {
						steadyBytes.Add(int64(n))
					}
				}
				if rerr != nil {
					break
				}
			}
		}()
	}
	wg.Wait()

	if okCount.Load() == 0 {
		return 0
	}
	if sb := steadyBytes.Load(); sb >= 128*1024 {
		steadySecs := time.Since(warmupAt).Seconds()
		if steadySecs > 1.25 {
			steadySecs = 1.25
		}
		if steadySecs >= 0.15 {
			return (float64(sb) * 8.0) / (steadySecs * 1_000_000.0)
		}
	}
	tb := totalBytes.Load()
	elapsed := time.Since(start)
	if tb < 64*1024 || elapsed < 50*time.Millisecond {
		return 0
	}
	return (float64(tb) * 8.0) / (elapsed.Seconds() * 1_000_000.0)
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
