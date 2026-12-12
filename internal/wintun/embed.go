package wintun

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
)

//go:embed bin/wintun.dll
var embeddedDLL []byte

// expectedSHA256 matches the official WireGuard LLC signed wintun.dll v0.14.1 (amd64).
const expectedSHA256 = "e5da8447dc2c320edc0fc52fa01885c103de8c118481f683643cacc3220dafce"

var (
	initOnce sync.Once
	initErr  error
	dllPath  string
)

// EnsureLoaded extracts the embedded signed wintun.dll if missing/corrupt, verifies its SHA-256,
// and preloads it into the process so wireguard-go's Wintun loader finds it immediately.
func EnsureLoaded() (string, error) {
	initOnce.Do(func() {
		sum := sha256.Sum256(embeddedDLL)
		actual := hex.EncodeToString(sum[:])
		if actual != expectedSHA256 {
			initErr = fmt.Errorf("embedded wintun.dll checksum mismatch: got %s", actual)
			return
		}

		// Prefer placing wintun.dll next to the executable so standard DLL search finds it too.
		var candidates []string
		if exe, err := os.Executable(); err == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(exe), "wintun.dll"))
		}
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			candidates = append(candidates, filepath.Join(localAppData, "NetCombine", "wintun.dll"))
		}
		candidates = append(candidates, filepath.Join(os.TempDir(), "NetCombine", "wintun.dll"))

		var chosen string
		for _, path := range candidates {
			if err := writeVerifiedDLL(path); err == nil {
				chosen = path
				break
			}
		}
		if chosen == "" {
			initErr = fmt.Errorf("failed to write wintun.dll to any writable directory")
			return
		}

		if _, err := windows.LoadLibraryEx(chosen, 0, windows.LOAD_WITH_ALTERED_SEARCH_PATH); err != nil {
			initErr = fmt.Errorf("failed to load wintun.dll (%s): %w", chosen, err)
			return
		}
		dllPath = chosen
	})
	return dllPath, initErr
}

// InstallTo writes the embedded, checksum-verified wintun.dll into dir (used by Setup so a
// fresh install is complete before the first launch).
func InstallTo(dir string) error {
	sum := sha256.Sum256(embeddedDLL)
	if hex.EncodeToString(sum[:]) != expectedSHA256 {
		return fmt.Errorf("embedded wintun.dll checksum mismatch")
	}
	path := filepath.Join(dir, "wintun.dll")
	if err := writeVerifiedDLL(path); err != nil {
		return err
	}
	written, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if got := sha256.Sum256(written); hex.EncodeToString(got[:]) != expectedSHA256 {
		return fmt.Errorf("wintun.dll verification failed after writing %s", path)
	}
	return nil
}

func writeVerifiedDLL(path string) error {
	if existing, err := os.ReadFile(path); err == nil {
		sum := sha256.Sum256(existing)
		if hex.EncodeToString(sum[:]) == expectedSHA256 {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, embeddedDLL, 0o644)
}
