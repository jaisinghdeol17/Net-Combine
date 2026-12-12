package netwin

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"netcombine/internal/model"

	"golang.org/x/sys/windows"
)

const (
	ipUnicastIF           = 31 // IP_UNICAST_IF on Windows IPPROTO_IP
	ifTypeEthernetCSMACD  = 6
	ifTypeSoftwareLoopback = 24
	ifTypeIEEE80211       = 71
	ifTypeTunnel          = 131
	ifTypeWWANPP          = 243
	ifTypeWWANPP2         = 244

	TunnelAdapterName = "NetCombine"
	TunnelIPv4        = "10.254.0.1"
	TunnelNetmask     = "255.255.255.0"
)

// IsElevated reports whether the current process has Administrator privileges.
func IsElevated() bool {
	var token windows.Token
	err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token)
	if err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

// RelaunchElevated starts a new copy of the current executable with UAC elevation ("runas").
func RelaunchElevated() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	verbPtr, _ := windows.UTF16PtrFromString("runas")
	exePtr, _ := windows.UTF16PtrFromString(exe)
	cwd, _ := os.Getwd()
	cwdPtr, _ := windows.UTF16PtrFromString(cwd)
	var argsPtr *uint16
	if len(os.Args) > 1 {
		argsPtr, _ = windows.UTF16PtrFromString(strings.Join(os.Args[1:], " "))
	}
	return windows.ShellExecute(0, verbPtr, exePtr, argsPtr, cwdPtr, windows.SW_SHOWNORMAL)
}

// ListPhysicalAdapters returns active (and available) Windows IPv4 adapters excluding loopback/tunnel interfaces.
func ListPhysicalAdapters() ([]model.AdapterInfo, error) {
	flags := uint32(windows.GAA_FLAG_INCLUDE_PREFIX | windows.GAA_FLAG_INCLUDE_GATEWAYS)
	size := uint32(32 * 1024)
	var buf []byte
	for i := 0; i < 4; i++ {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_INET, flags, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return nil, fmt.Errorf("GetAdaptersAddresses: %w", err)
		}
	}

	var result []model.AdapterInfo
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		if aa.IfType == ifTypeSoftwareLoopback || aa.IfType == ifTypeTunnel {
			continue
		}
		name := windows.UTF16PtrToString(aa.FriendlyName)
		desc := windows.UTF16PtrToString(aa.Description)
		if strings.EqualFold(name, TunnelAdapterName) || isVirtualAdapter(name, desc) {
			continue
		}

		ipv4, prefix := extractFirstIPv4(aa.FirstUnicastAddress)
		if ipv4 == "" || strings.HasPrefix(ipv4, "169.254.") {
			continue
		}

		gw := extractFirstIPv4Gateway(aa.FirstGatewayAddress)
		if gw == "" {
			continue
		}

		dns := extractDNSServers(aa.FirstDnsServerAddress)
		linkBps := aa.ReceiveLinkSpeed
		if aa.TransmitLinkSpeed > linkBps {
			linkBps = aa.TransmitLinkSpeed
		}
		var linkMbps uint64
		if linkBps > 0 && linkBps != ^uint64(0) {
			linkMbps = linkBps / 1_000_000
		}

		result = append(result, model.AdapterInfo{
			IfIndex:     aa.IfIndex,
			LUID:        aa.Luid,
			Name:        name,
			Description: desc,
			Kind:        classifyAdapter(aa.IfType, name, desc),
			IPv4:        ipv4,
			PrefixLen:   prefix,
			Gateway:     gw,
			DNSServers:  dns,
			LinkMbps:    linkMbps,
			Up:          aa.OperStatus == windows.IfOperStatusUp,
		})
	}
	return result, nil
}

func isVirtualAdapter(name, desc string) bool {
	combined := strings.ToLower(name + " " + desc)
	skipTokens := []string{
		"wintun",
		"wireguard",
		"tap-windows",
		"openvpn",
		"hyper-v",
		"vethernet",
		"vmware",
		"virtualbox",
		"vbox",
		"tailscale",
		"zerotier",
		"radmin",
		"hamachi",
		"wsl",
		"loopback",
		"teredo",
		"isatap",
	}
	for _, tok := range skipTokens {
		if strings.Contains(combined, tok) {
			return true
		}
	}
	return false
}

func classifyAdapter(ifType uint32, name, desc string) model.AdapterKind {
	combined := strings.ToLower(name + " " + desc)
	switch ifType {
	case ifTypeIEEE80211:
		return model.KindWiFi
	case ifTypeWWANPP, ifTypeWWANPP2:
		return model.KindCellular
	case ifTypeEthernetCSMACD:
		cellularHints := []string{"rndis", "remote ndis", "internet sharing", "mobile", "android", "iphone", "apple mobile", "usb ethernet", "wwan", "cellular", "hotspot", "tether"}
		for _, h := range cellularHints {
			if strings.Contains(combined, h) {
				return model.KindCellular
			}
		}
		if containsWord(combined, "lte") || containsWord(combined, "5g") || containsWord(combined, "4g") {
			return model.KindCellular
		}
		return model.KindEthernet
	default:
		if strings.Contains(combined, "wi-fi") || strings.Contains(combined, "wifi") || strings.Contains(combined, "wireless") {
			return model.KindWiFi
		}
		if strings.Contains(combined, "rndis") || strings.Contains(combined, "cellular") || strings.Contains(combined, "mobile") {
			return model.KindCellular
		}
		return model.KindOther
	}
}

func containsWord(s, word string) bool {
	idx := strings.Index(s, word)
	for idx >= 0 {
		beforeOK := idx == 0 || !isAlphaNum(s[idx-1])
		afterIdx := idx + len(word)
		afterOK := afterIdx == len(s) || !isAlphaNum(s[afterIdx])
		if beforeOK && afterOK {
			return true
		}
		next := strings.Index(s[idx+1:], word)
		if next < 0 {
			return false
		}
		idx += 1 + next
	}
	return false
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func extractFirstIPv4(u *windows.IpAdapterUnicastAddress) (string, uint8) {
	for cur := u; cur != nil; cur = cur.Next {
		ip := sockaddrToIPv4(cur.Address)
		if ip != nil {
			return ip.String(), cur.OnLinkPrefixLength
		}
	}
	return "", 0
}

func extractFirstIPv4Gateway(g *windows.IpAdapterGatewayAddress) string {
	for cur := g; cur != nil; cur = cur.Next {
		ip := sockaddrToIPv4(cur.Address)
		if ip != nil && !ip.IsUnspecified() {
			return ip.String()
		}
	}
	return ""
}

func extractDNSServers(d *windows.IpAdapterDnsServerAdapter) []string {
	var out []string
	for cur := d; cur != nil; cur = cur.Next {
		ip := sockaddrToIPv4(cur.Address)
		if ip != nil {
			out = append(out, ip.String())
		}
	}
	return out
}

func sockaddrToIPv4(sa windows.SocketAddress) net.IP {
	if sa.Sockaddr == nil || sa.SockaddrLength < int32(unsafe.Sizeof(windows.RawSockaddrInet4{})) {
		return nil
	}
	raw := (*windows.RawSockaddr)(unsafe.Pointer(sa.Sockaddr))
	if raw.Family != windows.AF_INET {
		return nil
	}
	sin := (*windows.RawSockaddrInet4)(unsafe.Pointer(sa.Sockaddr))
	ip := net.IPv4(sin.Addr[0], sin.Addr[1], sin.Addr[2], sin.Addr[3])
	return ip
}

// FindAdapterByLUID resolves the Windows IfIndex and FriendlyName for an adapter LUID.
func FindAdapterByLUID(luid uint64) (uint32, string, error) {
	size := uint32(32 * 1024)
	var buf []byte
	for i := 0; i < 4; i++ {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, 0, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return 0, "", err
		}
	}
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		if aa.Luid == luid {
			return aa.IfIndex, windows.UTF16PtrToString(aa.FriendlyName), nil
		}
	}
	return 0, "", fmt.Errorf("adapter LUID %d not found", luid)
}

// DialerForAdapter returns a TCP net.Dialer pinned to the specified physical adapter via LocalAddr + IP_UNICAST_IF.
func DialerForAdapter(adapter model.AdapterInfo, timeout time.Duration) *net.Dialer {
	localIP := net.ParseIP(adapter.IPv4)
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 20 * time.Second,
		LocalAddr: &net.TCPAddr{IP: localIP},
		Control:   BindControl(adapter.IfIndex),
	}
}

// DialUDPForAdapter returns a UDP net.Dialer pinned to the specified physical adapter via LocalAddr + IP_UNICAST_IF.
func DialUDPForAdapter(adapter model.AdapterInfo, timeout time.Duration) *net.Dialer {
	localIP := net.ParseIP(adapter.IPv4)
	return &net.Dialer{
		Timeout:   timeout,
		LocalAddr: &net.UDPAddr{IP: localIP},
		Control:   BindControl(adapter.IfIndex),
	}
}

// BindControl returns a socket Control callback that forces outbound packets onto ifIndex via IP_UNICAST_IF.
func BindControl(ifIndex uint32) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		if !strings.Contains(network, "4") && !strings.HasPrefix(network, "tcp") && !strings.HasPrefix(network, "udp") {
			return nil
		}
		var sockErr error
		err := c.Control(func(fd uintptr) {
			var opt [4]byte
			// Windows IP_UNICAST_IF requires the interface index in network (big-endian) byte order.
			binary.BigEndian.PutUint32(opt[:], ifIndex)
			sockErr = windows.Setsockopt(windows.Handle(fd), windows.IPPROTO_IP, ipUnicastIF, &opt[0], 4)
			// Leave SO_RCVBUF/SO_SNDBUF untouched so Windows TCP Auto-Tuning scales dynamically,
			// and disable Nagle on TCP sockets for lowest latency.
			if strings.HasPrefix(network, "tcp") {
				_ = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_TCP, windows.TCP_NODELAY, 1)
			}
		})
		if err != nil {
			return err
		}
		return sockErr
	}
}

// SetHighProcessPriority elevates NetCombine's Windows process scheduling priority while combining.
func SetHighProcessPriority(high bool) {
	prio := uint32(windows.NORMAL_PRIORITY_CLASS)
	if high {
		prio = windows.HIGH_PRIORITY_CLASS
	}
	_ = windows.SetPriorityClass(windows.CurrentProcess(), prio)
}

// FlushDNSCache clears the Windows OS DNS resolver cache natively via dnsapi.dll
// so newly selected fastest DNS servers take effect immediately.
func FlushDNSCache() {
	dnsapi := windows.NewLazySystemDLL("dnsapi.dll")
	proc := dnsapi.NewProc("DnsFlushResolverCache")
	if proc.Find() == nil {
		_, _, _ = proc.Call()
	}
}

// EnsureTunnelConfigured applies IPv4 address, MTU, DNS servers (skipping unchanged
// IP/DNS steps when reusing an existing persistent adapter), and /1 split routes.
func EnsureTunnelConfigured(ifIndex uint32, ifName string, dnsServers []string, reuseExisting bool) error {
	if ifName == "" {
		ifName = TunnelAdapterName
	}
	idxStr := strconv.FormatUint(uint64(ifIndex), 10)
	if len(dnsServers) == 0 {
		dnsServers = []string{"1.1.1.1", "8.8.8.8"}
	}

	needIPAndMTU := true
	needDNS := true
	if reuseExisting {
		hasIP, hasDNS := adapterHasTunnelIPAndDNS(ifIndex, TunnelIPv4, dnsServers)
		if hasIP {
			needIPAndMTU = false
		}
		if hasDNS {
			needDNS = false
		}
	}

	if needIPAndMTU {
		var ipErr error
		for attempt := 0; attempt < 4; attempt++ {
			ipErr = runHidden("netsh", "interface", "ipv4", "set", "address",
				"name="+ifName, "source=static", "address="+TunnelIPv4, "mask="+TunnelNetmask, "store=active")
			if ipErr == nil {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if ipErr != nil {
			return fmt.Errorf("set tunnel IP (%s): %w", ifName, ipErr)
		}

		// Enforce 1500 MTU on Wintun subinterfaces so Windows advertises proper MSS=1460 instead of 65535.
		_ = runHidden("netsh", "interface", "ipv4", "set", "subinterface", ifName, "mtu=1500", "store=active")
		_ = runHidden("netsh", "interface", "ipv6", "set", "subinterface", ifName, "mtu=1500", "store=active")
	}

	if needDNS {
		_ = runHidden("netsh", "interface", "ipv4", "set", "dnsservers",
			"name="+ifName, "source=static", "address="+dnsServers[0], "register=none", "validate=no")
		for i := 1; i < len(dnsServers); i++ {
			_ = runHidden("netsh", "interface", "ipv4", "add", "dnsservers",
				"name="+ifName, "address="+dnsServers[i], "index="+strconv.Itoa(i+1), "validate=no")
		}
	}

	// Pre-clean any stale routes left from an earlier crash before adding fresh /1 routes.
	_ = CleanupTunnelRoutes(ifIndex)

	// Inject IPv4 /1 split routes so all non-LAN IPv4 traffic enters Wintun without erasing default gateways.
	if err := addSplitRouteIPv4("0.0.0.0/1", "0.0.0.0", "128.0.0.0", idxStr); err != nil {
		return fmt.Errorf("add lower /1 route: %w", err)
	}
	if err := addSplitRouteIPv4("128.0.0.0/1", "128.0.0.0", "128.0.0.0", idxStr); err != nil {
		_ = CleanupTunnelRoutes(ifIndex)
		return fmt.Errorf("add upper /1 route: %w", err)
	}

	// Trap IPv6 /1 routes into Wintun (best-effort) so browsers do not bypass the combiner via IPv6;
	// gVisor immediately rejects IPv6 TCP with RST so Happy Eyeballs falls back to IPv4 in <1ms.
	_ = runHidden("netsh", "interface", "ipv6", "add", "route",
		"prefix=::/1", "interface="+idxStr, "metric=5", "store=active")
	_ = runHidden("netsh", "interface", "ipv6", "add", "route",
		"prefix=8000::/1", "interface="+idxStr, "metric=5", "store=active")
	return nil
}

func adapterHasTunnelIPAndDNS(ifIndex uint32, wantIP string, wantDNS []string) (bool, bool) {
	flags := uint32(windows.GAA_FLAG_INCLUDE_PREFIX)
	size := uint32(32 * 1024)
	var buf []byte
	for i := 0; i < 4; i++ {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_INET, flags, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return false, false
		}
	}
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		if aa.IfIndex != ifIndex {
			continue
		}
		ip, _ := extractFirstIPv4(aa.FirstUnicastAddress)
		hasIP := ip == wantIP
		gotDNS := extractDNSServers(aa.FirstDnsServerAddress)
		hasDNS := len(gotDNS) == len(wantDNS)
		if hasDNS {
			for i := range wantDNS {
				if gotDNS[i] != wantDNS[i] {
					hasDNS = false
					break
				}
			}
		}
		return hasIP, hasDNS
	}
	return false, false
}

func addSplitRouteIPv4(cidr, netDest, netMask, idxStr string) error {
	if err := runHidden("netsh", "interface", "ipv4", "add", "route",
		"prefix="+cidr, "interface="+idxStr, "nexthop=0.0.0.0", "metric=5", "store=active"); err == nil {
		return nil
	}
	if err := runHidden("route", "add", netDest, "mask", netMask, TunnelIPv4, "metric", "5", "if", idxStr); err == nil {
		return nil
	}
	return runHidden("route", "add", netDest, "mask", netMask, "0.0.0.0", "metric", "5", "if", idxStr)
}

// CleanupStaleTunnelRoutes removes any leftover /1 split routes tied to an earlier tunnel session.
func CleanupStaleTunnelRoutes() {
	_ = runHidden("route", "delete", "0.0.0.0", "mask", "128.0.0.0", "0.0.0.0")
	_ = runHidden("route", "delete", "128.0.0.0", "mask", "128.0.0.0", "0.0.0.0")
	_ = runHidden("route", "delete", "0.0.0.0", "mask", "128.0.0.0", TunnelIPv4)
	_ = runHidden("route", "delete", "128.0.0.0", "mask", "128.0.0.0", TunnelIPv4)
}

// CleanupTunnelRoutes removes the /1 split routes tied to the Wintun interface.
func CleanupTunnelRoutes(ifIndex uint32) error {
	if ifIndex == 0 {
		return nil
	}
	idxStr := strconv.FormatUint(uint64(ifIndex), 10)
	_ = runHidden("netsh", "interface", "ipv4", "delete", "route", "prefix=0.0.0.0/1", "interface="+idxStr, "store=active")
	_ = runHidden("netsh", "interface", "ipv4", "delete", "route", "prefix=128.0.0.0/1", "interface="+idxStr, "store=active")
	_ = runHidden("netsh", "interface", "ipv6", "delete", "route", "prefix=::/1", "interface="+idxStr, "store=active")
	_ = runHidden("netsh", "interface", "ipv6", "delete", "route", "prefix=8000::/1", "interface="+idxStr, "store=active")
	err1 := runHidden("route", "delete", "0.0.0.0", "mask", "128.0.0.0", "if", idxStr)
	err2 := runHidden("route", "delete", "128.0.0.0", "mask", "128.0.0.0", "if", idxStr)
	if err1 != nil {
		return err1
	}
	return err2
}

func runHidden(name string, args ...string) error {
	cmd := exec.Command(SystemTool(name), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return err
		}
		return fmt.Errorf("%w: %s", err, msg)
	}
	return nil
}
