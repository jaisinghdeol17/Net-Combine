package logo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Render draws the supersampled NetCombine brand logo at size x size pixels.
func Render(size int) *image.NRGBA {
	return renderBadge(size)
}

func renderBadge(size int) *image.NRGBA {
	if size < 8 {
		size = 8
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	invSS := 1.0 / float64(ss)
	invSamples := 1.0 / float64(ss*ss)
	fSize := float64(size)

	// Squircle geometry (normalized 0..1)
	pad := 0.04
	half := 0.5 - pad
	rad := 0.22

	// Three converging stream curves -> unified output trunk
	samplesTop := sampleCubic(vec2{0.21, 0.28}, vec2{0.35, 0.28}, vec2{0.41, 0.48}, vec2{0.55, 0.50}, 28)
	samplesMid := sampleLine(vec2{0.19, 0.50}, vec2{0.56, 0.50}, 12)
	samplesBot := sampleCubic(vec2{0.21, 0.72}, vec2{0.35, 0.72}, vec2{0.41, 0.52}, vec2{0.55, 0.50}, 28)

	// Output arrow trunk + chevron wings
	trunk := sampleLine(vec2{0.52, 0.50}, vec2{0.79, 0.50}, 12)
	wingTop := sampleLine(vec2{0.65, 0.35}, vec2{0.80, 0.50}, 14)
	wingBot := sampleLine(vec2{0.65, 0.65}, vec2{0.80, 0.50}, 14)

	aa := math.Max(0.012, 1.3/fSize)

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var accR, accG, accB, accA float64
			for sy := 0; sy < ss; sy++ {
				ny := (float64(py) + (float64(sy)+0.5)*invSS) / fSize
				for sx := 0; sx < ss; sx++ {
					nx := (float64(px) + (float64(sx)+0.5)*invSS) / fSize

					// Signed distance to rounded squircle
					sd := sdRoundRect(nx-0.5, ny-0.5, half, half, rad)
					alpha := smoothStep(aa, -aa, sd)
					if alpha <= 0.001 {
						continue
					}

					// Pure pitch-black to obsidian-charcoal gradient + subtle cyan core ambient bloom
					tDiag := clamp01((nx*0.6 + ny*0.8) / 1.25)
					bgR := lerp(18, 6, tDiag)
					bgG := lerp(18, 6, tDiag)
					bgB := lerp(22, 8, tDiag)

					dxCore, dyCore := nx-0.54, ny-0.50
					dCore := math.Sqrt(dxCore*dxCore + dyCore*dyCore)
					glow := math.Exp(-dCore * dCore * 11.0)
					bgR += 14.0 * glow
					bgG += 56.0 * glow
					bgB += 92.0 * glow

					// Crisp glass border rim
					rimDist := math.Abs(sd + 0.016)
					rim := smoothStep(0.018, 0.002, rimDist)
					rimTop := clamp01(1.15 - ny*1.1)
					bgR = lerp(bgR, 140, rim*0.36*rimTop)
					bgG = lerp(bgG, 210, rim*0.42*rimTop)
					bgB = lerp(bgB, 255, rim*0.50*rimTop)

					r, g, b := bgR, bgG, bgB

					// Top stream
					dTop := distPolyline(nx, ny, samplesTop)
					cTop := smoothStep(0.044+aa, 0.044-aa, dTop)
					cTop = math.Max(cTop, smoothStep(0.056+aa, 0.056-aa, math.Hypot(nx-0.21, ny-0.28)))
					r, g, b = mixOver(r, g, b, 56, 189, 248, cTop)

					// Bottom stream
					dBot := distPolyline(nx, ny, samplesBot)
					cBot := smoothStep(0.044+aa, 0.044-aa, dBot)
					cBot = math.Max(cBot, smoothStep(0.056+aa, 0.056-aa, math.Hypot(nx-0.21, ny-0.72)))
					r, g, b = mixOver(r, g, b, 167, 139, 250, cBot)

					// Middle stream
					dMid := distPolyline(nx, ny, samplesMid)
					cMid := smoothStep(0.046+aa, 0.046-aa, dMid)
					cMid = math.Max(cMid, smoothStep(0.056+aa, 0.056-aa, math.Hypot(nx-0.19, ny-0.50)))
					r, g, b = mixOver(r, g, b, 34, 197, 94, cMid)

					// Outer bloom around merged arrow
					dArrow := math.Min(distPolyline(nx, ny, trunk), math.Min(distPolyline(nx, ny, wingTop), distPolyline(nx, ny, wingBot)))
					arrowGlow := smoothStep(0.095, 0.030, dArrow)
					r, g, b = mixOver(r, g, b, 56, 189, 248, arrowGlow*0.50)

					// Unified crisp white output arrow + junction core
					cArrow := smoothStep(0.050+aa, 0.050-aa, dArrow)
					cHub := smoothStep(0.068+aa, 0.068-aa, math.Hypot(nx-0.54, ny-0.50))
					cOut := math.Max(cArrow, cHub)
					wMix := clamp01((nx - 0.50) / 0.30)
					r, g, b = mixOver(r, g, b, lerp(196, 255, wMix), lerp(236, 255, wMix), 255, cOut)

					accR += r * alpha
					accG += g * alpha
					accB += b * alpha
					accA += alpha
				}
			}

			a := accA * invSamples
			if a <= 0.001 {
				continue
			}
			// Unpremultiply RGB for clean image.NRGBA
			fa := accA
			img.SetNRGBA(px, py, color.NRGBA{
				R: clampByte(accR / fa),
				G: clampByte(accG / fa),
				B: clampByte(accB / fa),
				A: clampByte(a * 255.0),
			})
		}
	}
	return img
}

// EncodePNG encodes an NRGBA image as PNG bytes.
func EncodePNG(img *image.NRGBA) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// EncodeIconDIB encodes img into a Windows BITMAPINFOHEADER + BGRA + 1bpp AND mask payload
// suitable for both PE RT_ICON resources and CreateIconFromResourceEx.
func EncodeIconDIB(img *image.NRGBA) []byte {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	xorStride := w * 4
	andRowBytes := ((w + 31) / 32) * 4
	andSize := andRowBytes * h

	var buf bytes.Buffer
	buf.Grow(40 + xorStride*h + andSize)

	// BITMAPINFOHEADER (40 bytes)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(40)) // biSize
	_ = binary.Write(&buf, binary.LittleEndian, int32(w))   // biWidth
	_ = binary.Write(&buf, binary.LittleEndian, int32(h*2)) // biHeight (XOR + AND)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))  // biPlanes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32)) // biBitCount
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // biCompression (BI_RGB)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // biSizeImage
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))   // biXPelsPerMeter
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))   // biYPelsPerMeter
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // biClrUsed
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // biClrImportant

	// Bottom-up BGRA pixel rows
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.WriteByte(c.B)
			buf.WriteByte(c.G)
			buf.WriteByte(c.R)
			buf.WriteByte(c.A)
		}
	}

	// 1bpp AND mask (0 = use alpha channel per pixel)
	buf.Write(make([]byte, andSize))
	return buf.Bytes()
}

// FileInfo is what Windows shows in a file's Properties → Details tab.
type FileInfo struct {
	Version          string // "1.2.3"
	FileDescription  string // e.g. "NetCombine"
	OriginalFilename string // e.g. "NetCombine.exe"
	ProductName      string
	CompanyName      string
	Copyright        string
}

// AppFileInfo and SetupFileInfo describe NetCombine.exe and NetCombine Setup.
func AppFileInfo(version string) FileInfo {
	return FileInfo{version, "NetCombine", "NetCombine.exe", "NetCombine", "jaisinghdeol17", "Copyright (c) 2026 jaisinghdeol17"}
}

func SetupFileInfo(version string) FileInfo {
	return FileInfo{version, "NetCombine Setup", "NetCombine-Setup.exe", "NetCombine", "jaisinghdeol17", "Copyright (c) 2026 jaisinghdeol17"}
}

// WriteRsrcSyso generates a Windows AMD64 COFF .rsrc object file with the app icon
// (16, 32, 48, 256), a requireAdministrator UAC manifest and version information.
// The Wintun adapter and route changes need Administrator rights, so the app always elevates.
func WriteRsrcSyso(outPath, version string) error {
	return WriteRsrcSysoArch(outPath, "amd64", version)
}

// WriteRsrcSysoArch is WriteRsrcSyso for a specific GOARCH ("amd64" or "arm64").
func WriteRsrcSysoArch(outPath, goarch, version string) error {
	return writeRsrcSyso(outPath, adminManifest("NetCombine", "NetCombine", goarch, version), goarch, AppFileInfo(version))
}

// WriteInstallerRsrcSyso generates the same resources for NetCombine Setup.
func WriteInstallerRsrcSyso(outPath, version string) error {
	return WriteInstallerRsrcSysoArch(outPath, "amd64", version)
}

// WriteInstallerRsrcSysoArch is WriteInstallerRsrcSyso for a specific GOARCH ("amd64" or "arm64").
func WriteInstallerRsrcSysoArch(outPath, goarch, version string) error {
	return writeRsrcSyso(outPath, adminManifest("NetCombine.Setup", "NetCombine Setup", goarch, version), goarch, SetupFileInfo(version))
}

func adminManifest(name, description, goarch, version string) string {
	return fmt.Sprintf(adminManifestXML, fourPartVersion(version), goarch, name, description)
}

// parseVersion3 parses "1.2.3" (a "v" prefix and missing parts are allowed).
func parseVersion3(v string) [3]uint16 {
	var out [3]uint16
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	for i, part := range strings.SplitN(v, ".", 3) {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err == nil && n >= 0 && n < 65536 {
			out[i] = uint16(n)
		}
	}
	return out
}

func fourPartVersion(v string) string {
	p := parseVersion3(v)
	return fmt.Sprintf("%d.%d.%d.0", p[0], p[1], p[2])
}

// coffMachine returns the COFF machine type and the ADDR32NB relocation type for goarch.
func coffMachine(goarch string) (machine, addr32nb uint16, err error) {
	switch goarch {
	case "amd64":
		return 0x8664, 0x0003, nil // IMAGE_FILE_MACHINE_AMD64, IMAGE_REL_AMD64_ADDR32NB
	case "arm64":
		return 0xAA64, 0x0002, nil // IMAGE_FILE_MACHINE_ARM64, IMAGE_REL_ARM64_ADDR32NB
	default:
		return 0, 0, fmt.Errorf("unsupported GOARCH %q for Windows resources", goarch)
	}
}

const adminManifestXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity version="%s" processorArchitecture="%s" name="%s" type="win32"/>
  <description>%s</description>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="requireAdministrator" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
</assembly>`

// versionInfoResource builds an RT_VERSION (VS_VERSIONINFO) resource.
func versionInfoResource(fi FileInfo) []byte {
	utf16z := func(s string) []byte {
		var b bytes.Buffer
		for _, r := range utf16.Encode([]rune(s)) {
			_ = binary.Write(&b, binary.LittleEndian, r)
		}
		b.Write([]byte{0, 0})
		return b.Bytes()
	}
	pad4 := func(b *bytes.Buffer) {
		for b.Len()%4 != 0 {
			b.WriteByte(0)
		}
	}
	// node writes one version block: header, key, value and children, each 32-bit aligned.
	node := func(key string, wType uint16, value []byte, valueLen uint16, children ...[]byte) []byte {
		var b bytes.Buffer
		b.Write([]byte{0, 0}) // wLength, patched below
		_ = binary.Write(&b, binary.LittleEndian, valueLen)
		_ = binary.Write(&b, binary.LittleEndian, wType)
		b.Write(utf16z(key))
		pad4(&b)
		b.Write(value)
		for _, c := range children {
			pad4(&b)
			b.Write(c)
		}
		out := b.Bytes()
		binary.LittleEndian.PutUint16(out[0:], uint16(len(out)))
		return out
	}
	str := func(key, val string) []byte {
		v := utf16z(val)
		return node(key, 1, v, uint16(len(v)/2))
	}

	p := parseVersion3(fi.Version)
	ms := uint32(p[0])<<16 | uint32(p[1])
	ls := uint32(p[2]) << 16
	var fixed bytes.Buffer
	for _, v := range []uint32{
		0xFEEF04BD, 0x00010000, // signature, struct version
		ms, ls, ms, ls, // file version, product version
		0x3F, 0, // flags mask, flags
		0x00040004, 1, 0, // VOS_NT_WINDOWS32, VFT_APP, subtype
		0, 0, // file date
	} {
		_ = binary.Write(&fixed, binary.LittleEndian, v)
	}

	four := fourPartVersion(fi.Version)
	table := node("040904B0", 1, nil, 0,
		str("CompanyName", fi.CompanyName),
		str("FileDescription", fi.FileDescription),
		str("FileVersion", four),
		str("InternalName", strings.TrimSuffix(fi.OriginalFilename, ".exe")),
		str("LegalCopyright", fi.Copyright),
		str("OriginalFilename", fi.OriginalFilename),
		str("ProductName", fi.ProductName),
		str("ProductVersion", fi.Version),
	)
	stringInfo := node("StringFileInfo", 1, nil, 0, table)
	translation := []byte{0x09, 0x04, 0xB0, 0x04} // en-US, Unicode (1200)
	varInfo := node("VarFileInfo", 1, nil, 0, node("Translation", 0, translation, 4))
	return node("VS_VERSION_INFO", 0, fixed.Bytes(), uint16(fixed.Len()), stringInfo, varInfo)
}

func writeRsrcSyso(outPath string, manifestXML string, goarch string, fi FileInfo) error {
	machine, relocType, err := coffMachine(goarch)
	if err != nil {
		return err
	}
	sizes := []int{16, 32, 48, 256}
	icons := make([][]byte, 0, len(sizes))
	for _, sz := range sizes {
		im := Render(sz)
		if sz == 256 {
			icons = append(icons, EncodePNG(im))
		} else {
			icons = append(icons, EncodeIconDIB(im))
		}
	}

	// RT_GROUP_ICON payload (GRPICONDIR + n * GRPICONDIRENTRY)
	var grp bytes.Buffer
	_ = binary.Write(&grp, binary.LittleEndian, uint16(0))          // idReserved
	_ = binary.Write(&grp, binary.LittleEndian, uint16(1))          // idType (1 = icon)
	_ = binary.Write(&grp, binary.LittleEndian, uint16(len(icons))) // idCount
	for i, data := range icons {
		dim := byte(sizes[i])
		if sizes[i] >= 256 {
			dim = 0
		}
		grp.Write([]byte{dim, dim, 0, 0})                              // width, height, colours, reserved
		_ = binary.Write(&grp, binary.LittleEndian, uint16(1))         // wPlanes
		_ = binary.Write(&grp, binary.LittleEndian, uint16(32))        // wBitCount
		_ = binary.Write(&grp, binary.LittleEndian, uint32(len(data))) // dwBytesInRes
		_ = binary.Write(&grp, binary.LittleEndian, uint16(i+1))       // nID (RT_ICON ID)
	}

	// Resource types in ascending ID order (required in PE .rsrc directories).
	// Each type holds items with IDs 1..n, one language (en-US) each.
	type resType struct {
		id    uint32
		items [][]byte
	}
	types := []resType{
		{3, icons},                              // RT_ICON
		{14, [][]byte{grp.Bytes()}},             // RT_GROUP_ICON
		{16, [][]byte{versionInfoResource(fi)}}, // RT_VERSION
	}
	if manifestXML != "" {
		types = append(types, resType{24, [][]byte{[]byte(manifestXML)}}) // RT_MANIFEST
	}

	const (
		dirSize   = 16
		entrySize = 8
		dataDesc  = 16
	)
	// Layout: root dir, one dir per type, one language dir per item, data entries, blobs.
	totalLeaves := 0
	for _, t := range types {
		totalLeaves += len(t.items)
	}
	typeDirOff := make([]int, len(types))
	off := dirSize + len(types)*entrySize
	for i, t := range types {
		typeDirOff[i] = off
		off += dirSize + len(t.items)*entrySize
	}
	langDirsOff := off
	dataEntriesOff := langDirsOff + totalLeaves*(dirSize+entrySize)
	blobsOff := dataEntriesOff + totalLeaves*dataDesc

	var rsrc bytes.Buffer
	writeDir := func(idCount int) {
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(idCount))
	}
	writeDirEntry := func(id uint32, subOff int, isDir bool) {
		_ = binary.Write(&rsrc, binary.LittleEndian, id)
		v := uint32(subOff)
		if isDir {
			v |= 0x80000000
		}
		_ = binary.Write(&rsrc, binary.LittleEndian, v)
	}

	// Level 1: root directory
	writeDir(len(types))
	for i, t := range types {
		writeDirEntry(t.id, typeDirOff[i], true)
	}
	// Level 2: one directory per type, entries IDs 1..n
	leaf := 0
	var blobs [][]byte
	for _, t := range types {
		writeDir(len(t.items))
		for j, item := range t.items {
			writeDirEntry(uint32(j+1), langDirsOff+leaf*(dirSize+entrySize), true)
			blobs = append(blobs, item)
			leaf++
		}
	}
	// Level 3: language directories
	for i := 0; i < totalLeaves; i++ {
		writeDir(1)
		writeDirEntry(0x0409, dataEntriesOff+i*dataDesc, false)
	}

	var relocOffsets []uint32
	curBlobOff := blobsOff
	for _, b := range blobs {
		relocOffsets = append(relocOffsets, uint32(rsrc.Len()))
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(curBlobOff)) // OffsetToData (relocated via ADDR32NB)
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(b)))     // Size
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))          // CodePage
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))          // Reserved
		curBlobOff += (len(b) + 3) &^ 3
	}
	for _, b := range blobs {
		rsrc.Write(b)
		for rsrc.Len()%4 != 0 {
			rsrc.WriteByte(0)
		}
	}

	rsrcBytes := rsrc.Bytes()
	const (
		coffHdrSize = 20
		secHdrSize  = 40
	)
	rawDataPtr := uint32(coffHdrSize + secHdrSize)
	relocPtr := rawDataPtr + uint32(len(rsrcBytes))
	symPtr := relocPtr + uint32(len(relocOffsets)*10)

	var out bytes.Buffer
	// COFF header
	_ = binary.Write(&out, binary.LittleEndian, machine)   // Machine: AMD64 or ARM64
	_ = binary.Write(&out, binary.LittleEndian, uint16(1)) // NumberOfSections
	_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // TimeDateStamp
	_ = binary.Write(&out, binary.LittleEndian, symPtr)    // PointerToSymbolTable
	_ = binary.Write(&out, binary.LittleEndian, uint32(1)) // NumberOfSymbols
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // SizeOfOptionalHeader
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // Characteristics

	// Section header (.rsrc)
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))                 // VirtualSize (0 in obj)
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))                 // VirtualAddress
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(rsrcBytes)))    // SizeOfRawData
	_ = binary.Write(&out, binary.LittleEndian, rawDataPtr)                // PointerToRawData
	_ = binary.Write(&out, binary.LittleEndian, relocPtr)                  // PointerToRelocations
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))                 // PointerToLinenumbers
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(relocOffsets))) // NumberOfRelocations
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))                 // NumberOfLinenumbers
	_ = binary.Write(&out, binary.LittleEndian, uint32(0x40000040))        // IMAGE_SCN_CNT_INITIALIZED_DATA | IMAGE_SCN_MEM_READ

	out.Write(rsrcBytes)

	// COFF relocations (ADDR32NB: 3 on AMD64, 2 on ARM64)
	for _, off := range relocOffsets {
		_ = binary.Write(&out, binary.LittleEndian, off)       // VirtualAddress
		_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // SymbolTableIndex (.rsrc)
		_ = binary.Write(&out, binary.LittleEndian, relocType) // Type
	}

	// COFF symbol table: ".rsrc"
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&out, binary.LittleEndian, int16(1))  // SectionNumber
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // Type
	out.WriteByte(3)                                       // StorageClass: IMAGE_SYM_CLASS_STATIC
	out.WriteByte(0)                                       // NumberOfAuxSymbols

	// String table (empty, size = 4)
	_ = binary.Write(&out, binary.LittleEndian, uint32(4))

	return os.WriteFile(outPath, out.Bytes(), 0644)
}

type vec2 struct{ x, y float64 }

func sampleLine(a, b vec2, steps int) []vec2 {
	out := make([]vec2, steps+1)
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		out[i] = vec2{x: lerp(a.x, b.x, t), y: lerp(a.y, b.y, t)}
	}
	return out
}

func sampleCubic(p0, p1, p2, p3 vec2, steps int) []vec2 {
	out := make([]vec2, steps+1)
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u := 1.0 - t
		b0 := u * u * u
		b1 := 3 * u * u * t
		b2 := 3 * u * t * t
		b3 := t * t * t
		out[i] = vec2{
			x: b0*p0.x + b1*p1.x + b2*p2.x + b3*p3.x,
			y: b0*p0.y + b1*p1.y + b2*p2.y + b3*p3.y,
		}
	}
	return out
}

func distPolyline(px, py float64, pts []vec2) float64 {
	best := 1e9
	for i := 0; i < len(pts)-1; i++ {
		ax, ay := pts[i].x, pts[i].y
		bx, by := pts[i+1].x, pts[i+1].y
		abx, aby := bx-ax, by-ay
		apx, apy := px-ax, py-ay
		den := abx*abx + aby*aby
		t := 0.0
		if den > 1e-12 {
			t = clamp01((apx*abx + apy*aby) / den)
		}
		dx := px - (ax + t*abx)
		dy := py - (ay + t*aby)
		d := math.Sqrt(dx*dx + dy*dy)
		if d < best {
			best = d
		}
	}
	return best
}

func sdRoundRect(x, y, bx, by, r float64) float64 {
	qx := math.Abs(x) - bx + r
	qy := math.Abs(y) - by + r
	ox := math.Max(qx, 0)
	oy := math.Max(qy, 0)
	return math.Sqrt(ox*ox+oy*oy) + math.Min(math.Max(qx, qy), 0) - r
}

func smoothStep(e0, e1, x float64) float64 {
	t := clamp01((x - e0) / (e1 - e0))
	return t * t * (3.0 - 2.0*t)
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func mixOver(br, bg, bb, fr, fg, fb, a float64) (float64, float64, float64) {
	if a <= 0 {
		return br, bg, bb
	}
	if a >= 1 {
		return fr, fg, fb
	}
	inv := 1.0 - a
	return br*inv + fr*a, bg*inv + fg*a, bb*inv + fb*a
}
