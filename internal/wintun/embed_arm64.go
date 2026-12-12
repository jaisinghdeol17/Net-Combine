package wintun

import _ "embed"

//go:embed bin/arm64/wintun.dll
var embeddedDLL []byte

// expectedSHA256 is the official WireGuard LLC signed wintun.dll v0.14.1 (arm64).
const expectedSHA256 = "f7ba89005544be9d85231a9e0d5f23b2d15b3311667e2dad0debd344918a3f80"
