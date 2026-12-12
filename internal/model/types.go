package model

import "time"

// BalancerMode describes the scheduling mode (fully automatic by default).
type BalancerMode string

const (
	ModeAuto     BalancerMode = "auto"
	ModeEqual    BalancerMode = "equal"
)

// AdapterKind classifies a Windows network interface.
type AdapterKind string

const (
	KindEthernet AdapterKind = "ethernet"
	KindWiFi     AdapterKind = "wifi"
	KindCellular AdapterKind = "cellular"
	KindOther    AdapterKind = "other"
)

// AdapterInfo describes a physical or tethered Windows network adapter discovered by the OS.
type AdapterInfo struct {
	IfIndex     uint32      `json:"ifIndex"`
	LUID        uint64      `json:"luid"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Kind        AdapterKind `json:"kind"`
	IPv4        string      `json:"ipv4"`
	PrefixLen   uint8       `json:"prefixLen"`
	Gateway     string      `json:"gateway"`
	DNSServers  []string    `json:"dnsServers"`
	LinkMbps    uint64      `json:"linkMbps"`
	Up          bool        `json:"up"`
}

// AdapterConfig holds user-configurable settings for an adapter.
type AdapterConfig struct {
	Enabled bool `json:"enabled"`
}

// AdapterState combines discovery info, user config, health, and live telemetry.
type AdapterState struct {
	Info           AdapterInfo   `json:"info"`
	Config         AdapterConfig `json:"config"`
	Healthy        bool          `json:"healthy"`
	LatencyMs      int64         `json:"latencyMs"`
	EstimatedMbps  float64       `json:"estimatedMbps"`
	RxMbps         float64       `json:"rxMbps"`
	TxMbps         float64       `json:"txMbps"`
	RxBytes        uint64        `json:"rxBytes"`
	TxBytes        uint64        `json:"txBytes"`
	ActiveConns    int64         `json:"activeConns"`
	TotalConns     uint64        `json:"totalConns"`
	FailedConns    uint64        `json:"failedConns"`
	EffectiveShare float64       `json:"effectiveShare"` // 0..100 estimated traffic share
	LastError      string        `json:"lastError,omitempty"`
}

// AppConfig is the persisted/runtime configuration of NetCombine.
type AppConfig struct {
	Mode       BalancerMode             `json:"mode"`
	DNSServers []string                 `json:"dnsServers"`
	Adapters   map[string]AdapterConfig `json:"adapters"` // keyed by adapter Name
}

// LogEntry represents an operational event shown in the UI activity log.
type LogEntry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"` // info, warn, error
	Message string    `json:"message"`
}

// AppAdapterShare holds one adapter's share of an application's traffic.
type AppAdapterShare struct {
	IfIndex uint32      `json:"ifIndex"`
	Name    string      `json:"name"`
	Kind    AdapterKind `json:"kind"`
	Percent float64     `json:"percent"`
}

// AppUsageState holds real-time network bandwidth and per-adapter share for a Windows application.
type AppUsageState struct {
	Name          string            `json:"name"`
	ExePath       string            `json:"exePath,omitempty"`
	RxMbps        float64           `json:"rxMbps"`
	TxMbps        float64           `json:"txMbps"`
	RxBytes       uint64            `json:"rxBytes"`
	TxBytes       uint64            `json:"txBytes"`
	ActiveConns   int64             `json:"activeConns"`
	Share         float64           `json:"share"`
	AdapterShares []AppAdapterShare `json:"adapterShares,omitempty"`
}

// EngineStatus is the complete snapshot returned to the desktop UI.
type EngineStatus struct {
	Running          bool           `json:"running"`
	Starting         bool           `json:"starting"`
	PreflightStage   string         `json:"preflightStage,omitempty"`
	Elevated         bool           `json:"elevated"`
	WintunReady      bool           `json:"wintunReady"`
	LastError        string         `json:"lastError,omitempty"`
	UptimeSec        int64          `json:"uptimeSec"`
	Mode             BalancerMode   `json:"mode"`
	BestDNS          []string       `json:"bestDns"`
	TotalRxMbps      float64        `json:"totalRxMbps"`
	TotalTxMbps      float64        `json:"totalTxMbps"`
	TotalRxBytes     uint64         `json:"totalRxBytes"`
	TotalTxBytes     uint64         `json:"totalTxBytes"`
	ActiveConns      int64          `json:"activeConns"`
	Adapters         []AdapterState  `json:"adapters"`
	ActiveInterfaces int             `json:"activeInterfaces"`
	TopApps          []AppUsageState `json:"topApps"`
	Logs             []LogEntry      `json:"logs"`
}
