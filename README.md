<div align="center">

<img src="docs/images/logo.png" alt="NetCombine logo" width="112">

# NetCombine

**Combine Wi-Fi, Ethernet and phone tethering into one faster internet connection on Windows.**

[![CI](https://github.com/jaisinghdeol17/Net-Combine/actions/workflows/ci.yml/badge.svg)](https://github.com/jaisinghdeol17/Net-Combine/actions/workflows/ci.yml)
[![Latest release](https://img.shields.io/github/v/release/jaisinghdeol17/Net-Combine?label=release)](https://github.com/jaisinghdeol17/Net-Combine/releases/latest)
[![Downloads](https://img.shields.io/github/downloads/jaisinghdeol17/Net-Combine/total)](https://github.com/jaisinghdeol17/Net-Combine/releases)
[![Platform](https://img.shields.io/badge/platform-Windows%2010%20%7C%2011-0078D6)](#requirements)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)

[**Website**](https://jaisinghdeol17.github.io/Net-Combine/) · [**Download**](https://github.com/jaisinghdeol17/Net-Combine/releases/latest) · [How it works](docs/ARCHITECTURE.md) · [Changelog](CHANGELOG.md) · [Report a bug](https://github.com/jaisinghdeol17/Net-Combine/issues/new/choose)

<img src="docs/images/dashboard.png" alt="NetCombine dashboard combining Ethernet and Wi-Fi" width="860">

</div>

## Why NetCombine

Most PCs have more than one way online (a wired connection, Wi-Fi, a phone hotspot) but Windows only uses one at a time. NetCombine spreads your traffic across all of them at once, so downloads, game updates and busy browser tabs can use the bandwidth of every link together.

- **No VPN server, no subscription.** Everything runs locally on your PC; traffic goes straight from each adapter to the internet.
- **One small native app.** A single 8 MB Windows executable written in Rust that needs about 15 MB of memory. No browser engine, no .NET, no background services.
- **Smart balancing.** *Auto* mode measures each link's speed and latency and sends more traffic to the faster one; *Equal* mode splits connections evenly.
- **Instant failover.** Switch an adapter off and its connections close at once, so apps reconnect through the remaining links. An unplugged link is noticed within about 2 seconds. A link without internet is left out within seconds.
- **Repairs itself.** If the virtual adapter stops working, NetCombine starts it again within about a second. If it keeps failing, NetCombine stops and your normal internet comes back.
- **Ethernet first.** While it isn't combining, NetCombine makes sure Windows prefers a wired connection that has internet over Wi-Fi or a phone.
- **See where your bandwidth goes.** Live per-adapter throughput, traffic share, and the top apps using each link.
- **Always up to date.** Every time it opens, NetCombine checks for a new version and installs it automatically, verified against the release's SHA-256 checksum.
- **Lives in the tray.** Close the window and NetCombine keeps running in the system tray; start or stop combining from there. Turn on **Start with Windows** in the tray menu to have it ready every time you sign in.

## Download and install

### Option 1: download the installer (recommended)

1. Download the installer for your PC from the [latest release](https://github.com/jaisinghdeol17/Net-Combine/releases/latest):

   | Your PC | Installer | Portable (no install) |
   | --- | --- | --- |
   | Windows x64: Intel or AMD processor (most PCs) | **`NetCombine-Setup.exe`** | `NetCombine.exe` |
   | Windows ARM64: ARM processor (e.g. Snapdragon) | **`NetCombine-Setup-arm64.exe`** | `NetCombine-arm64.exe` |

   Not sure? Open **Settings → System → About** and look at *System type*: "x64-based processor" means Windows x64, "ARM-based processor" means Windows ARM64. If you pick the wrong one, Setup tells you which one to get. 32-bit (x86) Windows isn't supported.
2. Run it and approve the Windows administrator (UAC) prompt.
3. Connect at least two networks, for example Ethernet plus Wi-Fi or a USB-tethered phone.
4. Press **GO**.

> [!NOTE]
> Builds aren't code-signed yet, so Windows SmartScreen may say *"Windows protected your PC"*. Click **More info → Run anyway**. Each release lists SHA-256 checksums so you can verify the download.

### Option 2: winget

> [!NOTE]
> NetCombine has been submitted to the winget catalog and is waiting for Microsoft's approval. Until then this command doesn't find it, so use Option 1.

Install with Windows' built-in package manager. It picks the right version for your PC (Intel/AMD or ARM64) and avoids the browser download warning:

```powershell
winget install jaisinghdeol17.NetCombine
```

Update later with `winget upgrade jaisinghdeol17.NetCombine`, and remove with `winget uninstall jaisinghdeol17.NetCombine`.

### Requirements

- Windows 10 or 11, 64-bit: any Intel or AMD (x64) PC, or an ARM64 PC with the ARM64 build
- Administrator rights. NetCombine creates a virtual network adapter and adjusts routes, which Windows only allows for administrators. It asks for them when it starts.
- Two or more working internet connections. VPN and virtual machine adapters don't count; NetCombine leaves them alone.

Nothing else needs to be installed: no .NET, Visual C++ runtime or drivers to download. Setup installs everything NetCombine needs, including the signed Wintun network driver library, and Windows already includes the rest.

## Using NetCombine

<img src="docs/images/ready.png" alt="NetCombine ready screen with the GO button" width="640" align="right">

- **GO / Stop Combining**: starts or stops combining. NetCombine first checks that every enabled link actually reaches the internet.
- **Adapter switches**: include or exclude a connection at any time. Changes apply instantly, with no restart.
- **Equal / Auto**: choose how traffic is shared (see below).
- **Close (×)**: hides the window to the tray. Use the tray menu to reopen, toggle combining, turn **Start with Windows** on or off, or exit.

**Auto** (default) weighs each link by its measured speed, latency and spare capacity, so a 300 Mbps fiber line gets more connections than a 50 Mbps hotspot. Every link keeps getting connections, so slow or flaky links (like phone tethering) still add their bandwidth instead of being dropped.
**Equal** spreads new connections evenly across all healthy links.

<br clear="right">

### Command line

| Option | Description |
| --- | --- |
| `-tray` | Start hidden in the system tray. |
| `-headless [seconds]` | Run without a window and start combining immediately, for the given time or until it is ended. |

## How it works

NetCombine adds a virtual network adapter ([Wintun](https://www.wintun.net/), a signed open-source virtual network adapter driver) and points Windows' traffic at it using two `/1` routes. These override the default route without replacing it, so stopping NetCombine instantly restores your normal setup. Packets from the adapter go into a user-space TCP/IP stack ([smoltcp](https://github.com/smoltcp-rs/smoltcp)) running inside the app. Each new TCP connection or UDP flow is then opened on a real adapter chosen by the load balancer, and data is relayed in both directions.

DNS is answered locally from a cache and resolved over all links at once (Cloudflare `1.1.1.1` and Google `8.8.8.8`), so the fastest link answers.

See **[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)** for the full design.

## FAQ

<details>
<summary><b>Will a single download get faster?</b></summary>

NetCombine balances **per connection**: every connection uses one link. Apps that open many connections at once (browsers, Steam, game launchers, download managers, torrent clients) benefit the most. A single connection, such as one large file over one HTTP stream, still runs at the speed of the link it was assigned to.
</details>

<details>
<summary><b>Does it work with IPv6?</b></summary>

Version 1.0 combines IPv4 traffic. While combining, IPv6 connections are caught and refused immediately, so apps switch to IPv4 within a millisecond instead of bypassing NetCombine.
</details>

<details>
<summary><b>Is my traffic sent through a third-party server?</b></summary>

No. There is no relay or VPN server. Each connection goes directly from one of your own adapters to its destination, exactly as it would without NetCombine.
</details>

<details>
<summary><b>Does it change anything while it isn't combining?</b></summary>

One thing: if Windows prefers Wi-Fi or a phone over a wired connection that has internet, NetCombine puts Ethernet first. Windows remembers that, also after uninstalling. To undo it, open the Ethernet adapter's IPv4 properties, choose **Advanced** and tick **Automatic metric**. NetCombine may set it again the next time it opens.
</details>

<details>
<summary><b>How do I uninstall it?</b></summary>

Use **Settings → Apps → Installed apps → NetCombine → Uninstall** (or the *Uninstall NetCombine* Start menu shortcut). The uninstaller removes the app, its shortcuts and its routes. Settings and logs live in `%LOCALAPPDATA%\NetCombine`.
</details>

<details>
<summary><b>Something isn't working. Where are the logs?</b></summary>

`%LOCALAPPDATA%\NetCombine\netcombine.log`. Please attach the relevant lines when you [open a bug report](https://github.com/jaisinghdeol17/Net-Combine/issues/new/choose).
</details>

## Building from source

Requires [Rust](https://rustup.rs/) (stable) with the MSVC build tools on Windows.

```powershell
git clone https://github.com/jaisinghdeol17/Net-Combine.git
cd Net-Combine
rustup target add aarch64-pc-windows-msvc
.\rust\build.ps1
```

`rust\build.ps1` runs the tests and lints, then builds the app and Setup for both x64 and ARM64 into `rust\dist`. CI runs the tests natively on Windows x64 and Windows ARM64, and there also installs, updates and uninstalls NetCombine.

### Tests and benchmarks

```powershell
cd rust
cargo test --workspace
cargo test --release --lib relay_speed -- --ignored --nocapture
```

The benchmark pushes real TCP traffic through the full packet path using an in-memory virtual adapter, so it needs neither administrator rights nor multiple networks.

### Project layout

| Path | Contents |
| --- | --- |
| `rust/src/engine.rs` | Starts, stops, watches and repairs combining |
| `rust/src/relay` | Packet engine: TCP, UDP and DNS between the virtual adapter and the real links |
| `rust/src/balancer.rs` | Link scoring, Auto/Equal scheduling, failover |
| `rust/src/win` | Windows adapters, routes, Wintun, process lookup, tray |
| `rust/src/ui` | The window and everything drawn in it |
| `rust/setup` | Self-contained installer and uninstaller |
| `site` | Project website, published to GitHub Pages by `.github/workflows/pages.yml` |
| `packaging/winget` | winget package manifests |
| `cmd`, `internal` | The earlier version in Go (up to 1.0.2), kept for reference |

## Contributing

Bug reports, ideas and pull requests are welcome. Please read [CONTRIBUTING.md](CONTRIBUTING.md) first, and report security issues privately as described in [SECURITY.md](SECURITY.md).

## License

NetCombine is released under the [MIT License](LICENSE). It bundles third-party components under their own licenses; see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
