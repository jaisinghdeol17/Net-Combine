# Architecture

NetCombine is a single Rust executable with no helper processes or services. This document explains
how traffic flows through it and where each part lives in the code.

## Traffic flow

```
 Apps (browser, Steam, …)
          │  normal Windows sockets
          ▼
 Windows TCP/IP ── routes 0.0.0.0/1 + 128.0.0.0/1 ──► NetCombine virtual adapter (Wintun)
                                                              │ raw IP packets
                                                              ▼
                                         TCP/IP endpoints (inside NetCombine.exe)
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
   up whenever combining starts, and by the uninstaller. IPv6 traffic is captured the same way, and
   those connections are refused immediately so apps fall back to IPv4.
2. **Terminate.** Packets read from Wintun are sorted by connection. Every TCP connection gets its
   own small TCP endpoint and task, so all processor cores are used. UDP flows are passed on as they
   are.
3. **Balance.** For every new flow the balancer returns an ordered list of candidate links. It
   dials the destination on the first one, falling back to the next (up to three) if that dial
   fails. The outbound socket is pinned to the chosen physical adapter.
4. **Relay.** The connection's task moves data in both directions and counts bytes per adapter and
   per app with lock-free counters.

## Load balancing (`rust/src/balancer.rs`)

- **Auto**: a link that has not been handed a new flow for a few seconds is served first, so every
  enabled link keeps carrying traffic. Otherwise each new flow goes to the link with the best
  spare-capacity score: the square root of its estimated capacity (calibrated speed, peak and live
  throughput), lowered by how busy it is right now and by latency, divided by the flows it was
  handed in the last few seconds (a decaying count, so idle keep-alive sockets don't count as
  load). A failed dial lowers a link's score to 60% for 5 s, but only if another link then reaches
  the same server; if none does, the server is the problem.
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

## DNS (`rust/src/relay/dns.rs`, `rust/src/dnscache.rs`)

Queries to any resolver are answered from a local TTL-respecting cache when possible. Otherwise
the query is sent to Cloudflare and Google over several links at once and the first answer wins.

## Packet engine details (`rust/src/relay`)

- Each TCP connection has its own [smoltcp](https://github.com/smoltcp-rs/smoltcp) endpoint facing
  Windows with 256 KB of buffer per direction. The real link's own socket does the long-distance
  buffering, so Windows' TCP tuning applies to it.
- Data moves straight between the endpoint's buffer and the socket, without extra copies.
- Windows is only told "connected" once a real link is.
- `relay_speed` measures this whole path with an in-memory virtual adapter.

## Self-repair and Windows' order (`rust/src/engine.rs`)

- If the virtual adapter stops working or its routes disappear, it is started again within about a
  second. After 3 repairs in 2 minutes NetCombine stops, so normal internet comes back.
- While not combining, NetCombine makes sure Windows prefers a wired link that has internet over
  other links by lowering its interface metric. Windows keeps that setting.

## User interface (`rust/src/ui`)

- Laid out with [egui](https://github.com/emilk/egui) and drawn by the processor (`paint.rs`). The
  window is a few flat shapes and text, and a graphics card would add about 150 MB of driver memory.
- Only the part that changed is drawn again, and nothing is drawn while the window is hidden.
- `NETCOMBINE_PREVIEW=<dir> cargo test --lib ui::preview::preview -- --ignored` draws every page to
  PNG with sample data.

## Privileges and installation

- `NetCombine.exe` and the installer embed a `requireAdministrator` manifest, so Windows shows the
  UAC prompt at launch. Creating adapters and routes requires administrator rights.
- The installer (`rust/setup`) carries a gzipped copy of `NetCombine.exe`, installs it to
  `C:\Program Files\NetCombine`, creates shortcuts and registers an Apps & Features entry whose
  uninstaller is the same executable.
- Settings: `%LOCALAPPDATA%\NetCombine\config.json`. Log: `%LOCALAPPDATA%\NetCombine\netcombine.log`.
