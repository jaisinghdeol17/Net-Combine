package main

import (
	"fmt"
	"os"

	"netcombine/internal/logo"
	"netcombine/internal/version"
)

// Writes the icon + requireAdministrator manifest resources for every supported architecture.
func main() {
	for _, arch := range []string{"amd64", "arm64"} {
		outPath := "cmd/netcombine/resource_windows_" + arch + ".syso"
		if err := logo.WriteRsrcSysoArch(outPath, arch, version.Version); err != nil {
			fmt.Fprintf(os.Stderr, "failed to write %s: %v\n", outPath, err)
			os.Exit(1)
		}
		fmt.Println("Generated", outPath)
	}
}
