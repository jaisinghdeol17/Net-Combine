# Changelog

All notable changes to NetCombine are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [1.0.3] - 2026-12-22

### Changed
- **NetCombine is rewritten in Rust.** It looks and works the same and keeps your settings, with
  smaller downloads.
- The window uses far less memory and no longer needs the graphics card.
- Ethernet becomes Windows' first choice automatically. While NetCombine isn't combining, it checks
  the order Windows uses and corrects it if another link comes before a wired one that has internet.
  It needs administrator rights, and Windows remembers the change.
- A website that is down no longer counts against your links, only a link that fails where another
  one works.

### Fixed
- If the virtual adapter stops working while combining, NetCombine starts it again within about a
  second. If it keeps failing, NetCombine stops and normal internet comes back.
- A press on a button or switch is no longer lost if the mouse moves at the same moment.
- Slow replies are no longer cut off after 5 seconds.

## [1.0.2] - 2026-12-13

### Changed
- **Auto mode puts every link to work.** A link that hasn't had a new connection for a few
  seconds gets the next one, so a burst of connections (like a speed test) uses all links before
  doubling up. After that, new connections go to the link with the most spare capacity, and
  speed differences count less than before, so a phone hotspot gets its fair share next to a
  fast wired line.
- **Auto mode asks links for more.** A link running near its estimated speed has the estimate
  raised so it is offered more connections; if it can't deliver, the estimate settles back.
- **Slow and flaky links are no longer dropped.** Timeouts and failed connections only lower a
  link's priority for a few seconds, and its working connections keep running. A link is paused
  only when its address is gone or it has had no internet for about 12 seconds, and it rejoins
  as soon as it works again.
- The dashboard updates once a second, and speeds show as "8.4 Mbps" below 10 and whole numbers
  above, so the numbers no longer flicker.

### Fixed
- Link speed measurement is more accurate: it uses 3 parallel downloads and the best
  1-second window after the first byte, instead of an average dragged down by connection
  start-up. A link that gives no reading (common with phone hotspots) is measured again after
  20 seconds, up to 3 attempts, instead of keeping a low guess.

## [1.0.1] - 2026-12-12

### Added
- Automatic updates: every time NetCombine opens it checks GitHub for a newer release. A
  newer version is required: it is downloaded, checked against the SHA-256 GitHub publishes,
  installed, and NetCombine restarts on it. If GitHub can't be reached, NetCombine opens
  normally. Installed copies update through Setup (`--update`, keeps your shortcut
  choices); the portable build replaces itself.
- **Start with Windows** option in the tray menu. NetCombine starts in the tray when you sign
  in, with no UAC prompt (a Task Scheduler task with highest privileges). Uninstalling
  removes it.
- Version details (product name, version, publisher, copyright) on NetCombine.exe and
  Setup, shown in the file's Properties, and the version next to the name in the app.
- Crash details are saved to `%LOCALAPPDATA%\NetCombine\crash.log` for bug reports.

### Fixed
- Windows no longer names the network "NetCombine 2", "NetCombine 3"… each time you press GO.
  NetCombine reuses one network profile and removes the numbered duplicates.
- If NetCombine was closed abnormally while combining, its leftover routes are removed as
  soon as it opens again, so normal internet keeps working.

## [1.0.0] - 2026-12-12

First public release.

### Added
- Combine two or more internet connections (Ethernet, Wi-Fi, USB/phone tethering) through a
  Wintun virtual adapter and an in-process gVisor TCP/IP stack. No external VPN server.
- **Auto** balancing (weighted by measured link speed and latency) and **Equal** balancing.
- Pre-flight health checks, background link probing, and instant per-adapter on/off with
  connection cutover.
- Local TTL-aware DNS cache with upstream queries raced across all links (1.1.1.1 and 8.8.8.8).
- Live dashboard: per-adapter throughput, traffic share, flows, and top apps per link.
- System tray icon with open, start/stop and exit actions; single-instance window.
- Self-contained installer with Start menu and desktop shortcuts and an Apps & Features uninstaller.
  Setup installs the signed `wintun.dll` up front (checksum-verified) and checks that the PC is
  supported before installing, pointing users to the right download if not.
- Native **ARM64** build (`NetCombine-Setup-arm64.exe`, `NetCombine-arm64.exe`) with the official
  signed ARM64 Wintun driver library, for Windows on ARM PCs such as Snapdragon laptops.
- Headless mode (`-headless`) and CPU profiling (`-cpuprofile <file>`).
- Engine benchmarks that run the full packet path without administrator rights.

### Performance
- Built with profile-guided optimization (about 5% faster downloads through the engine in
  benchmarks) and `-trimpath`, targeting baseline x86-64 so it runs on every 64-bit Intel and AMD CPU.
- Measured about 3.9 Gbit/s through the engine on a Ryzen 7 (benchmark, loopback).

### Fixed (during pre-release testing)
- Windows tools (`netsh`, `route`, PowerShell, `taskkill`) are run from System32 by full path, so
  NetCombine works even when the PATH environment variable is broken.
- Uninstall now removes the install folder completely (including `wintun.dll`).
- Reconnects from a reused Windows source port to the same server could hang for up to 60 seconds
  because the engine's TCP stack held the old connection in TIME_WAIT.

[Unreleased]: https://github.com/jaisinghdeol17/Net-Combine/compare/v1.0.3...HEAD
[1.0.3]: https://github.com/jaisinghdeol17/Net-Combine/compare/v1.0.2...v1.0.3
[1.0.2]: https://github.com/jaisinghdeol17/Net-Combine/compare/v1.0.1...v1.0.2
[1.0.1]: https://github.com/jaisinghdeol17/Net-Combine/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/jaisinghdeol17/Net-Combine/releases/tag/v1.0.0
