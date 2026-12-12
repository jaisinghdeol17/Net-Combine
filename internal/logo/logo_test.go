package logo

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestRenderAndEncodeIconDIB(t *testing.T) {
	im := Render(32)
	if im.Bounds().Dx() != 32 || im.Bounds().Dy() != 32 {
		t.Fatalf("unexpected dimensions: %v", im.Bounds())
	}
	if corner := im.NRGBAAt(0, 0); corner.A != 0 {
		t.Fatalf("expected transparent rounded corner, got alpha=%d", corner.A)
	}
	center := im.NRGBAAt(16, 16)
	if center.A == 0 {
		t.Fatalf("expected opaque core pixel at center")
	}

	dib := EncodeIconDIB(im)
	// Expected: 40 byte header + 32*32*4 XOR + 32*(32/8) AND = 40 + 4096 + 128 = 4264 bytes
	if len(dib) != 4264 {
		t.Fatalf("unexpected DIB byte length: got %d, want 4264", len(dib))
	}
	if w := int32(binary.LittleEndian.Uint32(dib[4:8])); w != 32 {
		t.Fatalf("unexpected DIB width %d", w)
	}
	if h := int32(binary.LittleEndian.Uint32(dib[8:12])); h != 64 {
		t.Fatalf("unexpected DIB height %d (want 2*h)", h)
	}
}

func TestWriteRsrcSysoValidCOFF(t *testing.T) {
	out := filepath.Join(t.TempDir(), "test.syso")
	if err := WriteRsrcSyso(out, "1.2.3"); err != nil {
		t.Fatalf("WriteRsrcSyso failed: %v", err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 60 {
		t.Fatalf("syso too small: %d bytes", len(b))
	}
	if machine := binary.LittleEndian.Uint16(b[0:2]); machine != 0x8664 {
		t.Fatalf("unexpected COFF machine: 0x%x", machine)
	}
	if secName := string(b[20:25]); secName != ".rsrc" {
		t.Fatalf("expected .rsrc section, got %q", secName)
	}
	if !bytes.Contains(b, []byte(`level="requireAdministrator"`)) || !bytes.Contains(b, []byte(`name="NetCombine"`)) {
		t.Fatalf("expected NetCombine requireAdministrator manifest inside app .rsrc")
	}

	instOut := filepath.Join(t.TempDir(), "installer.syso")
	if err := WriteInstallerRsrcSyso(instOut, "1.2.3"); err != nil {
		t.Fatalf("WriteInstallerRsrcSyso failed: %v", err)
	}
	ib, err := os.ReadFile(instOut)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(ib, []byte("requireAdministrator")) {
		t.Fatalf("expected requireAdministrator manifest inside installer .rsrc")
	}
}

func TestRsrcSysoPerArchitecture(t *testing.T) {
	for arch, machine := range map[string]uint16{"amd64": 0x8664, "arm64": 0xAA64} {
		out := filepath.Join(t.TempDir(), arch+".syso")
		if err := WriteRsrcSysoArch(out, arch, "1.2.3"); err != nil {
			t.Fatalf("%s: %v", arch, err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if got := binary.LittleEndian.Uint16(b[0:2]); got != machine {
			t.Fatalf("%s: COFF machine 0x%x, want 0x%x", arch, got, machine)
		}
		if !bytes.Contains(b, []byte(`processorArchitecture="`+arch+`"`)) {
			t.Fatalf("%s: manifest lacks processorArchitecture=%q", arch, arch)
		}
	}
	if err := WriteRsrcSysoArch(filepath.Join(t.TempDir(), "x.syso"), "386", "1.2.3"); err == nil {
		t.Fatal("expected an error for an unsupported architecture")
	}
}
