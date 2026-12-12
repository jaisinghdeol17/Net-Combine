package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime/pprof"
	"sync"
	"syscall"

	"netcombine/internal/engine"
	"netcombine/internal/netwin"
	"netcombine/internal/ui"

	"gioui.org/app"
)

func main() {
	headless := flag.Bool("headless", false, "Run without desktop window in terminal mode")
	cpuProfile := flag.String("cpuprofile", "", "Write a CPU profile to this file until NetCombine exits (for performance tuning and PGO builds)")
	flag.Parse()

	stopProfile := startCPUProfile(*cpuProfile)
	exit := func(code int) {
		stopProfile()
		os.Exit(code)
	}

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
