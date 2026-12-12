package wintun

import _ "embed"

//go:embed bin/amd64/wintun.dll
var embeddedDLL []byte

// expectedSHA256 is the official WireGuard LLC signed wintun.dll v0.14.1 (amd64).
const expectedSHA256 = "e5da8447dc2c320edc0fc52fa01885c103de8c118481f683643cacc3220dafce"
