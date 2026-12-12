package main

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"netcombine/internal/logo"
)

func main() {
	srcExe := "NetCombine.exe"
	if len(os.Args) > 1 && os.Args[1] != "" {
		srcExe = os.Args[1]
	}

	const payloadOut = "cmd/installer/payload/NetCombine.exe.gz"
	const sysoOut = "cmd/installer/resource_windows_amd64.syso"

	if err := os.MkdirAll(filepath.Dir(payloadOut), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir failed: %v\n", err)
		os.Exit(1)
	}

	in, err := os.Open(srcExe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open %s failed: %v\n", srcExe, err)
		os.Exit(1)
	}
	defer in.Close()

	out, err := os.Create(payloadOut)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create %s failed: %v\n", payloadOut, err)
		os.Exit(1)
	}
	zw, err := gzip.NewWriterLevel(out, gzip.BestCompression)
	if err != nil {
		_ = out.Close()
		fmt.Fprintf(os.Stderr, "gzip init failed: %v\n", err)
		os.Exit(1)
	}
	if _, err := io.Copy(zw, in); err != nil {
		_ = zw.Close()
		_ = out.Close()
		fmt.Fprintf(os.Stderr, "compress failed: %v\n", err)
		os.Exit(1)
	}
	_ = zw.Close()
	_ = out.Close()

	if err := logo.WriteInstallerRsrcSyso(sysoOut); err != nil {
		fmt.Fprintf(os.Stderr, "write installer syso failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Prepared %s and %s\n", payloadOut, sysoOut)
}
