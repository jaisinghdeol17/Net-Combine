package engine

import (
	"context"
	"io"
	"net"
	"os"
	"runtime/pprof"
	"strconv"
	"testing"
	"time"

	"netcombine/internal/balancer"
	"netcombine/internal/dnscache"
	"netcombine/internal/model"
	"netcombine/internal/netwin"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
)

// benchPipeline wires a simulated Windows client stack -> memTun -> engine stack ->
// handleTCP -> real loopback socket, exactly like the live Wintun path minus the driver.
type benchPipeline struct {
	cli *stack.Stack
}

func newBenchPipeline(tb testing.TB) *benchPipeline {
	tb.Helper()
	loIdx := uint32(1)
	if lo, err := net.InterfaceByName("Loopback Pseudo-Interface 1"); err == nil {
		loIdx = uint32(lo.Index)
	}
	bal := balancer.New(model.ModeAuto)
	bal.SyncAdapters([]model.AdapterInfo{{IfIndex: loIdx, Name: "LoopbackBench", IPv4: "127.0.0.1", Gateway: "127.0.0.1", Up: true}})
	bal.SetHealth(loIdx, true, 1, "")

	ctx, cancel := context.WithCancel(context.Background())
	eng := &Engine{balancer: bal, dnsCache: dnscache.New(), allowLoopback: true, bgCtx: ctx, bgCancel: cancel}

	mt := newMemTun()
	engStack := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocolWithOptions(ipv4.Options{AllowExternalLoopbackTraffic: true})},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
	})
	configureHighSpeedTCP(engStack)
	engEP := channel.New(1024, tunMTU, "")
	if err := engStack.CreateNIC(nicID, engEP); err != nil {
		tb.Fatalf("CreateNIC: %v", err)
	}
	_ = engStack.SetPromiscuousMode(nicID, true)
	_ = engStack.SetSpoofing(nicID, true)
	engStack.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})
	fwd := tcp.NewForwarder(engStack, 8*1024*1024, 1024, func(r *tcp.ForwarderRequest) { go eng.handleTCP(ctx, r) })
	engStack.SetTransportProtocolHandler(tcp.ProtocolNumber, fwd.HandlePacket)
	go eng.pumpTunToStack(ctx, mt, engEP)
	go eng.pumpStackToTun(ctx, mt, engEP)

	cli := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocolWithOptions(ipv4.Options{AllowExternalLoopbackTraffic: true})},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
	})
	configureHighSpeedTCP(cli)
	cliEP := channel.New(1024, tunMTU, "")
	if err := cli.CreateNIC(1, cliEP); err != nil {
		tb.Fatalf("cli CreateNIC: %v", err)
	}
	tunIP := net.ParseIP(netwin.TunnelIPv4).To4()
	_ = cli.AddProtocolAddress(1, tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: tcpip.AddrFrom4Slice(tunIP).WithPrefix()}, stack.AddressProperties{})
	cli.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}})

	go func() {
		buf := make([]byte, maxPacketBuf)
		for {
			pkt := cliEP.ReadContext(ctx)
			if pkt == nil {
				return
			}
			n := copyPacketBytes(pkt, buf)
			pkt.DecRef()
			if n > 0 {
				select {
				case mt.inbound <- append([]byte(nil), buf[:n]...):
				case <-ctx.Done():
					return
				}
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
				pb := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithView(v)})
				cliEP.InjectInbound(header.IPv4ProtocolNumber, pb)
				pb.DecRef()
			}
		}
	}()

	tb.Cleanup(func() {
		cancel()
		_ = mt.Close()
		cli.Close()
		engStack.Close()
	})
	return &benchPipeline{cli: cli}
}

// stallDump writes every goroutine's stack (to NETCOMBINE_STALL_DUMP or stderr) and fails tb.
func stallDump(tb testing.TB, what string, err error) {
	tb.Helper()
	out := os.Stderr
	if path := os.Getenv("NETCOMBINE_STALL_DUMP"); path != "" {
		if f, ferr := os.Create(path); ferr == nil {
			defer f.Close()
			out = f
		}
	}
	_ = pprof.Lookup("goroutine").WriteTo(out, 1)
	tb.Fatalf("%s stalled: %v", what, err)
}

func (p *benchPipeline) dial(tb testing.TB, addr *net.TCPAddr) net.Conn {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, p.cli, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4Slice(addr.IP.To4()), Port: uint16(addr.Port)}, ipv4.ProtocolNumber)
	if err != nil {
		stallDump(tb, "dial through engine", err)
	}
	return c
}

// BenchmarkTCPDownload measures bulk download throughput through the full engine path
// (the direction that matters most for a connection combiner). Run with:
//
//	go test ./internal/engine -run ^$ -bench TCPDownload -benchtime 200x -cpuprofile cpu.out
func BenchmarkTCPDownload(b *testing.B) {
	const chunk = 1 << 20 // 1 MiB per iteration
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go func() {
		payload := make([]byte, 256*1024)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					if _, err := c.Write(payload); err != nil {
						return
					}
				}
			}(c)
		}
	}()

	p := newBenchPipeline(b)
	conn := p.dial(b, ln.Addr().(*net.TCPAddr))
	defer conn.Close()

	// Warm up past slow start so the measurement reflects steady-state throughput.
	if _, err := io.CopyN(io.Discard, conn, 8*chunk); err != nil {
		b.Fatal(err)
	}
	buf := make([]byte, 256*1024)
	b.SetBytes(chunk)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.CopyBuffer(io.Discard, io.LimitReader(conn, chunk), buf); err != nil {
			stallDump(b, "download chunk #"+itoa(i), err)
		}
	}
}

// BenchmarkTCPConnect measures per-connection setup cost through the engine
// (handshake via gVisor forwarder + outbound dial + flow bookkeeping), which dominates
// page loads that open many short connections.
func BenchmarkTCPConnect(b *testing.B) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) { _, _ = c.Write([]byte{1}); c.Close() }(c)
		}
	}()
	p := newBenchPipeline(b)
	addr := ln.Addr().(*net.TCPAddr)
	one := make([]byte, 1)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := p.dial(b, addr)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(c, one); err != nil {
			stallDump(b, "read after connect #"+itoa(i), err)
		}
		c.Close()
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

// TestReconnectSameSourcePort reproduces Windows reusing a source port to the same server
// right after the server closed the previous connection. The engine stack is the active
// closer toward Windows, so it holds that 4-tuple in TIME_WAIT; because the engine accepts
// via a tcp.Forwarder (no listener), gVisor drops a new SYN on a TIME_WAIT tuple, and the
// reconnect used to hang for the whole TIME_WAIT period (60 s by default).
func TestReconnectSameSourcePort(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) { _, _ = c.Write([]byte{7}); c.Close() }(c)
		}
	}()
	p := newBenchPipeline(t)
	srv := ln.Addr().(*net.TCPAddr)
	tunIP := net.ParseIP(netwin.TunnelIPv4).To4()
	local := tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4Slice(tunIP), Port: 40123}
	remote := tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4Slice(srv.IP.To4()), Port: uint16(srv.Port)}

	for round := 1; round <= 3; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c, err := gonet.DialTCPWithBind(ctx, p.cli, local, remote, ipv4.ProtocolNumber)
		cancel()
		if err != nil {
			t.Fatalf("round %d: reconnect from the same source port hung/failed: %v", round, err)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		one := make([]byte, 1)
		if _, err := io.ReadFull(c, one); err != nil || one[0] != 7 {
			t.Fatalf("round %d: read %v %v", round, one, err)
		}
		// Wait for the server's FIN (engine-side active close), then close our side.
		if _, err := c.Read(one); err != io.EOF {
			t.Fatalf("round %d: expected EOF after server close, got %v", round, err)
		}
		c.Close()
		time.Sleep(50 * time.Millisecond) // let the final ACK land
	}
}
