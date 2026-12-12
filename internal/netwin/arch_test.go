package netwin

import (
	"strings"
	"testing"
)

// Whatever architecture the tests run on (x64 dev machines, the x64 and ARM64 CI runners),
// the matching build must accept the PC.
func TestCheckSupportedPCAcceptsThisPC(t *testing.T) {
	if err := CheckSupportedPC(); err != nil {
		t.Fatalf("CheckSupportedPC rejected this PC: %v", err)
	}
}

func TestCheckMachineMatrix(t *testing.T) {
	cases := []struct {
		goarch  string
		native  uint16
		wantErr string
	}{
		{"amd64", machineAMD64, ""},
		{"arm64", machineARM64, ""},
		{"amd64", machineARM64, "NetCombine-Setup-arm64.exe"},
		{"amd64", machineI386, "32-bit"},
		{"arm64", machineAMD64, "doesn't match"},
	}
	for _, c := range cases {
		err := checkMachine(c.goarch, c.native)
		if c.wantErr == "" && err != nil {
			t.Errorf("%s on 0x%04x: unexpected error %v", c.goarch, c.native, err)
		}
		if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s on 0x%04x: got %v, want error containing %q", c.goarch, c.native, err, c.wantErr)
		}
	}
}
