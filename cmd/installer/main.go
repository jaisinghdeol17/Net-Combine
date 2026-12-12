package main

import (
	_ "embed"
	"flag"
	"fmt"
	"os"

	"netcombine/internal/installer"
	"netcombine/internal/ui"

	"gioui.org/app"
)

//go:embed payload/NetCombine.exe.gz
var netCombinePayloadGzip []byte

func main() {
	uninstallMode := flag.Bool("uninstall", false, "Uninstall NetCombine cleanly")
	quiet := flag.Bool("quiet", false, "Run silently without GUI")
	dir := flag.String("dir", installer.DefaultInstallDir(), "Target installation folder")
	flag.Parse()

	if *quiet {
		var err error
		if *uninstallMode {
			err = installer.Uninstall(installer.UninstallOptions{InstallDir: *dir})
		} else {
			err = installer.Install(installer.Options{
				InstallDir:            *dir,
				CreateDesktopShortcut: true,
				CreateStartMenu:       true,
				PayloadGzip:           netCombinePayloadGzip,
			})
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Setup error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	go func() {
		var err error
		if *uninstallMode {
			err = ui.RunUninstaller(*dir)
		} else {
			err = ui.RunInstaller(netCombinePayloadGzip, *dir)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Setup UI error: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}()

	app.Main()
}
