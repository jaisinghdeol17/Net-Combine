package installer

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallAndUninstallInTempDir(t *testing.T) {
	rawPayload := []byte("MZ-FAKE-NETCOMBINE-EXE-PAYLOAD-FOR-TEST")
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(rawPayload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(t.TempDir(), "NetCombine")
	err := Install(Options{
		InstallDir:            dir,
		CreateDesktopShortcut: false,
		CreateStartMenu:       false,
		PayloadGzip:           gz.Bytes(),
		SkipSystemIntegration: true,
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "NetCombine.exe"))
	if err != nil {
		t.Fatalf("expected NetCombine.exe to exist: %v", err)
	}
	if !bytes.Equal(got, rawPayload) {
		t.Fatalf("extracted payload mismatch: got %q, want %q", got, rawPayload)
	}
	if _, err := os.Stat(filepath.Join(dir, "Uninstall.exe")); err != nil {
		t.Fatalf("expected Uninstall.exe to exist: %v", err)
	}

	if err := Uninstall(UninstallOptions{
		InstallDir:            dir,
		SkipSystemIntegration: true,
	}); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "NetCombine.exe")); !os.IsNotExist(err) {
		t.Fatalf("expected NetCombine.exe to be removed")
	}
}

func TestShortcutRunAsAdminFlag(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "NetCombine.exe")
	if err := os.WriteFile(target, []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	lnk := filepath.Join(tmp, "NetCombine.lnk")
	if err := createShortcut(lnk, target, "", tmp, target, "Test shortcut", true); err != nil {
		t.Fatalf("createShortcut failed: %v", err)
	}
	b, err := os.ReadFile(lnk)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 0x4C {
		t.Fatalf("unexpected .lnk length: %d", len(b))
	}
	if (b[0x15] & 0x20) == 0 {
		t.Fatalf("expected SLDF_RUNAS_USER (0x20 at byte 0x15) to be set, got 0x%02x", b[0x15])
	}
}
