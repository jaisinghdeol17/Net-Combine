package main

import (
	"fmt"
	"os"

	"netcombine/internal/logo"
)

func main() {
	const outPath = "cmd/netcombine/resource_windows_amd64.syso"
	if err := logo.WriteRsrcSyso(outPath); err != nil {
		fmt.Fprintf(os.Stderr, "failed to write %s: %v\n", outPath, err)
		os.Exit(1)
	}
	fmt.Println("Generated", outPath)
}
