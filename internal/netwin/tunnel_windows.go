package netwin

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wintun"
)

const (
	// TunnelType is the Windows network adapter type name registered with Wintun.
	TunnelType = "NetCombine"

	wintunRingCapacity = 0x800000 // 8 MiB ring buffer (matches wireguard-go default)
	tunBatchSize       = 32
	tunBurstRateNs     = int64(time.Second / 2)
	tunSpinRateBytes   = 800_000_000 / 8 // 800 Mbps threshold for busy-poll spin
	tunSpinDurationNs  = int64(time.Millisecond / 80)
)

// TunnelAdapterGUID is a fixed deterministic GUID for NetCombine's virtual adapter
// so Windows reuses the exact same interface identity and NLA network profile
// rather than creating a new virtual network device on every connect.
var TunnelAdapterGUID = windows.GUID{
	Data1: 0x7A9C3E10,
	Data2: 0x5E4B,
	Data3: 0x4C89,
	Data4: [8]byte{0x91, 0x2F, 0x4E, 0x45, 0x54, 0x43, 0x4D, 0x42},
}

// PersistentTunnel owns a single reusable Wintun kernel adapter handle across
// multiple connect/disconnect sessions. Ending a session disconnects the virtual
// link cleanly without deleting and recreating the Windows network adapter.
type PersistentTunnel struct {
	mu      sync.Mutex
	adapter *wintun.Adapter
	luid    uint64
	ifIndex uint32
	ifName  string
	name    string
	mtu     int
	guid    windows.GUID
	closed  bool
}

// OpenOrCreatePersistentTunnel opens or creates the single Wintun virtual adapter
// using TunnelAdapterGUID and resolves its Windows IfIndex and FriendlyName.
func OpenOrCreatePersistentTunnel(mtu int) (*PersistentTunnel, error) {
	if mtu <= 0 {
		mtu = 1500
	}
	adapter, err := wintun.CreateAdapter(TunnelAdapterName, TunnelType, &TunnelAdapterGUID)
	if err != nil {
		return nil, fmt.Errorf("CreateAdapter(%s): %w", TunnelAdapterName, err)
	}
	luid := adapter.LUID()
	ifIdx, ifName, err := FindAdapterByLUID(luid)
	if err != nil {
		_ = adapter.Close()
		return nil, fmt.Errorf("Locate Wintun adapter failed: %w", err)
	}
	// If Windows named the adapter "NetCombine 2" (an old adapter still held the name),
	// give it its proper name back.
	if ifName != "" && !strings.EqualFold(ifName, TunnelAdapterName) {
		if runHidden("netsh", "interface", "set", "interface", "name="+ifName, "newname="+TunnelAdapterName) == nil {
			ifName = TunnelAdapterName
		}
	}
	return &PersistentTunnel{
		adapter: adapter,
		luid:    luid,
		ifIndex: ifIdx,
		ifName:  ifName,
		name:    TunnelAdapterName,
		mtu:     mtu,
		guid:    TunnelAdapterGUID,
	}, nil
}

// IfIndex returns the Windows interface index of the persistent virtual adapter.
func (p *PersistentTunnel) IfIndex() uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ifIndex
}

// IfName returns the Windows friendly interface name of the persistent virtual adapter.
func (p *PersistentTunnel) IfName() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ifName
}

// LUID returns the Windows interface LUID of the persistent virtual adapter.
func (p *PersistentTunnel) LUID() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.luid
}

// Alive reports whether the underlying Windows adapter is still registered in the OS.
func (p *PersistentTunnel) Alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.adapter == nil {
		return false
	}
	idx, name, err := FindAdapterByLUID(p.luid)
	if err != nil || idx == 0 {
		return false
	}
	p.ifIndex = idx
	if name != "" {
		p.ifName = name
	}
	return true
}

// StartSession begins a new packet ring session on the existing virtual adapter
// (bringing its Windows link state UP) without recreating the adapter device.
func (p *PersistentTunnel) StartSession() (tun.Device, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.adapter == nil {
		return nil, errors.New("persistent tunnel is closed")
	}
	sess, err := p.adapter.StartSession(wintunRingCapacity)
	if err != nil {
		return nil, fmt.Errorf("StartSession: %w", err)
	}
	return &tunnelSessionDevice{
		name:     p.name,
		mtu:      p.mtu,
		luid:     p.luid,
		session:  sess,
		readWait: sess.ReadWaitEvent(),
		events:   make(chan tun.Event, 4),
	}, nil
}

// Close destroys the underlying Wintun adapter handle on final application shutdown.
func (p *PersistentTunnel) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	ad := p.adapter
	p.adapter = nil
	p.ifIndex = 0
	p.mu.Unlock()

	if ad != nil {
		return ad.Close()
	}
	return nil
}

type sessionRateTracker struct {
	current       atomic.Uint64
	nextByteCount atomic.Uint64
	nextStartTime atomic.Int64
	changing      atomic.Bool
}

func (r *sessionRateTracker) update(packetLen uint64) {
	now := time.Now().UnixNano()
	total := r.nextByteCount.Add(packetLen)
	period := now - r.nextStartTime.Load()
	if period >= tunBurstRateNs {
		if !r.changing.CompareAndSwap(false, true) {
			return
		}
		r.nextStartTime.Store(now)
		if period > 0 {
			r.current.Store(total * uint64(time.Second) / uint64(period))
		}
		r.nextByteCount.Store(0)
		r.changing.Store(false)
	}
}

// tunnelSessionDevice implements wireguard/tun.Device for a single active Wintun
// session while leaving the parent *wintun.Adapter open when Close() ends the session.
type tunnelSessionDevice struct {
	name      string
	mtu       int
	luid      uint64
	session   wintun.Session
	readWait  windows.Handle
	events    chan tun.Event
	rate      sessionRateTracker
	running   sync.WaitGroup
	closeOnce sync.Once
	closed    atomic.Bool
}

func (d *tunnelSessionDevice) File() *os.File        { return nil }
func (d *tunnelSessionDevice) MTU() (int, error)     { return d.mtu, nil }
func (d *tunnelSessionDevice) Name() (string, error) { return d.name, nil }
func (d *tunnelSessionDevice) Events() <-chan tun.Event { return d.events }
func (d *tunnelSessionDevice) BatchSize() int        { return tunBatchSize }
func (d *tunnelSessionDevice) LUID() uint64          { return d.luid }

func (d *tunnelSessionDevice) Close() error {
	d.closeOnce.Do(func() {
		d.closed.Store(true)
		if d.readWait != 0 {
			_ = windows.SetEvent(d.readWait)
		}
		d.running.Wait()
		d.session.End()
		close(d.events)
	})
	return nil
}

func (d *tunnelSessionDevice) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	d.running.Add(1)
	defer d.running.Done()

retry:
	if d.closed.Load() {
		return 0, os.ErrClosed
	}
	startNs := time.Now().UnixNano()
	shouldSpin := d.rate.current.Load() >= tunSpinRateBytes && (startNs-d.rate.nextStartTime.Load()) <= tunBurstRateNs*2
	for {
		if d.closed.Load() {
			return 0, os.ErrClosed
		}
		packet, err := d.session.ReceivePacket()
		switch err {
		case nil:
			n := copy(bufs[0][offset:], packet)
			sizes[0] = n
			d.session.ReleaseReceivePacket(packet)
			total := uint64(n)
			count := 1
			// Drain any further packets already queued in the ring without blocking,
			// so one wake-up moves a whole burst instead of a single packet.
			for count < len(bufs) {
				next, nerr := d.session.ReceivePacket()
				if nerr != nil {
					break
				}
				m := copy(bufs[count][offset:], next)
				sizes[count] = m
				d.session.ReleaseReceivePacket(next)
				total += uint64(m)
				count++
			}
			d.rate.update(total)
			return count, nil
		case windows.ERROR_NO_MORE_ITEMS:
			if !shouldSpin || (time.Now().UnixNano()-startNs) >= tunSpinDurationNs {
				_, _ = windows.WaitForSingleObject(d.readWait, windows.INFINITE)
				goto retry
			}
			runtime.Gosched()
			continue
		case windows.ERROR_HANDLE_EOF:
			return 0, os.ErrClosed
		case windows.ERROR_INVALID_DATA:
			return 0, errors.New("Send ring corrupt")
		default:
			return 0, fmt.Errorf("Read failed: %w", err)
		}
	}
}

func (d *tunnelSessionDevice) Write(bufs [][]byte, offset int) (int, error) {
	d.running.Add(1)
	defer d.running.Done()
	if d.closed.Load() {
		return 0, os.ErrClosed
	}

	for i, buf := range bufs {
		packetSize := len(buf) - offset
		if packetSize <= 0 {
			continue
		}
		d.rate.update(uint64(packetSize))

		packet, err := d.session.AllocateSendPacket(packetSize)
		switch err {
		case nil:
			copy(packet, buf[offset:])
			d.session.SendPacket(packet)
		case windows.ERROR_HANDLE_EOF:
			return i, os.ErrClosed
		case windows.ERROR_BUFFER_OVERFLOW:
			continue
		default:
			return i, fmt.Errorf("Write failed: %w", err)
		}
	}
	return len(bufs), nil
}
