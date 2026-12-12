package engine

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"netcombine/internal/balancer"
	"netcombine/internal/dnscache"
	"netcombine/internal/model"
	"netcombine/internal/netwin"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// memTun is an in-memory tun.Device bridging raw IP packets between a client stack and engine stack.
type memTun struct {
	inbound  chan []byte
	outbound chan []byte
	events   chan tun.Event
	closed   chan struct{}
}

func newMemTun() *memTun {
	return &memTun{
		inbound:  make(chan []byte, 256),
		outbound: make(chan []byte, 256),
		events:   make(chan tun.Event, 4),
		closed:   make(chan struct{}),
	}
}

func (m *memTun) File() *os.File        { return nil }
func (m *memTun) MTU() (int, error)     { return tunMTU, nil }
func (m *memTun) Name() (string, error) { return "memtun0", nil }
func (m *memTun) Events() <-chan tun.Event { return m.events }
func (m *memTun) BatchSize() int        { return 16 }

func (m *memTun) Close() error {
	select {
	case <-m.closed:
	default:
		close(m.closed)
		close(m.events)
	}
	return nil
}

func (m *memTun) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	select {
	case <-m.closed:
		return 0, os.ErrClosed
	case pkt := <-m.inbound:
		n := copy(bufs[0][offset:], pkt)
		sizes[0] = n
		return 1, nil
	}
}

func (m *memTun) Write(bufs [][]byte, offset int) (int, error) {
	for _, b := range bufs {
		pkt := append([]byte(nil), b[offset:]...)
		select {
		case <-m.closed:
			return 0, os.ErrClosed
		case m.outbound <- pkt:
		}
	}
	return len(bufs), nil
}

func TestEndToEndTCPAndUDPThroughEngine(t *testing.T) {
	// 1. Start real HTTP and UDP echo servers on 127.0.0.1
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("HELLO_NETCOMBINE_TCP"))
	}))
	defer httpSrv.Close()

	udpSrv, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer udpSrv.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, rerr := udpSrv.ReadFrom(buf)
			if rerr != nil {
				return
			}
			_, _ = udpSrv.WriteTo(append([]byte("ECHO:"), buf[:n]...), addr)
		}
	}()

	// Discover loopback interface index so IP_UNICAST_IF binds cleanly to loopback in tests
	loIface, err := net.InterfaceByName("Loopback Pseudo-Interface 1")
	loIdx := uint32(1)
	if err == nil {
		loIdx = uint32(loIface.Index)
	}

	bal := balancer.New(model.BalancerMode("adaptive"))
	bal.SyncAdapters([]model.AdapterInfo{{
		IfIndex: loIdx,
		Name:    "LoopbackTest",
		IPv4:    "127.0.0.1",
		Gateway: "127.0.0.1",
		Up:      true,
	}})
	bal.SetHealth(loIdx, true, 1, "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eng := &Engine{
		balancer:      bal,
		dnsCache:      dnscache.New(),
		allowLoopback: true,
		bgCtx:         ctx,
		bgCancel:      cancel,
	}

	// 2. Wire engine gVisor stack <-> memTun
	mt := newMemTun()
	defer mt.Close()

	engStack := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocolWithOptions(ipv4.Options{AllowExternalLoopbackTraffic: true})},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	defer engStack.Close()
	configureHighSpeedTCP(engStack)

	engEP := channel.New(256, tunMTU, "")
	if err := engStack.CreateNIC(nicID, engEP); err != nil {
		t.Fatalf("CreateNIC: %v", err)
	}
	_ = engStack.SetPromiscuousMode(nicID, true)
	_ = engStack.SetSpoofing(nicID, true)
	engStack.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})

	tcpFwd := tcp.NewForwarder(engStack, 8*1024*1024, 1024, func(r *tcp.ForwarderRequest) {
		go eng.handleTCP(ctx, r)
	})
	engStack.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)

	udpFwd := udp.NewForwarder(engStack, func(r *udp.ForwarderRequest) bool {
		id := r.ID()
		if !eng.isRoutableDest(net.IP(id.LocalAddress.AsSlice())) {
			return false
		}
		var wq waiter.Queue
		ep, uerr := r.CreateEndpoint(&wq)
		if uerr != nil {
			return false
		}
		go eng.handleUDP(ctx, id, &wq, ep)
		return true
	})
	engStack.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)

	go eng.pumpTunToStack(ctx, mt, engEP)
	go eng.pumpStackToTun(ctx, mt, engEP)

	// 3. Create a simulated Windows client gVisor stack connected to the other side of memTun
	cliStack := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocolWithOptions(ipv4.Options{AllowExternalLoopbackTraffic: true})},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	defer cliStack.Close()
	cliEP := channel.New(256, tunMTU, "")
	if err := cliStack.CreateNIC(1, cliEP); err != nil {
		t.Fatalf("cli CreateNIC: %v", err)
	}
	tunIP := net.ParseIP(netwin.TunnelIPv4).To4()
	if err := cliStack.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddrFrom4Slice(tunIP).WithPrefix(),
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("cli AddProtocolAddress: %v", err)
	}
	cliStack.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}})

	// Bridge client stack <-> memTun
	go func() {
		for {
			pkt := cliEP.ReadContext(ctx)
			if pkt == nil {
				return
			}
			buf := make([]byte, tunMTU+128)
			n := copyPacketBytes(pkt, buf)
			pkt.DecRef()
			if n > 0 {
				mt.inbound <- append([]byte(nil), buf[:n]...)
			}
		}
	}()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case raw := <-mt.outbound:
				v := buffer.NewViewSize(len(raw))
				copy(v.AsSlice(), raw)
				pb := stack.NewPacketBuffer(stack.PacketBufferOptions{
					Payload: buffer.MakeWithView(v),
				})
				cliEP.InjectInbound(header.IPv4ProtocolNumber, pb)
				pb.DecRef()
			}
		}
	}()

	// 4. Test real HTTP over TCP through the entire Wintun->gVisor->handleTCP->outbound->return pipeline!
	httpClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(cctx context.Context, network, addr string) (net.Conn, error) {
				host, portStr, _ := net.SplitHostPort(addr)
				port, _ := strconv.Atoi(portStr)
				ip := net.ParseIP(host).To4()
				return gonet.DialContextTCP(cctx, cliStack, tcpip.FullAddress{
					NIC:  1,
					Addr: tcpip.AddrFrom4Slice(ip),
					Port: uint16(port),
				}, ipv4.ProtocolNumber)
			},
		},
	}
	resp, err := httpClient.Get(httpSrv.URL)
	if err != nil {
		t.Fatalf("HTTP GET through engine failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "HELLO_NETCOMBINE_TCP" {
		t.Fatalf("unexpected TCP HTTP body: %q", string(body))
	}

	// 5. Test real UDP through the entire Wintun->gVisor->handleUDP->DialUDPForAdapter->return pipeline!
	udpAddr := udpSrv.LocalAddr().(*net.UDPAddr)
	uConn, err := gonet.DialUDP(cliStack, nil, &tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4Slice(udpAddr.IP.To4()),
		Port: uint16(udpAddr.Port),
	}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("gonet.DialUDP failed: %v", err)
	}
	defer uConn.Close()

	_ = uConn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := uConn.Write([]byte("PING")); err != nil {
		t.Fatalf("UDP write failed: %v", err)
	}
	uBuf := make([]byte, 128)
	un, err := uConn.Read(uBuf)
	if err != nil {
		t.Fatalf("UDP read failed: %v", err)
	}
	if string(uBuf[:un]) != "ECHO:PING" {
		t.Fatalf("unexpected UDP echo: %q", string(uBuf[:un]))
	}
}

func TestInstantFlowCutoverOnAdapterToggleOff(t *testing.T) {
	bal := balancer.New(model.ModeAuto)
	bal.SyncAdapters([]model.AdapterInfo{
		{IfIndex: 10, Name: "Ethernet", IPv4: "192.168.1.6", Gateway: "192.168.1.1", Up: true},
		{IfIndex: 20, Name: "Wi-Fi", IPv4: "192.168.1.11", Gateway: "192.168.1.1", Up: true},
	})
	bal.SetHealth(10, true, 15, "")
	bal.SetHealth(20, true, 15, "")

	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	eng := &Engine{
		balancer:    bal,
		dnsCache:    dnscache.New(),
		activeFlows: make(map[uint32]map[uint64]func()),
		bgCtx:       bgCtx,
		bgCancel:    bgCancel,
	}

	closed10 := 0
	closed20 := 0
	eng.registerFlowChecked(10, func() { closed10++ }, false)
	eng.registerFlowChecked(10, func() { closed10++ }, false)
	eng.registerFlowChecked(20, func() { closed20++ }, false)

	if !eng.UpdateAdapter(10, model.AdapterConfig{Enabled: false}) {
		t.Fatalf("expected UpdateAdapter to return true")
	}
	if closed10 != 2 {
		t.Fatalf("expected both active flows on adapter 10 to close immediately, got %d", closed10)
	}
	if closed20 != 0 {
		t.Fatalf("expected adapter 20 flows to stay open, got %d closed", closed20)
	}
}

func TestInstantDialCancelAndFlowReenable(t *testing.T) {
	bal := balancer.New(model.ModeAuto)
	bal.SyncAdapters([]model.AdapterInfo{
		{IfIndex: 10, Name: "Ethernet", IPv4: "192.168.1.6", Gateway: "192.168.1.1", Up: true},
		{IfIndex: 20, Name: "Wi-Fi", IPv4: "192.168.1.11", Gateway: "192.168.1.1", Up: true},
	})
	bal.SetHealth(10, true, 15, "")
	bal.SetHealth(20, true, 15, "")

	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	eng := &Engine{
		balancer:    bal,
		dnsCache:    dnscache.New(),
		activeFlows: make(map[uint32]map[uint64]func()),
		dialCancels: make(map[uint32]context.CancelFunc),
		dialCtxs:    make(map[uint32]context.Context),
		bgCtx:       bgCtx,
		bgCancel:    bgCancel,
	}

	dialCtx, releaseDial := eng.adapterDialCtx(bgCtx, 10)
	defer releaseDial()

	if !eng.UpdateAdapter(10, model.AdapterConfig{Enabled: false}) {
		t.Fatal("expected disable to succeed")
	}
	select {
	case <-dialCtx.Done():
	case <-time.After(100 * time.Millisecond):
		t.Fatal("expected in-flight dial context to cancel immediately on toggle OFF")
	}
	if _, ok := eng.registerFlowIfEnabled(10, func() {}); ok {
		t.Fatal("expected disabled adapter to reject late flow registration")
	}

	// Simulate adapter 20 currently busy, then toggle adapter 10 back ON -> must become immediately eligible
	eng.balancer.RecordConnStart(20)
	if !eng.UpdateAdapter(10, model.AdapterConfig{Enabled: true}) {
		t.Fatal("expected re-enable to succeed")
	}
	if !eng.balancer.IsEnabled(10) {
		t.Fatal("expected adapter 10 IsEnabled=true immediately")
	}
	dialCtx2, releaseDial2 := eng.adapterDialCtx(bgCtx, 10)
	defer releaseDial2()
	if dialCtx2.Err() != nil {
		t.Fatalf("expected fresh dial context after re-enable, got %v", dialCtx2.Err())
	}
	cands, res := eng.balancer.SelectForDial()
	eng.balancer.ReleaseDial(res)
	if len(cands) < 2 || cands[0].IfIndex != 10 {
		t.Fatalf("expected re-enabled idle adapter 10 to be picked first immediately, got %+v", cands)
	}
}

func TestAppTrackerTopAndRates(t *testing.T) {
	tr := NewAppTracker()
	c1, if1 := tr.RecordFlowStart("Brave", `C:\brave.exe`, 10)
	c2, if2 := tr.RecordFlowStart("Steam", `C:\steam.exe`, 20)
	c3, if3 := tr.RecordFlowStart("IDM", `C:\idman.exe`, 30)
	c4, _ := tr.RecordFlowStart("Windows Host", "", 10)
	c5, _ := tr.RecordFlowStart("Discord", "", 10)

	c1.RxBytes.Add(6_000_000)
	if1.RxBytes.Add(6_000_000)
	c1b, if1b := tr.RecordFlowStart("Brave", `C:\brave.exe`, 20)
	c1b.RxBytes.Add(4_000_000)
	if1b.RxBytes.Add(4_000_000)

	c2.RxBytes.Add(5_000_000)
	if2.RxBytes.Add(5_000_000)
	c3.RxBytes.Add(2_500_000)
	if3.RxBytes.Add(2_500_000)
	c4.RxBytes.Add(1_000_000)
	c5.RxBytes.Add(100_000)

	adapters := []model.AdapterState{
		{Info: model.AdapterInfo{IfIndex: 10, Name: "Ethernet", Kind: model.KindEthernet}},
		{Info: model.AdapterInfo{IfIndex: 20, Name: "Wi-Fi", Kind: model.KindWiFi}},
		{Info: model.AdapterInfo{IfIndex: 30, Name: "Ethernet 3", Kind: model.KindCellular}},
	}

	tr.SampleRates(1 * time.Second)
	top := tr.Top(4, true, nil, adapters)
	if len(top) != 4 {
		t.Fatalf("expected top 4 apps, got %d", len(top))
	}
	if top[0].Name != "Brave" || top[1].Name != "Steam" || top[2].Name != "IDM" || top[3].Name != "Windows Host" {
		t.Fatalf("unexpected ranking order: %+v", top)
	}
	if len(top[0].AdapterShares) != 2 || top[0].AdapterShares[0].Percent != 60 || top[0].AdapterShares[1].Percent != 40 {
		t.Fatalf("expected Brave 60%%/40%% split across Ethernet & Wi-Fi, got %+v", top[0].AdapterShares)
	}
}
