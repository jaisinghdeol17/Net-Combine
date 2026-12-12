//go:build uipreview

// Renders the real UI layout code to PNG files with sample data, for visual review.
// Not part of the normal build or test run. Usage:
//
//	go test -tags uipreview -run TestRenderPreviews ./internal/ui -args -out=<dir>
package ui

import (
	"flag"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"netcombine/internal/logo"
	"netcombine/internal/model"

	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
)

var previewOut = flag.String("out", "", "directory to write preview PNGs into")

func sampleAdapters(running bool) []model.AdapterState {
	ads := []model.AdapterState{
		{
			Info:   model.AdapterInfo{IfIndex: 7, Name: "Ethernet", Description: "Realtek PCIe 2.5GbE Family Controller", Kind: model.KindEthernet, IPv4: "192.168.1.24", Gateway: "192.168.1.1", Up: true, LinkMbps: 1000},
			Config: model.AdapterConfig{Enabled: true}, Healthy: true, LatencyMs: 9,
		},
		{
			Info:   model.AdapterInfo{IfIndex: 12, Name: "Wi-Fi", Description: "Intel(R) Wi-Fi 6E AX211 160MHz", Kind: model.KindWiFi, IPv4: "192.168.0.31", Gateway: "192.168.0.1", Up: true, LinkMbps: 866},
			Config: model.AdapterConfig{Enabled: true}, Healthy: true, LatencyMs: 23,
		},
		{
			Info:   model.AdapterInfo{IfIndex: 19, Name: "Phone USB", Description: "Remote NDIS based Internet Sharing Device", Kind: model.KindCellular, IPv4: "10.31.4.2", Gateway: "10.31.4.1", Up: true},
			Config: model.AdapterConfig{Enabled: false}, Healthy: false, LatencyMs: -1,
		},
	}
	if running {
		ads[0].RxMbps, ads[0].TxMbps, ads[0].ActiveConns, ads[0].EffectiveShare = 182.4, 21.7, 38, 61
		ads[1].RxMbps, ads[1].TxMbps, ads[1].ActiveConns, ads[1].EffectiveShare = 117.9, 12.3, 24, 39
		ads[0].RxBytes, ads[0].TxBytes = 3_400_000_000, 210_000_000
		ads[1].RxBytes, ads[1].TxBytes = 2_100_000_000, 120_000_000
	}
	return ads
}

func sampleStatus(kind string) model.EngineStatus {
	st := model.EngineStatus{Elevated: true, Mode: model.ModeAuto, ActiveInterfaces: 2}
	switch kind {
	case "noadmin":
		st.Elevated = false
		st.Adapters = sampleAdapters(false)
	case "idle":
		st.Adapters = sampleAdapters(false)
	case "starting":
		st.Starting = true
		st.PreflightStage = "Checking internet reachability & latency..."
		st.Adapters = sampleAdapters(false)
	case "error":
		st.Adapters = sampleAdapters(false)
		st.LastError = "no enabled healthy internet adapters available"
	case "running", "running-equal":
		st.Running = true
		st.UptimeSec = 1520
		st.Adapters = sampleAdapters(true)
		st.TotalRxMbps, st.TotalTxMbps = 300.3, 34.0
		st.ActiveConns = 62
		st.TopApps = []model.AppUsageState{
			{Name: "Chrome", RxMbps: 164.2, TxMbps: 6.1, AdapterShares: []model.AppAdapterShare{{IfIndex: 7, Kind: model.KindEthernet, Percent: 58}, {IfIndex: 12, Kind: model.KindWiFi, Percent: 42}}},
			{Name: "Steam", RxMbps: 121.5, TxMbps: 1.2, AdapterShares: []model.AppAdapterShare{{IfIndex: 7, Kind: model.KindEthernet, Percent: 66}, {IfIndex: 12, Kind: model.KindWiFi, Percent: 34}}},
			{Name: "Discord", RxMbps: 2.4, TxMbps: 1.9, AdapterShares: []model.AppAdapterShare{{IfIndex: 12, Kind: model.KindWiFi, Percent: 100}}},
		}
		if kind == "running-equal" {
			st.Mode = model.ModeEqual
		}
	}
	return st
}

func TestRenderPreviews(t *testing.T) {
	if *previewOut == "" {
		t.Skip("no -out directory")
	}
	if err := os.MkdirAll(*previewOut, 0o755); err != nil {
		t.Fatal(err)
	}
	const scale = 1.5
	size := image.Pt(int(1080*scale), int(582*scale))

	for _, kind := range []string{"noadmin", "idle", "starting", "error", "running", "running-equal", "update-checking", "update-downloading", "update-failed"} {
		win, err := headless.NewWindow(size.X, size.Y)
		if err != nil {
			t.Fatalf("headless window: %v", err)
		}
		a := &App{
			th:         newDarkTheme(),
			adapters:   make(map[uint32]*adapterWidgets),
			icons:      make(map[string]paint.ImageOp),
			noIcon:     make(map[string]bool),
			logoOp:     paint.NewImageOp(logo.Render(96)),
			anim:       newAnimator(),
			toggleWant: make(map[uint32]model.AdapterConfig),
			status:     sampleStatus(kind),
		}
		a.peakRxMbps, a.peakTxMbps = a.status.TotalRxMbps*1.18, a.status.TotalTxMbps*1.3
		a.lastShowDash = a.status.Running
		switch kind {
		case "update-checking":
			a.upd.phase = updChecking
		case "update-downloading":
			a.upd.phase, a.upd.version, a.upd.progress = updDownloading, "1.0.1", 0.62
		case "update-failed":
			a.upd.phase, a.upd.version, a.upd.err = updFailed, "1.0.1", "downloaded file failed its SHA-256 check"
		}
		start := time.Unix(1_700_000_000, 0)
		a.animStart = start

		var ops op.Ops
		// Render a few frames so eased values settle, at a fixed animation phase.
		for f := 0; f < 3; f++ {
			ops.Reset()
			gtx := layout.Context{
				Ops:         &ops,
				Now:         start.Add(time.Duration(1200+f) * time.Millisecond),
				Metric:      unit.Metric{PxPerDp: scale, PxPerSp: scale},
				Constraints: layout.Exact(size),
			}
			a.layout(gtx)
		}
		if err := win.Frame(&ops); err != nil {
			t.Fatalf("frame: %v", err)
		}
		img := image.NewRGBA(image.Rectangle{Max: size})
		if err := win.Screenshot(img); err != nil {
			t.Fatalf("screenshot: %v", err)
		}
		win.Release()

		f, err := os.Create(filepath.Join(*previewOut, kind+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
}

func TestRenderSetupPreviews(t *testing.T) {
	if *previewOut == "" {
		t.Skip("no -out directory")
	}
	if err := os.MkdirAll(*previewOut, 0o755); err != nil {
		t.Fatal(err)
	}
	const scale = 1.5
	size := image.Pt(int(540*scale), int(408*scale))
	cases := []struct {
		name     string
		uninst   bool
		phase    setupPhase
		progress float64
		step     string
		errTxt   string
	}{
		{"setup-ready", false, phaseReady, 0, "Ready to install", ""},
		{"setup-working", false, phaseWorking, 0.45, "Installing NetCombine.exe...", ""},
		{"setup-done", false, phaseDone, 1, "Installation complete", ""},
		{"setup-error", false, phaseError, 0.25, "Preparing installation directory...", `create install directory C:\Program Files\NetCombine: Access is denied.`},
		{"uninstall-ready", true, phaseReady, 0, "Ready to uninstall", ""},
	}
	for _, c := range cases {
		win, err := headless.NewWindow(size.X, size.Y)
		if err != nil {
			t.Fatalf("headless window: %v", err)
		}
		s := &setupApp{
			th:           newDarkTheme(),
			logoOp:       paint.NewImageOp(logo.Render(128)),
			isUninst:     c.uninst,
			installDir:   `C:\Program Files\NetCombine`,
			chkDesktop:   widget.Bool{Value: true},
			chkStartMenu: widget.Bool{Value: true},
			chkLaunch:    widget.Bool{Value: true},
			phase:        c.phase,
			progress:     c.progress,
			stepText:     c.step,
			errText:      c.errTxt,
		}
		var ops op.Ops
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Unix(1_700_000_000, 0),
			Metric:      unit.Metric{PxPerDp: scale, PxPerSp: scale},
			Constraints: layout.Exact(size),
		}
		s.layout(gtx)
		if err := win.Frame(&ops); err != nil {
			t.Fatalf("frame: %v", err)
		}
		img := image.NewRGBA(image.Rectangle{Max: size})
		if err := win.Screenshot(img); err != nil {
			t.Fatalf("screenshot: %v", err)
		}
		win.Release()
		f, err := os.Create(filepath.Join(*previewOut, c.name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		_ = png.Encode(f, img)
		_ = f.Close()
	}
}
