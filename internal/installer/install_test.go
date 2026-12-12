package installer

import (
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"netcombine/internal/netwin"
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
	if fi, err := os.Stat(filepath.Join(dir, "wintun.dll")); err != nil || fi.Size() < 100*1024 {
		t.Fatalf("expected verified wintun.dll to be installed: %v", err)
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
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected install folder to be removed, stat err = %v", err)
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

// The delayed cleanup runs through cmd.exe, whose quoting differs from Go's argument escaping.
// Run the real command line against a folder with spaces and make sure it is removed.
func TestSelfCleanupCmdLineRemovesFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Net Combine Test")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Uninstall.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmdExe := netwin.SystemTool("cmd")
	cmd := exec.Command(cmdExe)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CmdLine: selfCleanupCmdLine(cmdExe, netwin.SystemTool("ping"), dir)}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cleanup command failed: %v: %s", err, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected %q to be removed, stat err = %v", dir, err)
	}
}

func TestSystemToolsResolveToSystem32(t *testing.T) {
	for _, name := range []string{"netsh", "route", "taskkill", "cmd", "ping"} {
		p := netwin.SystemTool(name)
		if !filepath.IsAbs(p) {
			t.Errorf("%s resolved to %q, want an absolute System32 path", name, p)
		}
	}
	if p := netwin.PowerShellPath(); !filepath.IsAbs(p) {
		t.Errorf("powershell resolved to %q, want an absolute path", p)
	}
}
