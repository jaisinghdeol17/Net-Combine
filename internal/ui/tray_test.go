package ui

import (
	"testing"
	"unsafe"
)

func TestTrayStructsLayoutAndTooltips(t *testing.T) {
	if got := unsafe.Sizeof(notifyIconDataW{}); got != 976 {
		t.Fatalf("unexpected notifyIconDataW size: got %d, want 976", got)
	}
	if got := unsafe.Sizeof(winMsg{}); got != 48 {
		t.Fatalf("unexpected winMsg size: got %d, want 48", got)
	}
	if got := unsafe.Sizeof(wndClassExW{}); got != 80 {
		t.Fatalf("unexpected wndClassExW size: got %d, want 80", got)
	}

	if tip := formatTrayTooltip(trayStatusSnapshot{
		Running:     true,
		Elevated:    true,
		ActiveLinks: 2,
		TotalLinks:  2,
	}); tip != "NetCombine — Combining Active (2/2 Links)" {
		t.Fatalf("unexpected running tooltip: %q", tip)
	}

	if tip := formatTrayTooltip(trayStatusSnapshot{
		Elevated:    true,
		ActiveLinks: 1,
	}); tip != "NetCombine — Ready (1 Link)" {
		t.Fatalf("unexpected idle tooltip: %q", tip)
	}
}

func TestTrayControllerCreateAndClose(t *testing.T) {
	tc := newTrayController(trayHooks{
		getStatus: func() trayStatusSnapshot {
			return trayStatusSnapshot{Elevated: true, ActiveLinks: 2, TotalLinks: 2}
		},
	}, trayStatusSnapshot{Elevated: true, ActiveLinks: 2, TotalLinks: 2})
	if tc == nil {
		t.Fatal("expected non-nil trayController")
	}
	tc.SetStatus(trayStatusSnapshot{Running: true, Elevated: true, ActiveLinks: 2, TotalLinks: 2})
	tc.Close()
}
