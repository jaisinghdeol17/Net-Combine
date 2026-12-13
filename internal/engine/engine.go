package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"netcombine/internal/balancer"
	"netcombine/internal/config"
	"netcombine/internal/dnscache"
	"netcombine/internal/model"
	"netcombine/internal/netwin"
	"netcombine/internal/preflight"
	"netcombine/internal/wintun"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	tunMTU       = 1500
	nicID        = tcpip.NICID(1)
	maxLogLines  = 80
	relayBufSz   = 128 * 1024 // per direction; 512 KB cost 1 MB per TCP flow for no throughput gain
	udpBufSz     = 64 * 1024
	maxPacketBuf = 65536
)

var (
	relayBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, relayBufSz)
			return &b
		},
	}
	udpBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, udpBufSz)
			return &b
		},
	}
)

// Engine coordinates Windows adapter discovery, Wintun/gVisor packet forwarding,
// pre-flight optimization, multi-WAN load balancing, and health monitoring.
type Engine struct {
	mu          sync.Mutex
	balancer    *balancer.Balancer
	dnsCache    *dnscache.Cache
	cfg         model.AppConfig
	elevated    bool
	wintunReady bool

	running        atomic.Bool
	starting       atomic.Bool
	preflightStage string
	startedAt      time.Time
	lastError      string

	bestDNS       []string

	tunPersist *netwin.PersistentTunnel
	tunDev     tun.Device
	tunIfIndex uint32
	tunIfName  string
	ipStack    *stack.Stack
	chEP       *channel.Endpoint
	runCancel  context.CancelFunc
	pumpWG     sync.WaitGroup

	allowLoopback bool
	dialErrLogged atomic.Int32
	refreshing    atomic.Bool

	appTracker   *AppTracker
	procResolver *netwin.SocketOwnerResolver
	idleMu       sync.RWMutex
	idleApps     []netwin.IdleAppInfo
	lastIdleScan time.Time

	flowsMu     sync.Mutex
	nextFlowID  atomic.Uint64
	activeFlows map[uint32]map[uint64]func()

	dialMu      sync.Mutex
	dialCancels map[uint32]context.CancelFunc
	dialCtxs    map[uint32]context.Context

	bgCtx    context.Context
	bgCancel context.CancelFunc

	logMu   sync.Mutex
	logs    []model.LogEntry
	logFile *os.File

	// launchCleanup tracks the route cleanup started when NetCombine opens; Start waits for it.
	launchCleanup sync.WaitGroup
}

func openSessionLogFile() *os.File {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		return nil
	}
	dir := filepath.Join(base, "NetCombine")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	p := filepath.Join(dir, "netcombine.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 512*1024 {
		_ = os.Remove(p)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil
	}
	return f
}

// New creates a new Engine instance and begins passive adapter & health monitoring.
func New() *Engine {
	cfg := config.Load()
	bal := balancer.New(cfg.Mode)
	bal.SetConfigs(cfg.Adapters)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	e := &Engine{
		balancer:    bal,
		dnsCache:    dnscache.New(),
		cfg:         cfg,
		bestDNS:     append([]string(nil), cfg.DNSServers...),
		elevated:     netwin.IsElevated(),
		appTracker:   NewAppTracker(),
		procResolver: netwin.NewSocketOwnerResolver(),
		activeFlows:  make(map[uint32]map[uint64]func()),
		dialCancels:  make(map[uint32]context.CancelFunc),
		dialCtxs:     make(map[uint32]context.Context),
		bgCtx:        bgCtx,
		bgCancel:    bgCancel,
		logFile:     openSessionLogFile(),
	}

	if _, err := wintun.EnsureLoaded(); err == nil {
		e.wintunReady = true
	} else {
		e.addLog("warn", fmt.Sprintf("Wintun driver preload warning: %v", err))
	}

	if e.elevated {
		// If NetCombine was closed abnormally (crash, power loss, killed) while combining,
		// its split routes may still be present. Remove them right away rather than at the
		// next GO, so normal internet works as soon as the app opens.
		e.launchCleanup.Add(1)
		go func() {
			defer e.launchCleanup.Done()
			netwin.CleanupStaleTunnelRoutes()
		}()
	}

	e.RefreshAdapters()
	if e.elevated {
		e.addLog("info", "Running with Administrator privileges. Ready to combine connections.")
	} else {
		e.addLog("warn", "Administrator privileges required to start the virtual network adapter.")
	}

	go e.monitorLoop()
	return e
}

// Close stops combining (if active), closes the persistent Wintun adapter, and terminates background monitors.
func (e *Engine) Close() {
	_ = e.Stop()
	e.closePersistentTunnel()
	e.bgCancel()
	e.logMu.Lock()
	if e.logFile != nil {
		_ = e.logFile.Close()
		e.logFile = nil
	}
	e.logMu.Unlock()
}

func (e *Engine) closePersistentTunnel() {
	e.mu.Lock()
	pt := e.tunPersist
	e.tunPersist = nil
	e.tunIfIndex = 0
	e.tunIfName = ""
	e.mu.Unlock()
	if pt != nil {
		_ = pt.Close()
	}
}

// Start creates the Wintun virtual adapter, configures /1 split routes, and launches TCP/UDP relays.
func (e *Engine) Start() error {
	e.mu.Lock()
	if e.running.Load() || e.starting.Load() {
		e.mu.Unlock()
		return nil
	}
	if !e.elevated {
		e.mu.Unlock()
		return errors.New("administrator privileges are required to create the Wintun virtual adapter")
	}
	e.starting.Store(true)
	e.lastError = ""
	e.mu.Unlock()

	defer func() {
		e.setPreflightStage("")
		e.starting.Store(false)
	}()

	if err := netwin.CheckSupportedPC(); err != nil {
		e.setError(err.Error())
		return err
	}
	e.launchCleanup.Wait()
	if _, err := wintun.EnsureLoaded(); err != nil {
		e.setError(fmt.Sprintf("Wintun load failed: %v", err))
		return err
	}
	e.wintunReady = true

	e.setPreflightStage("Scanning network adapters...")
	e.RefreshAdapters()

	e.setPreflightStage("Checking internet reachability & latency...")
	e.probeAllAdapters()

	healthy := e.balancer.SelectCandidates()
	if len(healthy) == 0 {
		err := errors.New("no enabled healthy internet adapters available")
		e.setError(err.Error())
		return err
	}

	e.setPreflightStage("Preparing virtual adapter...")
	bestDNS := []string{"1.1.1.1", "8.8.8.8"}
	curMode := e.balancer.Mode()
	e.mu.Lock()
	e.bestDNS = bestDNS
	e.cfg.Mode = curMode
	e.cfg.DNSServers = bestDNS
	cfgCopy := e.cfg
	e.mu.Unlock()
	_ = config.Save(cfgCopy)

	if curMode == model.ModeAuto {
		go e.calibrateAdaptersBg(healthy)
	}

	netwin.CleanupStaleTunnelRoutes()

	e.mu.Lock()
	pt := e.tunPersist
	e.mu.Unlock()

	reuseAdapter := pt != nil && pt.Alive()
	var dev tun.Device
	var err error
	if reuseAdapter {
		e.setPreflightStage("Enabling virtual adapter...")
		// Windows numbers a reconnecting network "NetCombine 2, 3, ..." while an earlier
		// "NetCombine" network profile still exists. Removing NetCombine's profiles before
		// every connect lets Windows name it plain "NetCombine" each time.
		netwin.CleanupStaleTunnelNLAProfiles()
		dev, err = pt.StartSession()
		if err != nil {
			_ = pt.Close()
			e.mu.Lock()
			if e.tunPersist == pt {
				e.tunPersist = nil
			}
			e.mu.Unlock()
			reuseAdapter = false
		}
	}

	if !reuseAdapter {
		if pt != nil {
			_ = pt.Close()
		}
		e.setPreflightStage("Creating Wintun adapter & optimizing routes...")
		netwin.CleanupStaleTunnelNLAProfiles()
		pt, err = netwin.OpenOrCreatePersistentTunnel(tunMTU)
		if err != nil {
			e.setError(fmt.Sprintf("CreateTUN failed: %v", err))
			return err
		}
		e.mu.Lock()
		e.tunPersist = pt
		e.mu.Unlock()

		dev, err = pt.StartSession()
		if err != nil {
			e.closePersistentTunnel()
			e.setError(fmt.Sprintf("Start Wintun session failed: %v", err))
			return err
		}
	}

	ifIndex := pt.IfIndex()
	ifName := pt.IfName()

	if err := netwin.EnsureTunnelConfigured(ifIndex, ifName, bestDNS, reuseAdapter); err != nil {
		_ = netwin.CleanupTunnelRoutes(ifIndex)
		_ = dev.Close()
		e.setError(fmt.Sprintf("Configure tunnel failed: %v", err))
		return err
	}
	e.dnsCache.Clear()
	netwin.FlushDNSCache()

	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	configureHighSpeedTCP(s)

	chEP := channel.New(16384, tunMTU, "")
	if tcpipErr := s.CreateNIC(nicID, chEP); tcpipErr != nil {
		_ = netwin.CleanupTunnelRoutes(ifIndex)
		_ = dev.Close()
		s.Close()
		err := fmt.Errorf("CreateNIC: %v", tcpipErr)
		e.setError(err.Error())
		return err
	}
	_ = s.SetPromiscuousMode(nicID, true)
	_ = s.SetSpoofing(nicID, true)
	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: nicID},
		{Destination: header.IPv6EmptySubnet, NIC: nicID},
	})

	runCtx, runCancel := context.WithCancel(context.Background())
	netwin.EnsureTunnelNetworkProfileNameAsync(runCtx, ifIndex, netwin.TunnelAdapterName)

	tcpFwd := tcp.NewForwarder(s, 32*1024*1024, 8192, func(r *tcp.ForwarderRequest) {
		e.handleTCP(runCtx, r) // gVisor already invokes the handler on its own goroutine
	})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)

	udpFwd := udp.NewForwarder(s, func(r *udp.ForwarderRequest) bool {
		id := r.ID()
		if !e.isRoutableDest(net.IP(id.LocalAddress.AsSlice())) {
			return false
		}
		var wq waiter.Queue
		ep, udpErr := r.CreateEndpoint(&wq)
		if udpErr != nil {
			return false
		}
		go e.handleUDP(runCtx, id, &wq, ep)
		return true
	})
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)

	e.mu.Lock()
	e.tunDev = dev
	e.tunIfIndex = ifIndex
	e.tunIfName = ifName
	e.ipStack = s
	e.chEP = chEP
	e.runCancel = runCancel
	e.startedAt = time.Now()
	e.dialErrLogged.Store(0)
	e.running.Store(true)
	e.mu.Unlock()

	netwin.SetHighProcessPriority(true)

	e.pumpWG.Add(2)
	go func() {
		defer e.pumpWG.Done()
		e.pumpTunToStack(runCtx, dev, chEP)
	}()
	go func() {
		defer e.pumpWG.Done()
		e.pumpStackToTun(runCtx, dev, chEP)
	}()

	e.addLog("info", fmt.Sprintf("Combining started on %s (IfIndex %d, mode: %s)", netwin.TunnelAdapterName, ifIndex, e.balancer.Mode()))
	return nil
}

// Stop tears down /1 routes, ends the active Wintun session (leaving the persistent virtual
// adapter intact for instant reuse), waits for packet pumps, and restores Windows routing.
func (e *Engine) Stop() error {
	e.mu.Lock()
	if !e.running.Load() {
		e.mu.Unlock()
		return nil
	}
	e.running.Store(false)
	cancel := e.runCancel
	dev := e.tunDev
	ifIdx := e.tunIfIndex
	s := e.ipStack
	chEP := e.chEP

	e.runCancel = nil
	e.tunDev = nil
	e.tunIfIndex = 0
	e.ipStack = nil
	e.chEP = nil
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	e.closeAllFlows()
	if ifIdx != 0 {
		_ = netwin.CleanupTunnelRoutes(ifIdx)
	}
	// Close the Wintun device first to unblock dev.Read, then wait for both pumps before closing gVisor.
	if dev != nil {
		_ = dev.Close()
	}
	if chEP != nil {
		chEP.Close()
	}
	e.pumpWG.Wait()
	if s != nil {
		s.Close()
	}
	// Remove this session's network profile so the next connect isn't numbered.
	netwin.CleanupStaleTunnelNLAProfiles()
	netwin.SetHighProcessPriority(false)
	if e.appTracker != nil {
		e.appTracker.Reset()
	}
	e.addLog("info", "Combining stopped and Windows routing restored.")
	return nil
}

func configureHighSpeedTCP(s *stack.Stack) {
	sack := tcpip.TCPSACKEnabled(true)
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)

	moderate := tcpip.TCPModerateReceiveBufferOption(true)
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &moderate)

	delay := tcpip.TCPDelayEnabled(false)
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &delay)

	cc := tcpip.CongestionControlOption("cubic")
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &cc)

	recovery := tcpip.TCPRACKLossDetection
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &recovery)

	rcvBuf := tcpip.TCPReceiveBufferSizeRangeOption{
		Min:     4096,
		Default: 4 * 1024 * 1024,
		Max:     32 * 1024 * 1024,
	}
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &rcvBuf)

	sndBuf := tcpip.TCPSendBufferSizeRangeOption{
		Min:     4096,
		Default: 4 * 1024 * 1024,
		Max:     32 * 1024 * 1024,
	}
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &sndBuf)

	// Skip TIME_WAIT. Connections are accepted through a tcp.Forwarder, and gVisor only
	// lets a new SYN take over a TIME_WAIT 4-tuple when a listening endpoint exists, so with the
	// default 60 s a reconnect from a reused Windows source port to the same server was silently
	// dropped and hung until Windows gave up. TIME_WAIT guards against delayed duplicates on
	// real networks; the Wintun link to the local machine has none, and any non-zero value still
	// costs a ~1 s SYN retransmit whenever a reused port lands inside it.
	timeWait := tcpip.TCPTimeWaitTimeoutOption(0)
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &timeWait)
}

func (e *Engine) setPreflightStage(stage string) {
	e.mu.Lock()
	e.preflightStage = stage
	e.mu.Unlock()
}

func (e *Engine) setError(msg string) {
	e.mu.Lock()
	e.lastError = msg
	e.mu.Unlock()
	e.addLog("error", msg)
}

// RefreshAdapters scans Windows network interfaces, updates the balancer,
// and closes flows on any adapter that went offline or changed IP.
func (e *Engine) RefreshAdapters() {
	if !e.refreshing.CompareAndSwap(false, true) {
		return
	}
	defer e.refreshing.Store(false)

	list, err := netwin.ListPhysicalAdapters()
	if err != nil {
		e.addLog("warn", fmt.Sprintf("Adapter scan failed: %v", err))
		return
	}
	dropped := e.balancer.SyncAdapters(list)
	for _, idx := range dropped {
		e.cancelAdapterDials(idx)
		e.closeFlowsOnAdapter(idx)
	}
}

// SetMode switches the balancing strategy between ModeEqual and ModeAuto immediately.
func (e *Engine) SetMode(mode model.BalancerMode) {
	if mode != model.ModeEqual {
		mode = model.ModeAuto
	}
	e.balancer.SetMode(mode)
	e.mu.Lock()
	e.cfg.Mode = mode
	cfgCopy := e.cfg
	e.mu.Unlock()
	go func() {
		_ = config.Save(cfgCopy)
	}()
	e.addLog("info", fmt.Sprintf("Scheduling mode switched to %s", mode))

	if mode == model.ModeAuto && e.running.Load() {
		healthy := e.balancer.SelectCandidates()
		go e.calibrateAdaptersBg(healthy)
	}
}

// Phone tethering can stop passing traffic for several seconds and then recover. A link that
// gives no speed reading is measured again after calibrationRetryDelay, up to
// calibrationAttempts times in total, so one bad moment doesn't leave it starved all session.
var (
	calibrationAttempts   = 3
	calibrationRetryDelay = 20 * time.Second
)

func (e *Engine) calibrateAdaptersBg(adapters []model.AdapterInfo) {
	calibrateWithRetry(e.bgCtx, adapters, calibrationAttempts, calibrationRetryDelay,
		func(ctx context.Context, list []model.AdapterInfo) map[uint32]float64 {
			ctx, cancel := context.WithTimeout(ctx, preflight.CalibrationBudget)
			defer cancel()
			return preflight.CalibrateAll(ctx, list)
		},
		func(retry []model.AdapterInfo) []model.AdapterInfo {
			// Retry only while combining in Auto mode, and only links that are still enabled.
			if !e.running.Load() || e.balancer.Mode() != model.ModeAuto {
				return nil
			}
			var keep []model.AdapterInfo
			for _, a := range retry {
				if info, ok := e.balancer.AdapterInfo(a.IfIndex); ok && e.balancer.IsEnabled(a.IfIndex) && info.Up && info.Gateway != "" {
					keep = append(keep, info)
				}
			}
			return keep
		},
		func(a model.AdapterInfo, mbps float64) {
			e.balancer.SetMeasuredSpeed(a.IfIndex, mbps)
			e.addLog("info", fmt.Sprintf("Auto-calibrated %s: ~%.1f Mbps", a.Name, mbps))
		},
		func(a model.AdapterInfo, willRetry bool) {
			if willRetry {
				e.addLog("info", fmt.Sprintf("Couldn't measure %s's speed; trying again in %s", a.Name, calibrationRetryDelay))
			} else {
				e.addLog("warn", fmt.Sprintf("Couldn't measure %s's speed; using an estimate until it carries traffic", a.Name))
			}
		},
	)
}

// calibrateWithRetry measures adapters and re-measures the ones that gave no reading.
// filter re-checks which adapters may still be retried (nil or empty stops early).
func calibrateWithRetry(
	ctx context.Context,
	adapters []model.AdapterInfo,
	attempts int,
	delay time.Duration,
	measure func(context.Context, []model.AdapterInfo) map[uint32]float64,
	filter func([]model.AdapterInfo) []model.AdapterInfo,
	onResult func(model.AdapterInfo, float64),
	onMiss func(a model.AdapterInfo, willRetry bool),
) {
	pending := adapters
	for attempt := 1; attempt <= attempts && len(pending) > 0; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			if pending = filter(pending); len(pending) == 0 {
				return
			}
		}
		speeds := measure(ctx, pending)
		var missed []model.AdapterInfo
		for _, a := range pending {
			if mbps, ok := speeds[a.IfIndex]; ok && mbps > 0 {
				onResult(a, mbps)
			} else {
				missed = append(missed, a)
			}
		}
		if ctx.Err() != nil {
			return
		}
		for _, a := range missed {
			onMiss(a, attempt < attempts)
		}
		pending = missed
	}
}

// UpdateAdapter updates an adapter's enabled toggle, immediately applying instant cutover and config save.
func (e *Engine) UpdateAdapter(ifIndex uint32, ac model.AdapterConfig) bool {
	if !e.balancer.UpdateAdapterConfig(ifIndex, ac) {
		return false
	}
	e.mu.Lock()
	e.cfg.Adapters = e.balancer.GetConfigs()
	cfgCopy := e.cfg
	e.mu.Unlock()
	go func() {
		_ = config.Save(cfgCopy)
	}()

	if !ac.Enabled {
		e.cancelAdapterDials(ifIndex)
		e.closeFlowsOnAdapter(ifIndex)
	} else {
		e.resetAdapterDialCtx(ifIndex)
		if e.running.Load() {
			go e.onboardAdapterNow(ifIndex)
		}
	}
	return true
}

func (e *Engine) adapterDialCtx(parent context.Context, ifIndex uint32) (context.Context, context.CancelFunc) {
	e.dialMu.Lock()
	if e.dialCtxs == nil {
		e.dialCtxs = make(map[uint32]context.Context)
		e.dialCancels = make(map[uint32]context.CancelFunc)
	}
	base, ok := e.dialCtxs[ifIndex]
	if !ok || base.Err() != nil {
		base, e.dialCancels[ifIndex] = context.WithCancel(e.bgCtx)
		e.dialCtxs[ifIndex] = base
	}
	e.dialMu.Unlock()

	ctx, cancel := context.WithCancel(parent)
	stopWatch := context.AfterFunc(base, cancel)
	return ctx, func() {
		stopWatch()
		cancel()
	}
}

func (e *Engine) cancelAdapterDials(ifIndex uint32) {
	e.dialMu.Lock()
	cancel := e.dialCancels[ifIndex]
	if e.dialCtxs != nil {
		delete(e.dialCtxs, ifIndex)
		delete(e.dialCancels, ifIndex)
	}
	e.dialMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (e *Engine) resetAdapterDialCtx(ifIndex uint32) {
	e.dialMu.Lock()
	if e.dialCtxs != nil {
		delete(e.dialCtxs, ifIndex)
		delete(e.dialCancels, ifIndex)
	}
	e.dialMu.Unlock()
}

func (e *Engine) registerFlowIfEnabled(ifIndex uint32, closeFn func()) (uint64, bool) {
	return e.registerFlowChecked(ifIndex, closeFn, true)
}

func (e *Engine) registerFlowChecked(ifIndex uint32, closeFn func(), requireEnabled bool) (uint64, bool) {
	id := e.nextFlowID.Add(1)
	e.flowsMu.Lock()
	defer e.flowsMu.Unlock()
	if requireEnabled && !e.balancer.IsEnabled(ifIndex) {
		return 0, false
	}
	if e.activeFlows == nil {
		e.activeFlows = make(map[uint32]map[uint64]func())
	}
	m, ok := e.activeFlows[ifIndex]
	if !ok {
		m = make(map[uint64]func())
		e.activeFlows[ifIndex] = m
	}
	m[id] = closeFn
	return id, true
}

func (e *Engine) unregisterFlow(ifIndex uint32, id uint64) {
	e.flowsMu.Lock()
	if m, ok := e.activeFlows[ifIndex]; ok {
		delete(m, id)
		if len(m) == 0 {
			delete(e.activeFlows, ifIndex)
		}
	}
	e.flowsMu.Unlock()
}

func (e *Engine) closeFlowsOnAdapter(ifIndex uint32) {
	e.flowsMu.Lock()
	m := e.activeFlows[ifIndex]
	delete(e.activeFlows, ifIndex)
	e.flowsMu.Unlock()
	for _, fn := range m {
		fn()
	}
}

func (e *Engine) closeAllFlows() {
	e.flowsMu.Lock()
	all := e.activeFlows
	e.activeFlows = make(map[uint32]map[uint64]func())
	e.flowsMu.Unlock()
	for _, m := range all {
		for _, fn := range m {
			fn()
		}
	}
}

func (e *Engine) onboardAdapterNow(ifIndex uint32) {
	info, ok := e.balancer.AdapterInfo(ifIndex)
	if !ok || !info.Up || info.Gateway == "" {
		e.RefreshAdapters()
		info, ok = e.balancer.AdapterInfo(ifIndex)
		if !ok || !info.Up || info.Gateway == "" {
			return
		}
	}
	healthy, lat, errMsg := preflight.VerifyAdapter(e.bgCtx, info)
	e.balancer.SetHealth(info.IfIndex, healthy, lat, errMsg)
	if healthy && e.balancer.Mode() == model.ModeAuto && e.running.Load() {
		e.calibrateAdaptersBg([]model.AdapterInfo{info})
	}
}

// Status returns a complete telemetry and configuration snapshot for the UI.
func (e *Engine) Status() model.EngineStatus {
	adapters, rxMbps, txMbps, rxBytes, txBytes, activeConns, activeCount := e.balancer.Snapshot()

	e.mu.Lock()
	lastErr := e.lastError
	started := e.startedAt
	stage := e.preflightStage
	bestDNS := append([]string(nil), e.bestDNS...)
	e.mu.Unlock()

	var uptime int64
	if e.running.Load() && !started.IsZero() {
		uptime = int64(time.Since(started).Seconds())
	}

	e.logMu.Lock()
	logsCopy := make([]model.LogEntry, len(e.logs))
	copy(logsCopy, e.logs)
	e.logMu.Unlock()

	var topApps []model.AppUsageState
	if e.appTracker != nil {
		e.idleMu.RLock()
		idle := e.idleApps
		e.idleMu.RUnlock()
		topApps = e.appTracker.Top(3, e.running.Load(), idle, adapters)
	}

	return model.EngineStatus{
		Running:          e.running.Load(),
		Starting:         e.starting.Load(),
		PreflightStage:   stage,
		Elevated:         e.elevated,
		WintunReady:      e.wintunReady,
		LastError:        lastErr,
		UptimeSec:        uptime,
		Mode:             e.balancer.Mode(),
		BestDNS:          bestDNS,
		TotalRxMbps:      rxMbps,
		TotalTxMbps:      txMbps,
		TotalRxBytes:     rxBytes,
		TotalTxBytes:     txBytes,
		ActiveConns:      activeConns,
		Adapters:         adapters,
		ActiveInterfaces: activeCount,
		TopApps:          topApps,
		Logs:             logsCopy,
	}
}

// Log records a message in the session log (and netcombine.log).
func (e *Engine) Log(level, msg string) {
	e.addLog(level, msg)
}

func (e *Engine) addLog(level, msg string) {
	now := time.Now()
	e.logMu.Lock()
	defer e.logMu.Unlock()
	e.logs = append(e.logs, model.LogEntry{
		Time:    now,
		Level:   level,
		Message: msg,
	})
	if len(e.logs) > maxLogLines {
		e.logs = e.logs[len(e.logs)-maxLogLines:]
	}
	if e.logFile != nil {
		_, _ = fmt.Fprintf(e.logFile, "%s [%s] %s\n", now.Format("15:04:05.000"), level, msg)
	}
}

func (e *Engine) monitorLoop() {
	rateTicker := time.NewTicker(500 * time.Millisecond)
	refreshTicker := time.NewTicker(1500 * time.Millisecond)
	probeTicker := time.NewTicker(4 * time.Second)
	defer rateTicker.Stop()
	defer refreshTicker.Stop()
	defer probeTicker.Stop()

	// Run an initial probe immediately so latencies populate right away.
	e.probeAllAdapters()

	lastRate := time.Now()
	for {
		select {
		case <-e.bgCtx.Done():
			return
		case now := <-rateTicker.C:
			elapsed := now.Sub(lastRate)
			lastRate = now
			e.balancer.SampleRates(elapsed)
			if e.appTracker != nil {
				e.appTracker.SampleRates(elapsed)
			}
		case <-refreshTicker.C:
			e.RefreshAdapters()
			if !e.running.Load() && e.procResolver != nil && time.Since(e.lastIdleScan) > 2*time.Second {
				e.lastIdleScan = time.Now()
				go func() {
					apps := e.procResolver.TopIdleSocketApps()
					e.idleMu.Lock()
					e.idleApps = apps
					e.idleMu.Unlock()
				}()
			}
		case <-probeTicker.C:
			e.RefreshAdapters()
			e.probeAllAdapters()
		}
	}
}

func (e *Engine) probeAllAdapters() {
	adapters, _, _, _, _, _, _ := e.balancer.Snapshot()
	var wg sync.WaitGroup
	for _, a := range adapters {
		if !a.Info.Up || a.Info.Gateway == "" {
			e.balancer.SetHealth(a.Info.IfIndex, false, -1, "Adapter offline")
			continue
		}
		wg.Add(1)
		go func(info model.AdapterInfo) {
			defer wg.Done()
			healthy, lat, errMsg := preflight.VerifyAdapter(e.bgCtx, info)
			e.balancer.SetHealth(info.IfIndex, healthy, lat, errMsg)
		}(a.Info)
	}
	wg.Wait()
}

func (e *Engine) pumpTunToStack(ctx context.Context, dev tun.Device, ep *channel.Endpoint) {
	batch := dev.BatchSize()
	if batch < 1 {
		batch = 1
	}
	bufs := make([][]byte, batch)
	sizes := make([]int, batch)
	for i := range bufs {
		bufs[i] = make([]byte, maxPacketBuf)
	}

	for {
		if ctx.Err() != nil {
			return
		}
		n, err := dev.Read(bufs, sizes, 0)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		for i := 0; i < n; i++ {
			sz := sizes[i]
			if sz < 20 {
				continue
			}
			pkt := bufs[i][:sz]
			var proto tcpip.NetworkProtocolNumber
			switch pkt[0] >> 4 {
			case 4:
				proto = header.IPv4ProtocolNumber
			case 6:
				proto = header.IPv6ProtocolNumber
			default:
				continue
			}
			v := buffer.NewViewSize(sz)
			copy(v.AsSlice(), pkt)
			pb := stack.NewPacketBuffer(stack.PacketBufferOptions{
				Payload: buffer.MakeWithView(v),
			})
			ep.InjectInbound(proto, pb)
			pb.DecRef()
		}
	}
}

func (e *Engine) pumpStackToTun(ctx context.Context, dev tun.Device, ep *channel.Endpoint) {
	batch := dev.BatchSize()
	if batch < 1 {
		batch = 1
	}
	backing := make([][]byte, batch)
	writeSlice := make([][]byte, batch)
	for i := range backing {
		backing[i] = make([]byte, maxPacketBuf)
	}

	for {
		pkt := ep.ReadContext(ctx)
		if pkt == nil {
			return
		}
		count := 0
		if n := copyPacketBytes(pkt, backing[0]); n > 0 {
			writeSlice[0] = backing[0][:n]
			count = 1
		}
		pkt.DecRef()

		for count < batch {
			next := ep.Read()
			if next == nil {
				break
			}
			if n := copyPacketBytes(next, backing[count]); n > 0 {
				writeSlice[count] = backing[count][:n]
				count++
			}
			next.DecRef()
		}

		if count > 0 {
			_, _ = dev.Write(writeSlice[:count], 0)
		}
	}
}

func copyPacketBytes(pkt *stack.PacketBuffer, dst []byte) int {
	views, offset := pkt.AsViewList()
	n := 0
	for v := views.Front(); v != nil; v = v.Next() {
		s := v.AsSlice()
		if offset > 0 {
			if offset >= len(s) {
				offset -= len(s)
				continue
			}
			s = s[offset:]
			offset = 0
		}
		if n+len(s) > len(dst) {
			break
		}
		copy(dst[n:], s)
		n += len(s)
	}
	return n
}

func (e *Engine) isRoutableDest(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	if ip4.IsLoopback() {
		return e.allowLoopback
	}
	if ip4.IsMulticast() || ip4.IsUnspecified() || ip4.Equal(net.IPv4bcast) {
		return false
	}
	return !ip4.Equal(tunnelIPv4)
}

// tunnelIPv4 is parsed once so per-flow routing checks don't allocate a string.
var tunnelIPv4 = net.ParseIP(netwin.TunnelIPv4).To4()

func (e *Engine) handleTCP(ctx context.Context, r *tcp.ForwarderRequest) {
	id := r.ID()
	dstIP := net.IP(id.LocalAddress.AsSlice())
	if !e.isRoutableDest(dstIP) {
		r.Complete(true)
		return
	}
	dstAddr := net.JoinHostPort(dstIP.String(), strconv.Itoa(int(id.LocalPort)))

	candidates, reservedIf := e.balancer.SelectForDial()
	if len(candidates) == 0 {
		r.Complete(true)
		return
	}

	var remoteConn net.Conn
	var chosen model.AdapterInfo
	maxTries := len(candidates)
	if maxTries > 3 {
		maxTries = 3
	}

	dialTimeout := 4 * time.Second
	if maxTries > 1 {
		dialTimeout = 1500 * time.Millisecond
	}

	for i := 0; i < maxTries; i++ {
		cand := candidates[i]
		if !e.balancer.IsEnabled(cand.IfIndex) {
			continue
		}
		dialBase, cancelAdapter := e.adapterDialCtx(ctx, cand.IfIndex)
		dialCtx, cancel := context.WithTimeout(dialBase, dialTimeout)
		c, err := netwin.DialerForAdapter(cand, dialTimeout).DialContext(dialCtx, "tcp4", dstAddr)
		cancel()
		cancelAdapter()
		if err == nil {
			if !e.balancer.IsEnabled(cand.IfIndex) {
				_ = c.Close()
				continue
			}
			remoteConn = c
			chosen = cand
			break
		}
		if !e.balancer.IsEnabled(cand.IfIndex) {
			continue
		}
		if e.balancer.RecordDialFailure(cand.IfIndex, err.Error()) {
			// The adapter's address looks gone. Re-scan Windows adapters: if it really is
			// down or changed IP, RefreshAdapters closes its flows; otherwise they keep running.
			go e.RefreshAdapters()
		}
		if e.dialErrLogged.Add(1) <= 5 {
			e.addLog("warn", fmt.Sprintf("TCP dial failed on %s -> %s: %v", cand.Name, dstAddr, err))
		}
	}

	if remoteConn == nil {
		e.balancer.ReleaseDial(reservedIf)
		r.Complete(true)
		return
	}

	var wq waiter.Queue
	ep, tcpErr := r.CreateEndpoint(&wq)
	if tcpErr != nil {
		e.balancer.ReleaseDial(reservedIf)
		_ = remoteConn.Close()
		r.Complete(true)
		return
	}
	r.Complete(false)

	localConn := gonet.NewTCPConn(&wq, ep)
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = remoteConn.Close()
			ep.Abort()
			_ = localConn.Close()
		})
	}
	flowID, enabledOK := e.registerFlowIfEnabled(chosen.IfIndex, closeBoth)
	if !enabledOK {
		e.balancer.ReleaseDial(reservedIf)
		closeBoth()
		return
	}
	counters := e.balancer.RecordConnStart(chosen.IfIndex)
	e.balancer.ReleaseDial(reservedIf)
	defer e.balancer.RecordConnEnd(chosen.IfIndex)
	defer e.unregisterFlow(chosen.IfIndex, flowID)

	srcIP := append(net.IP(nil), net.IP(id.RemoteAddress.AsSlice())...)
	srcPort := id.RemotePort
	appSlot, ifAppSlot, finishApp := e.attachFlowApp(false, srcIP, srcPort, chosen.IfIndex)
	defer finishApp()

	var wg sync.WaitGroup
	wg.Add(2)

	// Upload: local app -> remote server
	go func() {
		defer wg.Done()
		err := e.copyCounted(remoteConn, localConn, counters, appSlot, ifAppSlot, false)
		if tc, ok := remoteConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		if err != nil && !errors.Is(err, io.EOF) {
			_ = remoteConn.Close()
		} else {
			_ = remoteConn.SetReadDeadline(time.Now().Add(5 * time.Second))
		}
	}()

	// Download: remote server -> local app
	go func() {
		defer wg.Done()
		err := e.copyCounted(localConn, remoteConn, counters, appSlot, ifAppSlot, true)
		_ = localConn.CloseWrite()
		if err != nil && !errors.Is(err, io.EOF) {
			_ = localConn.Close()
		} else {
			_ = localConn.SetReadDeadline(time.Now().Add(5 * time.Second))
		}
	}()

	wg.Wait()
	_ = localConn.Close()
	_ = remoteConn.Close()
}

func (e *Engine) attachFlowApp(isUDP bool, srcIP net.IP, srcPort uint16, ifIndex uint32) (*atomic.Pointer[AppCounters], *atomic.Pointer[AppCounters], func()) {
	var slot, ifSlot atomic.Pointer[AppCounters]
	if e.appTracker == nil || e.procResolver == nil || srcPort == 0 {
		return &slot, &ifSlot, func() {}
	}
	var mu sync.Mutex
	var closed bool

	go func() {
		name, exePath := e.procResolver.ResolveSocketApp(isUDP, srcIP, srcPort)
		if name == "" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return
		}
		ac, ifAc := e.appTracker.RecordFlowStart(name, exePath, ifIndex)
		slot.Store(ac)
		ifSlot.Store(ifAc)
	}()

	return &slot, &ifSlot, func() {
		mu.Lock()
		closed = true
		ac := slot.Swap(nil)
		ifAc := ifSlot.Swap(nil)
		mu.Unlock()
		if ac != nil || ifAc != nil {
			e.appTracker.RecordFlowEnd(ac, ifAc)
		}
	}
}

func (e *Engine) copyCounted(dst io.Writer, src io.Reader, counters *balancer.AdapterCounters, appSlot, ifAppSlot *atomic.Pointer[AppCounters], isRx bool) error {
	bufPtr := relayBufPool.Get().(*[]byte)
	defer relayBufPool.Put(bufPtr)
	buf := *bufPtr
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			if counters != nil {
				if isRx {
					counters.RxBytes.Add(uint64(n))
				} else {
					counters.TxBytes.Add(uint64(n))
				}
			}
			if appSlot != nil {
				if ac := appSlot.Load(); ac != nil {
					if isRx {
						ac.RxBytes.Add(uint64(n))
					} else {
						ac.TxBytes.Add(uint64(n))
					}
				}
			}
			if ifAppSlot != nil {
				if iac := ifAppSlot.Load(); iac != nil {
					if isRx {
						iac.RxBytes.Add(uint64(n))
					} else {
						iac.TxBytes.Add(uint64(n))
					}
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

func (e *Engine) handleUDP(ctx context.Context, id stack.TransportEndpointID, wq *waiter.Queue, ep tcpip.Endpoint) {
	localConn := gonet.NewUDPConn(wq, ep)
	defer localConn.Close()

	dstIP := net.IP(id.LocalAddress.AsSlice())
	if !e.isRoutableDest(dstIP) {
		return
	}
	dstPort := id.LocalPort

	if dstPort == 53 {
		e.handleDNS(ctx, localConn, dstIP)
		return
	}

	candidates, reservedIf := e.balancer.SelectForDial()
	if len(candidates) == 0 {
		return
	}
	targetAddr := net.JoinHostPort(dstIP.String(), strconv.Itoa(int(dstPort)))
	const idleTimeout = 90 * time.Second

	maxTries := len(candidates)
	if maxTries > 3 {
		maxTries = 3
	}
	var remoteConn net.Conn
	var chosen model.AdapterInfo
	for i := 0; i < maxTries; i++ {
		cand := candidates[i]
		if !e.balancer.IsEnabled(cand.IfIndex) {
			continue
		}
		dialBase, cancelAdapter := e.adapterDialCtx(ctx, cand.IfIndex)
		dialCtx, cancel := context.WithTimeout(dialBase, 1500*time.Millisecond)
		c, err := netwin.DialUDPForAdapter(cand, 1500*time.Millisecond).DialContext(dialCtx, "udp4", targetAddr)
		cancel()
		cancelAdapter()
		if err == nil {
			if !e.balancer.IsEnabled(cand.IfIndex) {
				_ = c.Close()
				continue
			}
			remoteConn = c
			chosen = cand
			break
		}
		if !e.balancer.IsEnabled(cand.IfIndex) {
			continue
		}
		if e.balancer.RecordDialFailure(cand.IfIndex, err.Error()) {
			// The adapter's address looks gone. Re-scan Windows adapters: if it really is
			// down or changed IP, RefreshAdapters closes its flows; otherwise they keep running.
			go e.RefreshAdapters()
		}
		if e.dialErrLogged.Add(1) <= 5 {
			e.addLog("warn", fmt.Sprintf("UDP dial failed on %s -> %s: %v", cand.Name, targetAddr, err))
		}
	}
	if remoteConn == nil {
		e.balancer.ReleaseDial(reservedIf)
		return
	}

	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = remoteConn.Close()
			_ = localConn.Close()
		})
	}
	flowID, enabledOK := e.registerFlowIfEnabled(chosen.IfIndex, closeBoth)
	if !enabledOK {
		e.balancer.ReleaseDial(reservedIf)
		closeBoth()
		return
	}
	counters := e.balancer.RecordConnStart(chosen.IfIndex)
	e.balancer.ReleaseDial(reservedIf)
	defer e.balancer.RecordConnEnd(chosen.IfIndex)
	defer e.unregisterFlow(chosen.IfIndex, flowID)

	srcIP := append(net.IP(nil), net.IP(id.RemoteAddress.AsSlice())...)
	srcPort := id.RemotePort
	appSlot, ifAppSlot, finishApp := e.attachFlowApp(true, srcIP, srcPort, chosen.IfIndex)
	defer finishApp()

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		bufPtr := udpBufPool.Get().(*[]byte)
		defer udpBufPool.Put(bufPtr)
		buf := *bufPtr
		for {
			_ = localConn.SetReadDeadline(time.Now().Add(idleTimeout))
			n, rerr := localConn.Read(buf)
			if n > 0 {
				if _, werr := remoteConn.Write(buf[:n]); werr != nil {
					break
				}
				if counters != nil {
					counters.TxBytes.Add(uint64(n))
				}
				if ac := appSlot.Load(); ac != nil {
					ac.TxBytes.Add(uint64(n))
				}
				if iac := ifAppSlot.Load(); iac != nil {
					iac.TxBytes.Add(uint64(n))
				}
			}
			if rerr != nil {
				break
			}
		}
		_ = remoteConn.Close()
	}()

	go func() {
		defer wg.Done()
		bufPtr := udpBufPool.Get().(*[]byte)
		defer udpBufPool.Put(bufPtr)
		buf := *bufPtr
		for {
			_ = remoteConn.SetReadDeadline(time.Now().Add(idleTimeout))
			n, rerr := remoteConn.Read(buf)
			if n > 0 {
				if _, werr := localConn.Write(buf[:n]); werr != nil {
					break
				}
				if counters != nil {
					counters.RxBytes.Add(uint64(n))
				}
				if ac := appSlot.Load(); ac != nil {
					ac.RxBytes.Add(uint64(n))
				}
				if iac := ifAppSlot.Load(); iac != nil {
					iac.RxBytes.Add(uint64(n))
				}
			}
			if rerr != nil {
				break
			}
		}
		_ = localConn.Close()
	}()

	wg.Wait()
}

// handleDNS resolves DNS queries with zero-syscall RAM caching and automatic multi-adapter fallback.
func (e *Engine) handleDNS(ctx context.Context, localConn *gonet.UDPConn, dstIP net.IP) {
	bufPtr := udpBufPool.Get().(*[]byte)
	defer udpBufPool.Put(bufPtr)
	buf := *bufPtr

	respPtr := udpBufPool.Get().(*[]byte)
	defer udpBufPool.Put(respPtr)
	respBuf := *respPtr

	for {
		_ = localConn.SetReadDeadline(time.Now().Add(15 * time.Second))
		n, rerr := localConn.Read(buf)
		if n > 0 {
			query := buf[:n]
			if cached, hit := e.dnsCache.Lookup(query); hit {
				_, _ = localConn.Write(cached)
				continue
			}

			candidates := e.balancer.SelectCandidates()
			if len(candidates) == 0 {
				return
			}

			maxTries := len(candidates)
			if maxTries > 3 {
				maxTries = 3
			}

			e.mu.Lock()
			best := append([]string(nil), e.bestDNS...)
			e.mu.Unlock()

			if resp, ifIdx, ok := e.resolveUpstreamHedged(ctx, query, dstIP, candidates[:maxTries], best, respBuf); ok {
				e.dnsCache.Store(resp)
				_, _ = localConn.Write(resp)
				e.balancer.RecordBytes(ifIdx, uint64(len(resp)), uint64(n))
			}
		}
		if rerr != nil {
			return
		}
	}
}

// dnsHedgeDelay is how long the primary upstream gets before the next adapter is queried in parallel.
const dnsHedgeDelay = 200 * time.Millisecond

// resolveUpstreamHedged sends query via cands[0] and, if no answer arrives within dnsHedgeDelay
// (or that attempt fails), races the next candidate too. The first good reply wins, so one slow
// or lossy link no longer adds up to 1.8 s per lookup. The reply is copied into out.
func (e *Engine) resolveUpstreamHedged(ctx context.Context, query []byte, dstIP net.IP, cands []model.AdapterInfo, best []string, out []byte) ([]byte, uint32, bool) {
	if len(cands) == 0 {
		return nil, 0, false
	}
	type result struct {
		resp    []byte
		ifIndex uint32
		err     error
	}
	qctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Attempts may outlive this call (until cancelled), so they must not share the caller's buffer.
	q := append([]byte(nil), query...)
	results := make(chan result, len(cands))
	launch := func(cand model.AdapterInfo) {
		targetIP := dstIP.String()
		if dstIP.IsPrivate() && !dstIP.IsLoopback() {
			targetIP = pickBestPublicDNS(best, cand)
		}
		go func() {
			resp, err := queryDNSOnce(qctx, cand, net.JoinHostPort(targetIP, "53"), q)
			results <- result{resp: resp, ifIndex: cand.IfIndex, err: err}
		}()
	}

	launch(cands[0])
	next, pending := 1, 1
	hedge := time.NewTimer(dnsHedgeDelay)
	defer hedge.Stop()

	for pending > 0 {
		select {
		case r := <-results:
			pending--
			if r.err == nil {
				n := copy(out, r.resp)
				return out[:n], r.ifIndex, true
			}
			if ctx.Err() == nil {
				e.balancer.RecordDialFailure(r.ifIndex, r.err.Error())
			}
			if next < len(cands) {
				launch(cands[next])
				next++
				pending++
				hedge.Reset(dnsHedgeDelay)
			}
		case <-hedge.C:
			if next < len(cands) {
				launch(cands[next])
				next++
				pending++
				hedge.Reset(dnsHedgeDelay)
			}
		case <-ctx.Done():
			return nil, 0, false
		}
	}
	return nil, 0, false
}

func queryDNSOnce(ctx context.Context, cand model.AdapterInfo, targetAddr string, query []byte) ([]byte, error) {
	const timeout = 1800 * time.Millisecond
	dCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rc, err := netwin.DialUDPForAdapter(cand, timeout).DialContext(dCtx, "udp4", targetAddr)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	stop := context.AfterFunc(dCtx, func() { _ = rc.Close() }) // a hedge winner aborts the losers at once
	defer stop()

	_ = rc.SetDeadline(time.Now().Add(timeout))
	if _, err := rc.Write(query); err != nil {
		return nil, err
	}
	bufPtr := udpBufPool.Get().(*[]byte)
	defer udpBufPool.Put(bufPtr)
	n, err := rc.Read(*bufPtr)
	if err != nil {
		return nil, errors.New("DNS upstream timeout")
	}
	if n == 0 {
		return nil, errors.New("DNS upstream empty reply")
	}
	return append([]byte(nil), (*bufPtr)[:n]...), nil
}

func pickBestPublicDNS(best []string, adapter model.AdapterInfo) string {
	for _, s := range best {
		if ip := net.ParseIP(s); ip != nil && ip.To4() != nil && !ip.IsPrivate() {
			return s
		}
	}
	for _, s := range adapter.DNSServers {
		if ip := net.ParseIP(s); ip != nil && ip.To4() != nil && !ip.IsPrivate() {
			return s
		}
	}
	return "1.1.1.1"
}
