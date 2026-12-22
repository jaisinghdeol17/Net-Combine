# Contributing to NetCombine

Thanks for taking the time to help. Bug reports, feature ideas, documentation fixes and code are
all welcome.

## Reporting bugs and requesting features

- Search [existing issues](https://github.com/jaisinghdeol17/Net-Combine/issues) first.
- Use the **Bug report** or **Feature request** template when opening a new issue.
- For bugs, include your Windows version, your adapters (for example "Ethernet + iPhone USB
  tethering"), the NetCombine version, and the relevant lines from
  `%LOCALAPPDATA%\NetCombine\netcombine.log`.
- **Security issues:** don't open a public issue. Follow [SECURITY.md](SECURITY.md).

## Development setup

You need Windows 10/11 (x64 or ARM64), stable [Rust](https://rustup.rs/) with the MSVC build tools, and Git.

```powershell
git clone https://github.com/jaisinghdeol17/Net-Combine.git
cd Net-Combine
rustup target add aarch64-pc-windows-msvc
.\rust\build.ps1     # tests, lints, app and Setup for x64 and ARM64
```

Running the app needs administrator rights (UAC prompt) and at least two connections. Most of the
engine can be tested without either:

```powershell
cd rust
cargo test --workspace                                             # unit and end-to-end tests
cargo test --release --lib relay_speed -- --ignored --nocapture    # throughput benchmark
```

## Pull requests

1. Fork the repository and create a branch from `main` (for example `fix/dns-timeout`).
2. Keep each pull request focused on one change.
3. Add or update tests for behaviour changes. Engine changes should keep the benchmarks green and
   not regress throughput.
4. Make sure `cargo clippy --workspace --all-targets -- -D warnings` and `cargo test --workspace` pass.
5. Update `CHANGELOG.md` under **Unreleased** for user-visible changes.
6. Describe *what* changed and *why* in the pull request, and how you tested it.

### Code style

- Idiomatic Rust without warnings. Say why each `unsafe` block is sound.
- Avoid allocations and locks on the per-packet and per-byte paths in `rust/src/relay`.
- Calls into Windows go in `rust/src/win`.

## Releases

Maintainers bump the version in `rust/Cargo.toml`, update `CHANGELOG.md`, run `rust\build.ps1`, wait for
CI to pass, tag `vX.Y.Z`, and attach `NetCombine-Setup.exe`, `NetCombine.exe`, `NetCombine-Setup-arm64.exe`
and `NetCombine-arm64.exe` with their SHA-256 checksums to a GitHub release. Never rename these files:
installed copies look for them by name and update themselves. If libraries changed, update
`THIRD_PARTY_NOTICES.md` and `rust/THIRD_PARTY_LICENSES.txt` too. Then copy `packaging/winget/manifests/.../<old version>` to the new
version, update `PackageVersion`, the installer URLs and SHA-256 hashes, check it with
`winget validate --manifest <folder>`, and submit it to
[microsoft/winget-pkgs](https://github.com/microsoft/winget-pkgs).

## Code of conduct

By participating you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md).
