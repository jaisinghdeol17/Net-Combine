package installer

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"netcombine/internal/netwin"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	AppName      = "NetCombine"
	AppVersion   = "1.0.0"
)

// Options configures application installation.
type Options struct {
	AppName               string
	ExeName               string
	Publisher             string
	Description           string
	InstallDir            string
	CreateDesktopShortcut bool
	CreateStartMenu       bool
	LaunchAfter           bool
	PayloadGzip           []byte
	SkipSystemIntegration bool
	OnProgress            func(progress float64, step string)
}

// UninstallOptions configures application removal.
type UninstallOptions struct {
	AppName               string
	ExeName               string
	InstallDir            string
	SkipSystemIntegration bool
	OnProgress            func(progress float64, step string)
}

// DefaultInstallDirFor returns the standard Program Files directory for appName.
func DefaultInstallDirFor(appName string) string {
	if strings.TrimSpace(appName) == "" {
		appName = AppName
	}
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return filepath.Join(pf, appName)
}

// DefaultInstallDir returns the standard Windows Program Files directory for NetCombine.
func DefaultInstallDir() string {
	return DefaultInstallDirFor(AppName)
}

// Install extracts the target executable, installs Uninstall.exe, creates elevated shortcuts, and registers Apps & Features.
func Install(opts Options) error {
	report := func(p float64, msg string) {
		if opts.OnProgress != nil {
			opts.OnProgress(p, msg)
		}
	}

	appName := strings.TrimSpace(opts.AppName)
	if appName == "" {
		appName = AppName
	}
	exeName := strings.TrimSpace(opts.ExeName)
	if exeName == "" {
		exeName = appName + ".exe"
	}
	publisher := strings.TrimSpace(opts.Publisher)
	if publisher == "" {
		publisher = appName
	}
	desc := strings.TrimSpace(opts.Description)
	if desc == "" {
		desc = "NetCombine — Multi-WAN Internet Combiner"
	}

	dir := strings.TrimSpace(opts.InstallDir)
	if dir == "" {
		dir = DefaultInstallDirFor(appName)
	}
	if len(opts.PayloadGzip) == 0 {
		return fmt.Errorf("missing embedded %s payload", appName)
	}

	report(0.10, "Stopping any running "+appName+" instance...")
	if !opts.SkipSystemIntegration {
		stopRunningProcess(exeName)
		netwin.CleanupStaleTunnelRoutes()
		netwin.CleanupStaleTunnelNLAProfiles()
	}

	report(0.25, "Preparing installation directory...")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create install directory %s: %w", dir, err)
	}

	report(0.45, "Installing "+exeName+"...")
	exePath := filepath.Join(dir, exeName)
	rawExe, err := gunzipBytes(opts.PayloadGzip)
	if err != nil {
		return fmt.Errorf("decompress %s payload: %w", appName, err)
	}
	if err := writeFileAtomically(exePath, rawExe, 0o755); err != nil {
		return fmt.Errorf("write %s: %w", exeName, err)
	}

	report(0.68, "Installing uninstaller...")
	uninstallExePath := filepath.Join(dir, "Uninstall.exe")
	if selfPath, err := os.Executable(); err == nil {
		if selfBytes, rerr := os.ReadFile(selfPath); rerr == nil && !samePath(selfPath, uninstallExePath) {
			_ = writeFileAtomically(uninstallExePath, selfBytes, 0o755)
		}
	}

	if !opts.SkipSystemIntegration {
		if opts.CreateStartMenu {
			report(0.80, "Creating Start Menu shortcuts...")
			smDir := startMenuFolderFor(appName)
			if err := os.MkdirAll(smDir, 0o755); err == nil {
				_ = createShortcut(filepath.Join(smDir, appName+".lnk"), exePath, "", dir, exePath, desc, true)
				if _, err := os.Stat(uninstallExePath); err == nil {
					_ = createShortcut(filepath.Join(smDir, "Uninstall "+appName+".lnk"), uninstallExePath, "--uninstall", dir, exePath, "Uninstall "+appName, true)
				}
			}
		}

		if opts.CreateDesktopShortcut {
			report(0.88, "Creating Desktop shortcut...")
			if desk := desktopFolder(); desk != "" {
				_ = createShortcut(filepath.Join(desk, appName+".lnk"), exePath, "", dir, exePath, desc, true)
			}
		}

		report(0.95, "Registering in Windows Apps & Features...")
		sizeKB := uint32((len(rawExe) + 1023) / 1024)
		if err := writeUninstallRegistryFor(appName, publisher, dir, exePath, uninstallExePath, sizeKB); err != nil {
			return fmt.Errorf("register uninstaller: %w", err)
		}
	}

	report(1.0, "Installation complete.")
	return nil
}

// LaunchInstalled starts the installed NetCombine.exe detached from the setup process.
func LaunchInstalled(installDir string) error {
	return LaunchInstalledExe(installDir, "NetCombine.exe")
}

// LaunchInstalledExe starts exeName inside installDir detached from the setup process.
func LaunchInstalledExe(installDir, exeName string) error {
	if installDir == "" {
		installDir = DefaultInstallDir()
	}
	if exeName == "" {
		exeName = "NetCombine.exe"
	}
	exePath := filepath.Join(installDir, exeName)
	cmd := exec.Command(exePath)
	cmd.Dir = installDir
	return cmd.Start()
}

// Uninstall removes installed binaries, shortcuts, routes, and Windows Apps & Features entry.
func Uninstall(opts UninstallOptions) error {
	report := func(p float64, msg string) {
		if opts.OnProgress != nil {
			opts.OnProgress(p, msg)
		}
	}

	appName := strings.TrimSpace(opts.AppName)
	if appName == "" {
		appName = AppName
	}
	exeName := strings.TrimSpace(opts.ExeName)
	if exeName == "" {
		exeName = appName + ".exe"
	}
	dir := strings.TrimSpace(opts.InstallDir)
	if dir == "" {
		dir = DefaultInstallDirFor(appName)
	}

	report(0.15, "Stopping running "+appName+" processes...")
	if !opts.SkipSystemIntegration {
		stopRunningProcess(exeName)
		netwin.CleanupStaleTunnelRoutes()
		netwin.CleanupStaleTunnelNLAProfiles()
	}

	report(0.45, "Removing application files...")
	_ = os.Remove(filepath.Join(dir, exeName))

	if !opts.SkipSystemIntegration {
		report(0.65, "Removing Start Menu and Desktop shortcuts...")
		_ = os.RemoveAll(startMenuFolderFor(appName))
		if desk := desktopFolder(); desk != "" {
			_ = os.Remove(filepath.Join(desk, appName+".lnk"))
		}
		if up := os.Getenv("USERPROFILE"); up != "" {
			_ = os.Remove(filepath.Join(up, "Desktop", appName+".lnk"))
		}

		report(0.85, "Unregistering from Windows Apps & Features...")
		_ = registry.DeleteKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\`+appName)
	}

	report(0.95, "Finalizing cleanup...")
	scheduleSelfCleanup(dir, opts.SkipSystemIntegration)

	report(1.0, appName+" uninstalled.")
	return nil
}

func gunzipBytes(src []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

func writeFileAtomically(dst string, data []byte, mode os.FileMode) error {
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	_ = os.Remove(dst)
	return os.Rename(tmp, dst)
}

func samePath(a, b string) bool {
	pa, errA := filepath.Abs(a)
	pb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return strings.EqualFold(a, b)
	}
	return strings.EqualFold(pa, pb)
}

func stopRunningProcess(exeName string) {
	cmd := exec.Command("taskkill", "/IM", exeName, "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	_ = cmd.Run()
	time.Sleep(250 * time.Millisecond)
}

func startMenuFolderFor(appName string) string {
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "Microsoft", "Windows", "Start Menu", "Programs", appName)
}

func desktopFolder() string {
	if pub := os.Getenv("PUBLIC"); pub != "" {
		d := filepath.Join(pub, "Desktop")
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	if up := os.Getenv("USERPROFILE"); up != "" {
		return filepath.Join(up, "Desktop")
	}
	return ""
}

func createShortcut(lnkPath, targetPath, args, workDir, iconPath, desc string, runAsAdmin bool) error {
	esc := func(s string) string {
		return strings.ReplaceAll(s, `'`, `''`)
	}
	script := fmt.Sprintf(
		`$ws = New-Object -ComObject WScript.Shell; `+
			`$s = $ws.CreateShortcut('%s'); `+
			`$s.TargetPath = '%s'; `+
			`$s.Arguments = '%s'; `+
			`$s.WorkingDirectory = '%s'; `+
			`$s.IconLocation = '%s,0'; `+
			`$s.Description = '%s'; `+
			`$s.Save()`,
		esc(lnkPath), esc(targetPath), esc(args), esc(workDir), esc(iconPath), esc(desc),
	)
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	if err := cmd.Run(); err != nil {
		return err
	}
	if runAsAdmin {
		return setShortcutRunAsAdmin(lnkPath)
	}
	return nil
}

// setShortcutRunAsAdmin sets the MS-SHLLINK RunAsUser flag (0x00002000 -> byte 0x15 bit 0x20)
// in a Windows .lnk header so launching the shortcut always elevates as Administrator.
func setShortcutRunAsAdmin(lnkPath string) error {
	b, err := os.ReadFile(lnkPath)
	if err != nil {
		return err
	}
	if len(b) < 0x4C || b[0] != 0x4C {
		return fmt.Errorf("invalid .lnk header in %s", lnkPath)
	}
	b[0x15] |= 0x20
	return os.WriteFile(lnkPath, b, 0o644)
}

func writeUninstallRegistryFor(appName, publisher, installDir, exePath, uninstallExePath string, sizeKB uint32) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\`+appName, registry.SET_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return err
	}
	defer k.Close()

	_ = k.SetStringValue("DisplayName", appName)
	_ = k.SetStringValue("DisplayVersion", AppVersion)
	_ = k.SetStringValue("Publisher", publisher)
	_ = k.SetStringValue("DisplayIcon", exePath+",0")
	_ = k.SetStringValue("InstallLocation", installDir)
	_ = k.SetStringValue("UninstallString", fmt.Sprintf(`"%s" --uninstall`, uninstallExePath))
	_ = k.SetStringValue("QuietUninstallString", fmt.Sprintf(`"%s" --uninstall --quiet`, uninstallExePath))
	_ = k.SetDWordValue("EstimatedSize", sizeKB)
	_ = k.SetDWordValue("NoModify", 1)
	_ = k.SetDWordValue("NoRepair", 1)
	return nil
}

func scheduleSelfCleanup(dir string, skipCmd bool) {
	if skipCmd {
		_ = os.Remove(filepath.Join(dir, "Uninstall.exe"))
		_ = os.Remove(dir)
		return
	}
	selfPath, err := os.Executable()
	if err == nil {
		inTargetDir := strings.HasPrefix(strings.ToLower(selfPath), strings.ToLower(dir)+string(filepath.Separator))
		if !inTargetDir {
			_ = os.Remove(filepath.Join(dir, "Uninstall.exe"))
			_ = os.Remove(dir)
			return
		}
	}
	// Spawn delayed hidden cmd to remove Uninstall.exe and empty folder once process exits.
	cmd := exec.Command("cmd.exe", "/C", fmt.Sprintf(`ping 127.0.0.1 -n 3 > nul & rmdir /S /Q "%s"`, dir))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	_ = cmd.Start()
}
