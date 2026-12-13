# Architecture

NetCombine is a single Go executable with no helper processes or services. This document explains
how traffic flows through it and where each part lives in the code.

## Traffic flow

```
 Apps (browser, Steam, …)
          │  normal Windows sockets
          ▼
 Windows TCP/IP ── routes 0.0.0.0/1 + 128.0.0.0/1 ──► NetCombine virtual adapter (Wintun)
                                                              │ raw IP packets
                                                              ▼
                                         gVisor TCP/IP stack (inside NetCombine.exe)
                                                              │ one accepted flow per connection
                                                              ▼
                                        Load balancer picks a link (Auto / Equal)
                                     ┌────────────────┼────────────────┐
                                     ▼                ▼                ▼
                                 Ethernet           Wi-Fi         Phone tether
                               (socket bound to that adapter with IP_UNICAST_IF)
                                     │                │                │
                                     └────────── the internet ─────────┘
```

1. **Capture.** On start, NetCombine brings up its Wintun adapter (one fixed GUID, reused between
   sessions) and adds two `/1` routes. Being more specific than `0.0.0.0/0`, they win over every
   adapter's default route without deleting it, so stopping or crashing leaves the original
   routing intact once the routes are removed. Leftover routes from an earlier session are cleaned
   up whenever combining starts, and by the uninstaller. IPv6 `/1` routes are also captured, and those connections are refused
   immediately so apps fall back to IPv4.
2. **Terminate.** Packets read from Wintun in batches are injected into a gVisor network stack.
   A TCP forwarder accepts each new connection, and a UDP forwarder accepts each new flow.
3. **Balance.** For every new flow the balancer returns an ordered list of candidate links. It
   dials the destination on the first one, falling back to the next (up to three) if that dial
   fails. The outbound socket is pinned to the chosen physical adapter.
4. **Relay.** Two goroutines copy data in each direction using pooled 128 KB buffers and
   lock-free atomic byte counters (per adapter and per app).

## Load balancing (`internal/balancer`)

- **Auto**: a link that has not been handed a new flow for a few seconds is served first, so every
  enabled link keeps carrying traffic. Otherwise each new flow goes to the link with the best
  spare-capacity score: the square root of its estimated capacity (calibrated speed, peak and live
  throughput), lowered by how busy it is right now and by latency, divided by the flows it was
  handed in the last few seconds (a decaying count, so idle keep-alive sockets don't count as
  load). A failed dial lowers a link's score to 60% for 5 s.
- **Capacity probing**: in Auto mode, a link running at 85% or more of its estimate has the
  estimate raised by 10% per sample (up to its reported link speed), so it is offered more flows.
  If it can't deliver, its live rate stays below the new estimate and the estimate decays.
- **Calibration**: when combining starts in Auto mode, each link downloads over 3 parallel
  streams for about 3 s, and the best 1-second window after the first byte is its speed. A link
  that gives no reading is measured again after 20 s, up to 3 attempts.
- **Keeping links**: slow or flaky links are never dropped for being slow. Dial timeouts, refused
  and reset connections only apply the short penalty above. A link leaves rotation only when a
  dial error shows its address or interface is gone (then Windows adapters are re-scanned, and
  flows close only if the adapter really went down or changed address), or when 3 consecutive
  probes (every 4 s) fail while it carries no traffic. It rejoins on its first successful probe.
- **Equal**: each new flow goes to the healthy link with the fewest active flows, with ties broken
  round-robin.
- Switching an adapter off in the UI closes its flows immediately (instant cutover).

## DNS (`internal/engine`, `internal/dnscache`)

Queries to any resolver are answered from a local TTL-respecting cache when possible. Otherwise
the query is sent to Cloudflare and Google over several links at once and the first answer wins.

## Packet engine details (`internal/engine`)

- Wintun ring reads and writes are batched, and packets are copied once into gVisor buffers.
- gVisor TCP is tuned for throughput: SACK, RACK loss detection, CUBIC, `TCP_NODELAY`, receive
  buffer auto-tuning up to 32 MB.
- TIME_WAIT is disabled on the internal stack. gVisor only lets a new SYN reuse a TIME_WAIT tuple
  when a listening socket exists, and NetCombine accepts through a forwarder, so the default 60 s
  TIME_WAIT made reconnects from reused Windows ports hang. The link to Windows is in-memory, so
  TIME_WAIT's protection against delayed duplicate packets isn't needed.
- `BenchmarkTCPDownload` and `BenchmarkTCPConnect` drive real TCP through this whole path with an
  in-memory TUN device; `TestReconnectSameSourcePort` guards the TIME_WAIT fix.

## User interface (`internal/ui`)

- Rendered on the GPU (Direct3D) with [Gio](https://gioui.org/), with a native dark title bar.
- Frames are only requested while something animates; the engine status is polled twice a second
  and redraws stop entirely while the window is hidden in the tray.
- `go test -tags uipreview -run TestRenderPreviews ./internal/ui -args -out=<dir>` renders the
  real layouts to PNG with sample data (used for the README screenshots).

## Privileges and installation

- `NetCombine.exe` and the installer embed a `requireAdministrator` manifest, so Windows shows the
  UAC prompt at launch. Creating adapters and routes requires administrator rights.
- The installer (`cmd/installer`) carries a gzipped copy of `NetCombine.exe`, installs it to
  `C:\Program Files\NetCombine`, creates shortcuts and registers an Apps & Features entry whose
  uninstaller is the same executable.
- Settings: `%LOCALAPPDATA%\NetCombine\config.json`. Log: `%LOCALAPPDATA%\NetCombine\netcombine.log`.
