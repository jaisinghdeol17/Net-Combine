# Third-party notices

NetCombine is MIT-licensed (see [LICENSE](LICENSE)). The released executables also contain the
following third-party components, each under its own license. Full license texts are available at
the linked sources and in each module's directory (`go mod download -json <module>`).

| Component | Used for | License |
| --- | --- | --- |
| [Wintun](https://www.wintun.net/) `wintun.dll` 0.14.1 for amd64 and arm64 (WireGuard LLC) | Virtual network adapter driver | Prebuilt Binaries License ([`internal/wintun/bin/LICENSE.txt`](internal/wintun/bin/LICENSE.txt)): official signed DLLs from wintun.net, redistributed unmodified and used only through the Wintun API |
| [golang.zx2c4.com/wintun](https://git.zx2c4.com/wintun-go/) | Go bindings for Wintun | MIT |
| [golang.zx2c4.com/wireguard](https://git.zx2c4.com/wireguard-go/) | `tun` device interface | MIT |
| [gVisor](https://github.com/google/gvisor) `gvisor.dev/gvisor` | User-space TCP/IP stack | Apache License 2.0 |
| [Gio](https://gioui.org/) `gioui.org` | GPU-rendered user interface | MIT or Unlicense |
| [go-text/typesetting](https://github.com/go-text/typesetting) | Text shaping (via Gio) | BSD-3-Clause or Unlicense |
| [Go standard library](https://go.dev/) and `golang.org/x/*` (`sys`, `net`, `text`, `image`, `exp`, `time`) | Runtime, Windows APIs | BSD-3-Clause |
| [google/btree](https://github.com/google/btree) | Data structure (via gVisor) | Apache License 2.0 |
| [godbus/dbus](https://github.com/godbus/dbus) | Indirect dependency of Gio (not used on Windows) | BSD-2-Clause |
| [Inter](https://rsms.me/inter/) typeface by Rasmus Andersson | UI font (embedded) | SIL Open Font License 1.1 |

## Apache License 2.0 notice (gVisor, google/btree)

Licensed under the Apache License, Version 2.0 (the "License"); you may not use these components
except in compliance with the License. You may obtain a copy of the License at
<https://www.apache.org/licenses/LICENSE-2.0>. Unless required by applicable law or agreed to in
writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.

## SIL Open Font License 1.1 (Inter)

The Inter font files in `internal/ui/fonts` are Copyright (c) 2016 The Inter Project Authors and
are licensed under the SIL Open Font License, Version 1.1 (<https://openfontlicense.org>).
