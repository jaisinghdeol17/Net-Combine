package netwin

import (
	"fmt"

	"golang.org/x/sys/windows"
)

const (
	machineAMD64 = 0x8664
	machineARM64 = 0xAA64
	machineI386  = 0x014c
)

// CheckSupportedPC reports an error with a user-facing explanation when this PC's processor
// can't run NetCombine. The Wintun kernel driver must match the native CPU, so the x64 build
// works on every 64-bit Intel and AMD PC but not on ARM64 Windows, even though Windows on ARM
// can emulate the app itself.
func CheckSupportedPC() error {
	var processMachine, nativeMachine uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &processMachine, &nativeMachine); err != nil {
		return nil // API unavailable (very old Windows): don't block, the x64 binary already started
	}
	switch nativeMachine {
	case machineAMD64:
		return nil
	case machineARM64:
		return fmt.Errorf("this PC has an ARM64 processor; NetCombine currently needs a 64-bit Intel or AMD (x64) PC, because its network driver can't run under emulation")
	case machineI386:
		return fmt.Errorf("this PC runs 32-bit Windows; NetCombine needs 64-bit Windows 10 or 11")
	default:
		return fmt.Errorf("unsupported processor type 0x%04x; NetCombine needs a 64-bit Intel or AMD (x64) PC", nativeMachine)
	}
}
