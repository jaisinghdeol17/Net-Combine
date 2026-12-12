package netwin

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

var (
	systemDirOnce sync.Once
	systemDir     string
)

// SystemDir returns the Windows System32 directory (for example C:\Windows\System32).
func SystemDir() string {
	systemDirOnce.Do(func() {
		if dir, err := windows.GetSystemDirectory(); err == nil && dir != "" {
			systemDir = dir
			return
		}
		root := os.Getenv("SystemRoot")
		if root == "" {
			root = `C:\Windows`
		}
		systemDir = filepath.Join(root, "System32")
	})
	return systemDir
}

// SystemTool returns the full path of a built-in Windows tool in System32 (netsh, route,
// taskkill, cmd, ...). Resolving it directly means NetCombine still works when a user's PATH
// is broken or shadowed by another program's tools. It falls back to the bare name if the
// file is missing, so the normal PATH lookup still gets a chance.
func SystemTool(name string) string {
	if !strings.HasSuffix(strings.ToLower(name), ".exe") {
		name += ".exe"
	}
	full := filepath.Join(SystemDir(), name)
	if _, err := os.Stat(full); err == nil {
		return full
	}
	return name
}

// PowerShellPath returns the full path of the built-in Windows PowerShell 5.1.
func PowerShellPath() string {
	full := filepath.Join(SystemDir(), "WindowsPowerShell", "v1.0", "powershell.exe")
	if _, err := os.Stat(full); err == nil {
		return full
	}
	return "powershell.exe"
}
