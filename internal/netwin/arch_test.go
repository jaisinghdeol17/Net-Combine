package netwin

import (
	"runtime"
	"testing"
)

// The x64 build must accept every 64-bit Intel/AMD PC (the CI runners and dev machines are x64).
func TestCheckSupportedPCAcceptsX64(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("x64-only check")
	}
	if err := CheckSupportedPC(); err != nil {
		t.Fatalf("CheckSupportedPC rejected this x64 PC: %v", err)
	}
}
