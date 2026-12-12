package netwin

import (
	"encoding/binary"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	tcpTableOwnerPIDAll = 5
	udpTableOwnerPID    = 1
)

var (
	iphlpapi                = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
	procGetExtendedUdpTable = iphlpapi.NewProc("GetExtendedUdpTable")
)

type mibTCPRowOwnerPID struct {
	State      uint32
	LocalAddr  uint32
	LocalPort  uint32
	RemoteAddr uint32
	RemotePort uint32
	OwningPID  uint32
}

type mibUDPRowOwnerPID struct {
	LocalAddr uint32
	LocalPort uint32
	OwningPID uint32
}

type pidMeta struct {
	name     string
	exePath  string
	pathAt   time.Time // when exePath was resolved via QueryFullProcessImageName
}

// pidPathTTL bounds how long a resolved PID -> exe path mapping is trusted (guards PID reuse).
const pidPathTTL = 30 * time.Second

// ownerTableTTL is how long a socket-table snapshot answers lookups for ports it already contains.
const ownerTableTTL = 2 * time.Second

// ownerTable is an indexed snapshot of the system TCP or UDP owner table, shared by all
// concurrent flow lookups so a connection burst costs one GetExtended*Table call, not one each.
type ownerTable struct {
	mu     sync.Mutex
	at     time.Time
	exact  map[uint64]uint32 // addr<<16 | port -> pid
	byPort map[uint16]uint32 // port -> pid (wildcard / fallback match)
}

func (t *ownerTable) find(addr uint32, port uint16) (uint32, bool) {
	if pid, ok := t.exact[uint64(addr)<<16|uint64(port)]; ok {
		return pid, true
	}
	pid, ok := t.byPort[port]
	return pid, ok
}

// lookup returns the PID owning addr:port. requested is when the caller's flow was observed;
// any snapshot taken after that instant is fresh enough, so callers queued behind an
// in-progress refresh reuse its result instead of issuing their own syscall.
func (t *ownerTable) lookup(addr uint32, port uint16, requested time.Time, load func() (map[uint64]uint32, map[uint16]uint32)) uint32 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.exact != nil {
		if pid, ok := t.find(addr, port); ok && time.Since(t.at) < ownerTableTTL {
			return pid
		}
		if !t.at.Before(requested) {
			pid, _ := t.find(addr, port)
			return pid
		}
	}
	t.at = time.Now()
	t.exact, t.byPort = load()
	pid, _ := t.find(addr, port)
	return pid
}

func indexOwnerRows(n int, row func(i int) (addr, port, pid uint32)) (map[uint64]uint32, map[uint16]uint32) {
	exact := make(map[uint64]uint32, n)
	byPort := make(map[uint16]uint32, n)
	for i := 0; i < n; i++ {
		addr, rawPort, pid := row(i)
		port := ntohsPort(rawPort)
		exact[uint64(addr)<<16|uint64(port)] = pid
		// Mirror the previous linear-scan fallback: prefer a wildcard (0.0.0.0) binding,
		// otherwise the first row seen on that port.
		if _, seen := byPort[port]; !seen || addr == 0 {
			byPort[port] = pid
		}
	}
	return exact, byPort
}

func loadTCPOwnerIndex() (map[uint64]uint32, map[uint16]uint32) {
	rows := readTCPRows()
	return indexOwnerRows(len(rows), func(i int) (uint32, uint32, uint32) {
		return rows[i].LocalAddr, rows[i].LocalPort, rows[i].OwningPID
	})
}

func loadUDPOwnerIndex() (map[uint64]uint32, map[uint16]uint32) {
	rows := readUDPRows()
	return indexOwnerRows(len(rows), func(i int) (uint32, uint32, uint32) {
		return rows[i].LocalAddr, rows[i].LocalPort, rows[i].OwningPID
	})
}

// IdleAppInfo describes active OS sockets held by a process before tunnel traffic starts.
type IdleAppInfo struct {
	Name    string
	ExePath string
	Conns   int64
}

// SocketOwnerResolver maps active local TCP/UDP endpoints on Windows to application names and paths
// using native iphlpapi.dll and Toolhelp32/Process image APIs (zero external processes).
type SocketOwnerResolver struct {
	mu          sync.RWMutex
	pids        map[uint32]pidMeta
	lastPIDScan time.Time

	tcpOwners ownerTable
	udpOwners ownerTable
}

// NewSocketOwnerResolver creates a cached Windows socket-to-application resolver.
func NewSocketOwnerResolver() *SocketOwnerResolver {
	return &SocketOwnerResolver{
		pids: make(map[uint32]pidMeta),
	}
}

// ResolveSocketApp returns the friendly app name and executable path owning the given
// local IPv4 source IP and port, or ("", "") if unknown.
func (r *SocketOwnerResolver) ResolveSocketApp(isUDP bool, localIP net.IP, localPort uint16) (string, string) {
	ip4 := localIP.To4()
	if ip4 == nil || localPort == 0 {
		return "", ""
	}
	wantAddr := binary.LittleEndian.Uint32(ip4)
	requested := time.Now()

	var pid uint32
	if isUDP {
		pid = r.udpOwners.lookup(wantAddr, localPort, requested, loadUDPOwnerIndex)
	} else {
		pid = r.tcpOwners.lookup(wantAddr, localPort, requested, loadTCPOwnerIndex)
	}
	if pid == 0 {
		return "", ""
	}
	meta := r.processMeta(pid)
	return meta.name, meta.exePath
}

// TopIdleSocketApps returns active TCP socket counts with executable paths grouped by application name.
func (r *SocketOwnerResolver) TopIdleSocketApps() []IdleAppInfo {
	rows := readTCPRows()
	if len(rows) == 0 {
		return nil
	}
	r.refreshPIDNamesIfStale(2 * time.Second)

	byName := make(map[string]*IdleAppInfo)
	for _, row := range rows {
		// MIB_TCP_STATE_ESTAB = 5
		if row.State != 5 || row.OwningPID == 0 || row.OwningPID == 4 {
			continue
		}
		if row.LocalAddr == 0x0100007f { // skip 127.0.0.1
			continue
		}
		meta := r.processMeta(row.OwningPID)
		if meta.name == "" {
			continue
		}
		entry, ok := byName[meta.name]
		if !ok {
			entry = &IdleAppInfo{Name: meta.name, ExePath: meta.exePath}
			byName[meta.name] = entry
		} else if entry.ExePath == "" && meta.exePath != "" {
			entry.ExePath = meta.exePath
		}
		entry.Conns++
	}

	out := make([]IdleAppInfo, 0, len(byName))
	for _, v := range byName {
		out = append(out, *v)
	}
	return out
}

func (r *SocketOwnerResolver) processMeta(pid uint32) pidMeta {
	r.mu.RLock()
	meta, ok := r.pids[pid]
	stale := time.Since(r.lastPIDScan) > 3*time.Second
	r.mu.RUnlock()
	// A resolved image path stays valid for the life of the PID; only re-open the
	// process once the cached path is old enough that the PID could have been reused.
	if ok && meta.exePath != "" && time.Since(meta.pathAt) < pidPathTTL {
		return meta
	}

	if full := querySinglePIDPath(pid); full != "" {
		m := pidMeta{
			name:    formatAppLabel(filepath.Base(full)),
			exePath: full,
			pathAt:  time.Now(),
		}
		r.mu.Lock()
		r.pids[pid] = m
		r.mu.Unlock()
		return m
	}

	if !ok || stale {
		r.refreshPIDNamesIfStale(500 * time.Millisecond)
		r.mu.RLock()
		meta = r.pids[pid]
		r.mu.RUnlock()
	}
	return meta
}

func (r *SocketOwnerResolver) refreshPIDNamesIfStale(minAge time.Duration) {
	r.mu.Lock()
	if time.Since(r.lastPIDScan) < minAge && len(r.pids) > 0 {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()

	snap := snapshotAllPIDNames()
	if len(snap) == 0 {
		return
	}
	r.mu.Lock()
	for pid, name := range snap {
		existing, ok := r.pids[pid]
		if !ok || existing.name == "" {
			r.pids[pid] = pidMeta{name: name, exePath: existing.exePath, pathAt: existing.pathAt}
		}
	}
	for pid := range r.pids {
		if _, alive := snap[pid]; !alive {
			delete(r.pids, pid)
		}
	}
	r.lastPIDScan = time.Now()
	r.mu.Unlock()
}

func ntohsPort(raw uint32) uint16 {
	p := uint16(raw)
	return (p >> 8) | (p << 8)
}

func readTCPRows() []mibTCPRowOwnerPID {
	if procGetExtendedTcpTable.Find() != nil {
		return nil
	}
	var size uint32 = 32 * 1024
	var buf []byte
	for i := 0; i < 4; i++ {
		buf = make([]byte, size)
		ret, _, _ := procGetExtendedTcpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			0, // bOrder = FALSE
			windows.AF_INET,
			tcpTableOwnerPIDAll,
			0,
		)
		if ret == 0 {
			break
		}
		if ret != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil
		}
	}
	if len(buf) < 4 {
		return nil
	}
	count := *(*uint32)(unsafe.Pointer(&buf[0]))
	rowSize := unsafe.Sizeof(mibTCPRowOwnerPID{})
	if int(count) <= 0 || 4+int(count)*int(rowSize) > len(buf) {
		return nil
	}
	rows := unsafe.Slice((*mibTCPRowOwnerPID)(unsafe.Pointer(&buf[4])), count)
	out := make([]mibTCPRowOwnerPID, len(rows))
	copy(out, rows)
	return out
}

func readUDPRows() []mibUDPRowOwnerPID {
	if procGetExtendedUdpTable.Find() != nil {
		return nil
	}
	var size uint32 = 16 * 1024
	var buf []byte
	for i := 0; i < 4; i++ {
		buf = make([]byte, size)
		ret, _, _ := procGetExtendedUdpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			0,
			windows.AF_INET,
			udpTableOwnerPID,
			0,
		)
		if ret == 0 {
			break
		}
		if ret != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil
		}
	}
	if len(buf) < 4 {
		return nil
	}
	count := *(*uint32)(unsafe.Pointer(&buf[0]))
	rowSize := unsafe.Sizeof(mibUDPRowOwnerPID{})
	if int(count) <= 0 || 4+int(count)*int(rowSize) > len(buf) {
		return nil
	}
	rows := unsafe.Slice((*mibUDPRowOwnerPID)(unsafe.Pointer(&buf[4])), count)
	out := make([]mibUDPRowOwnerPID, len(rows))
	copy(out, rows)
	return out
}

func snapshotAllPIDNames() map[uint32]string {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(h, &pe); err != nil {
		return nil
	}
	out := make(map[uint32]string, 128)
	for {
		exe := windows.UTF16ToString(pe.ExeFile[:])
		if exe != "" {
			out[pe.ProcessID] = formatAppLabel(exe)
		}
		if err := windows.Process32Next(h, &pe); err != nil {
			break
		}
	}
	return out
}

func querySinglePIDPath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH*2)
	sz := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &sz); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:sz])
}

func formatAppLabel(exe string) string {
	base := filepath.Base(strings.TrimSpace(exe))
	if base == "" {
		return ""
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	lower := strings.ToLower(stem)
	switch lower {
	case "msedge":
		return "Edge"
	case "idman":
		return "IDM"
	case "language_server_windows_x64", "language_server":
		return "Antigravity"
	case "svchost":
		return "Windows Host"
	}
	if len(stem) > 0 && stem[0] >= 'a' && stem[0] <= 'z' {
		stem = strings.ToUpper(stem[:1]) + stem[1:]
	}
	return stem
}
