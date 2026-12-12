package netwin

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/windows"
)

const (
	machineAMD64 = 0x8664
	machineARM64 = 0xAA64
	machineI386  = 0x014c
)

// ReleasesURL is where users download the build that matches their PC.
const ReleasesURL = "https://github.com/jaisinghdeol17/Net-Combine/releases/latest"

// CheckSupportedPC returns a user-facing error when this build can't run its network driver on
// this PC. The Wintun kernel driver must match the native CPU, so the x64 build is for 64-bit
// Intel/AMD PCs and the ARM64 build for ARM64 PCs (Windows on ARM can emulate the x64 app, but
// not its driver).
func CheckSupportedPC() error {
	var processMachine, nativeMachine uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &processMachine, &nativeMachine); err != nil {
		return nil // API unavailable: don't block; the binary already started on this CPU
	}
	return checkMachine(runtime.GOARCH, nativeMachine)
}

func checkMachine(goarch string, nativeMachine uint16) error {
	switch {
	case goarch == "amd64" && nativeMachine == machineAMD64,
		goarch == "arm64" && nativeMachine == machineARM64:
		return nil
	case goarch == "amd64" && nativeMachine == machineARM64:
		return fmt.Errorf("this PC has an ARM64 processor, so it needs the ARM64 version of NetCombine (NetCombine-Setup-arm64.exe) from %s", ReleasesURL)
	case nativeMachine == machineI386:
		return fmt.Errorf("this PC runs 32-bit Windows; NetCombine needs 64-bit Windows 10 or 11")
	default:
		return fmt.Errorf("this NetCombine build (%s) doesn't match this PC's processor (type 0x%04x); download the matching version from %s", goarch, nativeMachine, ReleasesURL)
	}
}
