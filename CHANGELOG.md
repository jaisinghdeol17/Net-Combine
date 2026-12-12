# Changelog

All notable changes to NetCombine are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added
- Automatic updates: every time NetCombine opens it checks GitHub for a newer release. A
  newer version is required: it is downloaded, checked against the SHA-256 GitHub publishes,
  installed, and NetCombine restarts on it. If GitHub can't be reached, NetCombine opens
  normally. Installed copies update through Setup (`--update`, keeps your shortcut
  choices); the portable build replaces itself.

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

[Unreleased]: https://github.com/jaisinghdeol17/Net-Combine/compare/v1.0.0...HEAD
[1.0.0]: https://github.com/jaisinghdeol17/Net-Combine/releases/tag/v1.0.0
