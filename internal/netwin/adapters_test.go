package netwin

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"netcombine/internal/model"
)

func TestClassifyAdapterAndVirtualFilter(t *testing.T) {
	if got := classifyAdapter(ifTypeIEEE80211, "Wi-Fi", "Intel Wi-Fi 6"); got != model.KindWiFi {
		t.Fatalf("expected wifi, got %s", got)
	}
	if got := classifyAdapter(ifTypeEthernetCSMACD, "Ethernet 2", "Remote NDIS based Internet Sharing Device"); got != model.KindCellular {
		t.Fatalf("expected cellular for RNDIS tethering, got %s", got)
	}
	if got := classifyAdapter(ifTypeEthernetCSMACD, "Ethernet", "Realtek PCIe GbE Family Controller"); got != model.KindEthernet {
		t.Fatalf("expected ethernet, got %s", got)
	}
	if !isVirtualAdapter("NetCombine", "Wintun Userspace Tunnel") {
		t.Fatalf("expected Wintun to be filtered as virtual adapter")
	}
	if isVirtualAdapter("Wi-Fi", "Intel(R) Wi-Fi 6 AX201") {
		t.Fatalf("physical Wi-Fi adapter should not be filtered")
	}
}

func TestListPhysicalAdaptersDoesNotError(t *testing.T) {
	list, err := ListPhysicalAdapters()
	if err != nil {
		t.Fatalf("ListPhysicalAdapters failed: %v", err)
	}
	for _, a := range list {
		if a.IfIndex == 0 || a.IPv4 == "" || a.Gateway == "" {
			t.Fatalf("unexpected incomplete adapter entry: %+v", a)
		}
	}
}

func TestBindControlSocketOption(t *testing.T) {
	lc := net.ListenConfig{
		Control: BindControl(1),
	}
	pc, err := lc.ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket with BindControl failed: %v", err)
	}
	_ = pc.Close()
}

func TestResolveSocketAppAndIdleCounts(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("tcp listen: %v", err)
	}
	defer ln.Close()

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("udp listen: %v", err)
	}
	defer pc.Close()

	res := NewSocketOwnerResolver()
	wantStem := strings.TrimSuffix(filepath.Base(os.Args[0]), filepath.Ext(os.Args[0]))

	tcpAddr := ln.Addr().(*net.TCPAddr)
	gotTCP, gotTCPPath := res.ResolveSocketApp(false, tcpAddr.IP, uint16(tcpAddr.Port))
	if !strings.EqualFold(gotTCP, wantStem) || gotTCPPath == "" {
		t.Fatalf("ResolveSocketApp TCP got (%q, %q), want stem %q", gotTCP, gotTCPPath, wantStem)
	}

	udpAddr := pc.LocalAddr().(*net.UDPAddr)
	gotUDP, _ := res.ResolveSocketApp(true, udpAddr.IP, uint16(udpAddr.Port))
	if !strings.EqualFold(gotUDP, wantStem) {
		t.Fatalf("ResolveSocketApp UDP got %q, want stem %q", gotUDP, wantStem)
	}

	// Verify ExtractExeIcon works against Windows cmd.exe without panicking
	if icon := ExtractExeIcon(`C:\Windows\System32\cmd.exe`); icon == nil {
		t.Fatalf("expected non-nil Windows cmd.exe icon")
	}
	for _, p := range []string{
		`C:\Program Files\WindowsApps\Ookla.SpeedtestbyOokla_1.27.200.0_x64__43tkc6nmykmb6\Speedtest.exe`,
		`C:\Users\Jai\AppData\Local\Programs\antigravity\resources\bin\language_server.exe`,
		`C:\Program Files (x86)\Steam\bin\cef\cef.win64\steamwebhelper.exe`,
	} {
		if _, err := os.Stat(p); err == nil {
			if icon := ExtractExeIcon(p); icon == nil {
				t.Fatalf("expected non-nil icon for %s", p)
			}
		}
	}

	_ = res.TopIdleSocketApps()
}
