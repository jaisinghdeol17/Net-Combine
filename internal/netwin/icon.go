package netwin

import (
	"image"
	"image/color"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32            = windows.NewLazySystemDLL("shell32.dll")
	user32             = windows.NewLazySystemDLL("user32.dll")
	gdi32              = windows.NewLazySystemDLL("gdi32.dll")
	procExtractIconExW = shell32.NewProc("ExtractIconExW")
	procSHGetFileInfoW = shell32.NewProc("SHGetFileInfoW")
	procDestroyIcon    = user32.NewProc("DestroyIcon")
	procGetIconInfo    = user32.NewProc("GetIconInfo")
	procGetDC          = user32.NewProc("GetDC")
	procReleaseDC      = user32.NewProc("ReleaseDC")
	procGetObjectW     = gdi32.NewProc("GetObjectW")
	procGetDIBits      = gdi32.NewProc("GetDIBits")
	procDeleteObject   = gdi32.NewProc("DeleteObject")
)

const (
	shgfiIcon      = 0x000000100
	shgfiLargeIcon = 0x000000000
)

type shFileInfoW struct {
	HIcon         uintptr
	IIcon         int32
	DwAttributes  uint32
	SzDisplayName [windows.MAX_PATH]uint16
	SzTypeName    [80]uint16
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type bitmapObj struct {
	Type       int32
	Width      int32
	Height     int32
	WidthBytes int32
	Planes     uint16
	BitsPixel  uint16
	Bits       uintptr
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// ExtractExeIcon extracts the primary application icon from an executable path as an NRGBA image.
// Supports classic PE resources, Windows Shell icons, UWP/Store Assets PNGs, and parent app launchers.
func ExtractExeIcon(exePath string) image.Image {
	if exePath == "" {
		return nil
	}
	if img := extractDirectIcon(exePath); img != nil {
		return img
	}
	if img := loadUWPAssetIcon(exePath); img != nil {
		return img
	}
	if img := extractParentAppIcon(exePath); img != nil {
		return img
	}
	return nil
}

func extractDirectIcon(exePath string) image.Image {
	if img := extractViaExtractIconEx(exePath); img != nil {
		return img
	}
	return extractViaSHGetFileInfo(exePath)
}

func extractViaExtractIconEx(exePath string) image.Image {
	if procExtractIconExW.Find() != nil {
		return nil
	}
	p, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return nil
	}
	var large, small uintptr
	ret, _, _ := procExtractIconExW.Call(
		uintptr(unsafe.Pointer(p)),
		0,
		uintptr(unsafe.Pointer(&large)),
		uintptr(unsafe.Pointer(&small)),
		1,
	)
	if ret == 0 || (large == 0 && small == 0) {
		return nil
	}
	hIcon := large
	if hIcon == 0 {
		hIcon = small
	}
	img := hiconToNRGBA(hIcon)
	if large != 0 {
		_, _, _ = procDestroyIcon.Call(large)
	}
	if small != 0 && small != large {
		_, _, _ = procDestroyIcon.Call(small)
	}
	return img
}

func extractViaSHGetFileInfo(exePath string) image.Image {
	if procSHGetFileInfoW.Find() != nil {
		return nil
	}
	p, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return nil
	}
	var info shFileInfoW
	ret, _, _ := procSHGetFileInfoW.Call(
		uintptr(unsafe.Pointer(p)),
		0,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		shgfiIcon|shgfiLargeIcon,
	)
	if ret == 0 || info.HIcon == 0 {
		return nil
	}
	img := hiconToNRGBA(info.HIcon)
	_, _, _ = procDestroyIcon.Call(info.HIcon)
	return img
}

func loadUWPAssetIcon(exePath string) image.Image {
	dir := filepath.Dir(exePath)
	assetsDir := filepath.Join(dir, "Assets")
	entries, err := os.ReadDir(assetsDir)
	if err != nil {
		return nil
	}

	preferred := []string{
		"Square44x44Logo.altform-unplated_targetsize-48.png",
		"Square44x44Logo.altform-unplated_targetsize-32.png",
		"Square44x44Logo.scale-200.png",
		"Square44x44Logo.png",
		"AppIcon.png",
		"StoreLogo.scale-200.png",
		"StoreLogo.png",
		"Square150x150Logo.scale-200.png",
	}
	for _, name := range preferred {
		if img := decodePNGFile(filepath.Join(assetsDir, name)); img != nil {
			return img
		}
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		ln := strings.ToLower(ent.Name())
		if strings.HasSuffix(ln, ".png") && (strings.Contains(ln, "44x44") || strings.Contains(ln, "logo") || strings.Contains(ln, "icon")) && !strings.Contains(ln, "splash") {
			if img := decodePNGFile(filepath.Join(assetsDir, ent.Name())); img != nil {
				return img
			}
		}
	}
	return nil
}

func extractParentAppIcon(exePath string) image.Image {
	dir := filepath.Dir(exePath)
	for depth := 0; depth < 3; depth++ {
		parent := filepath.Dir(dir)
		if parent == "" || parent == dir {
			break
		}
		dir = parent
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		folderLower := strings.ToLower(filepath.Base(dir))
		// Prefer <FolderName>.exe first (e.g. Antigravity\Antigravity.exe, Steam\Steam.exe)
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			ln := strings.ToLower(ent.Name())
			if strings.HasSuffix(ln, ".exe") && strings.TrimSuffix(ln, ".exe") == folderLower {
				if img := extractDirectIcon(filepath.Join(dir, ent.Name())); img != nil {
					return img
				}
			}
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			ln := strings.ToLower(ent.Name())
			if strings.HasSuffix(ln, ".exe") && !strings.Contains(ln, "unins") && !strings.Contains(ln, "update") && !strings.Contains(ln, "crash") {
				if img := extractDirectIcon(filepath.Join(dir, ent.Name())); img != nil {
					return img
				}
			}
		}
	}
	return nil
}

func decodePNGFile(path string) image.Image {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil
	}
	return img
}

func hiconToNRGBA(hIcon uintptr) image.Image {
	if hIcon == 0 {
		return nil
	}
	var ii iconInfo
	ok, _, _ := procGetIconInfo.Call(hIcon, uintptr(unsafe.Pointer(&ii)))
	if ok == 0 {
		return nil
	}
	if ii.HbmColor != 0 {
		defer procDeleteObject.Call(ii.HbmColor)
	}
	if ii.HbmMask != 0 {
		defer procDeleteObject.Call(ii.HbmMask)
	}
	if ii.HbmColor == 0 {
		return nil
	}

	var bm bitmapObj
	if n, _, _ := procGetObjectW.Call(ii.HbmColor, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 {
		return nil
	}
	w, h := int(bm.Width), int(bm.Height)
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil
	}

	hdc, _, _ := procGetDC.Call(0)
	if hdc == 0 {
		return nil
	}
	defer procReleaseDC.Call(0, hdc)

	bgra := readBitmapBGRA(hdc, ii.HbmColor, w, h)
	if len(bgra) != w*h*4 {
		return nil
	}

	hasAlpha := false
	for i := 3; i < len(bgra); i += 4 {
		if bgra[i] != 0 {
			hasAlpha = true
			break
		}
	}

	var maskBGRA []byte
	if !hasAlpha && ii.HbmMask != 0 {
		maskBGRA = readBitmapBGRA(hdc, ii.HbmMask, w, h)
	}

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 4
			b := bgra[off]
			g := bgra[off+1]
			r := bgra[off+2]
			a := bgra[off+3]
			if !hasAlpha {
				if len(maskBGRA) == len(bgra) && maskBGRA[off] > 127 {
					a = 0
				} else {
					a = 255
				}
			}
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
		}
	}
	return img
}

func readBitmapBGRA(hdc, hbm uintptr, w, h int) []byte {
	hdr := bitmapInfoHeader{
		Size:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		Width:       int32(w),
		Height:      -int32(h), // top-down DIB
		Planes:      1,
		BitCount:    32,
		Compression: 0, // BI_RGB
	}
	buf := make([]byte, w*h*4)
	rows, _, _ := procGetDIBits.Call(
		hdc,
		hbm,
		0,
		uintptr(h),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&hdr)),
		0, // DIB_RGB_COLORS
	)
	if rows == 0 {
		return nil
	}
	return buf
}
