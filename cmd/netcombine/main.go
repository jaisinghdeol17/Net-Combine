package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sync"
	"syscall"
	"time"

	"netcombine/internal/engine"
	"netcombine/internal/netwin"
	"netcombine/internal/ui"
	"netcombine/internal/version"

	"gioui.org/app"
)

func main() {
	headless := flag.Bool("headless", false, "Run without desktop window in terminal mode")
	startInTray := flag.Bool("tray", false, "Start hidden in the system tray (used by Start with Windows)")
	cpuProfile := flag.String("cpuprofile", "", "Write a CPU profile to this file until NetCombine exits (for performance tuning and PGO builds)")
	flag.Parse()

	setupCrashLog()
	stopProfile := startCPUProfile(*cpuProfile)
	exit := func(code int) {
		stopProfile()
		os.Exit(code)
	}

	ui.StartInTray = *startInTray

	if !*headless {
		inst, primary, err := netwin.AcquireSingleInstance()
		if err == nil && !primary {
			exit(0)
		}

		eng := engine.New()
		defer func() {
			if inst != nil {
				inst.Release()
			}
			eng.Close()
		}()

		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

		go func() {
			if err := ui.RunWithInstance(eng, inst); err != nil {
				fmt.Fprintf(os.Stderr, "UI error: %v\n", err)
			}
			if inst != nil {
				inst.Release()
			}
			eng.Close()
			exit(0)
		}()

		go func() {
			<-sigCh
			if inst != nil {
				inst.Release()
			}
			eng.Close()
			exit(0)
		}()

		app.Main()
		return
	}

	defer stopProfile()
	eng := engine.New()
	defer eng.Close()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	if err := eng.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to start NetCombine: %v\n", err)
		eng.Close()
		exit(1)
	}
	fmt.Println("NetCombine running in headless mode. Press Ctrl+C to stop.")
	<-sigCh
	fmt.Println("Shutting down and restoring Windows routing...")
}

// setupCrashLog makes the Go runtime write the details of any crash (panic or fatal error)
// to %LOCALAPPDATA%\NetCombine\crash.log, so a crash can be diagnosed from a bug report.
func setupCrashLog() {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		return
	}
	dir := filepath.Join(base, "NetCombine")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	p := filepath.Join(dir, "crash.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 1<<20 {
		_ = os.Remove(p)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	// The runtime writes to f only when the process crashes; record which run it belongs to.
	_, _ = fmt.Fprintf(f, "\n=== NetCombine %s (%s/%s) started %s ===\n", version.Version, runtime.GOOS, runtime.GOARCH, time.Now().Format(time.RFC3339))
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	_ = f.Close() // SetCrashOutput keeps its own duplicate of the file
}

// startCPUProfile begins CPU profiling into path (no-op when path is empty) and returns a
// function that flushes and closes the profile. The function is safe to call more than once.
func startCPUProfile(path string) func() {
	if path == "" {
		return func() {}
	}
	f, err := os.Create(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cpuprofile: %v\n", err)
		return func() {}
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		fmt.Fprintf(os.Stderr, "cpuprofile: %v\n", err)
		_ = f.Close()
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			pprof.StopCPUProfile()
			_ = f.Close()
		})
	}
}
