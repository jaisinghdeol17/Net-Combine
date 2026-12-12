package ui

import (
	"embed"
	"image"
	"image/color"
	"math"
	"sync"
	"unsafe"

	"netcombine/internal/logo"
	"netcombine/internal/model"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/font/opentype"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/sys/windows"
)

var (
	colBg         = color.NRGBA{R: 6, G: 6, B: 8, A: 255}
	colSurface    = color.NRGBA{R: 16, G: 16, B: 20, A: 255}
	colSurface2   = color.NRGBA{R: 26, G: 26, B: 32, A: 255}
	colInner      = color.NRGBA{R: 10, G: 10, B: 13, A: 255}
	colDisabledBg = color.NRGBA{R: 9, G: 9, B: 11, A: 255}
	colBorder     = color.NRGBA{R: 255, G: 255, B: 255, A: 26}
	colBorderHi   = color.NRGBA{R: 56, G: 189, B: 248, A: 92}
	colBorderOn   = color.NRGBA{R: 34, G: 197, B: 94, A: 92}
	colText       = color.NRGBA{R: 244, G: 244, B: 246, A: 255}
	colMuted      = color.NRGBA{R: 146, G: 146, B: 158, A: 255}
	colRx         = color.NRGBA{R: 56, G: 189, B: 248, A: 255}
	colRxBg       = color.NRGBA{R: 56, G: 189, B: 248, A: 28}
	colTx         = color.NRGBA{R: 167, G: 139, B: 250, A: 255}
	colGreen      = color.NRGBA{R: 34, G: 197, B: 94, A: 255}
	colGreenBg    = color.NRGBA{R: 34, G: 197, B: 94, A: 26}
	colAmber      = color.NRGBA{R: 245, G: 158, B: 11, A: 255}
	colAmberSoft  = color.NRGBA{R: 245, G: 158, B: 11, A: 26}
	colAmberBg    = color.NRGBA{R: 217, G: 119, B: 6, A: 255}
	colRed        = color.NRGBA{R: 220, G: 38, B: 38, A: 255}
	colRedText    = color.NRGBA{R: 248, G: 113, B: 113, A: 255}
	colRedBg      = color.NRGBA{R: 239, G: 68, B: 68, A: 26}
	colPrimary    = color.NRGBA{R: 37, G: 99, B: 235, A: 255}
	colIdleDot    = color.NRGBA{R: 113, G: 113, B: 122, A: 255}
)

//go:embed fonts/*.ttf
var embeddedFonts embed.FS

func loadModernUIFontCollection() ([]font.FontFace, font.Typeface) {
	specs := []struct {
		path   string
		weight font.Weight
	}{
		{path: "fonts/Inter-Regular.ttf", weight: font.Normal},
		{path: "fonts/Inter-Medium.ttf", weight: font.Medium},
		{path: "fonts/Inter-SemiBold.ttf", weight: font.SemiBold},
		{path: "fonts/Inter-Bold.ttf", weight: font.Bold},
		{path: "fonts/Inter-ExtraBold.ttf", weight: font.ExtraBold},
	}

	var faces []font.FontFace
	for _, sp := range specs {
		data, err := embeddedFonts.ReadFile(sp.path)
		if err != nil {
			continue
		}
		parsed, err := opentype.ParseCollection(data)
		if err != nil || len(parsed) == 0 {
			continue
		}
		for _, pf := range parsed {
			pf.Font.Typeface = "Inter"
			pf.Font.Weight = sp.weight
			pf.Font.Style = font.Regular
			faces = append(faces, pf)
		}
	}
	if len(faces) == 0 {
		return nil, ""
	}
	faces = append(faces, gofont.Collection()...)
	return faces, "Inter"
}

func newDarkTheme() *material.Theme {
	th := material.NewTheme()
	if faces, faceName := loadModernUIFontCollection(); len(faces) > 0 {
		th.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(faces))
		th.Face = faceName
	}
	th.Palette = material.Palette{
		Bg:         colBg,
		Fg:         colText,
		ContrastBg: colPrimary,
		ContrastFg: color.NRGBA{R: 255, G: 255, B: 255, A: 255},
	}
	return th
}

var (
	appIconOnce  sync.Once
	appIconSmall uintptr
	appIconBig   uintptr
)

func loadAppHIcons() (uintptr, uintptr) {
	appIconOnce.Do(func() {
		user32 := windows.NewLazySystemDLL("user32.dll")
		createIcon := user32.NewProc("CreateIconFromResourceEx")
		if createIcon.Find() != nil {
			return
		}
		makeIcon := func(px int) uintptr {
			dib := logo.EncodeIconDIB(logo.Render(px))
			if len(dib) == 0 {
				return 0
			}
			h, _, _ := createIcon.Call(
				uintptr(unsafe.Pointer(&dib[0])),
				uintptr(len(dib)),
				1,          // fIcon = TRUE
				0x00030000, // dwVer
				uintptr(px),
				uintptr(px),
				0, // LR_DEFAULTCOLOR
			)
			return h
		}
		appIconSmall = makeIcon(32)
		appIconBig = makeIcon(64)
	})
	return appIconSmall, appIconBig
}

// configureNativeWindow sets dark title bar, Windows 11 rounded corners, fixed non-resizable
// window style (no drag resize border or maximize box), and crisp Win32 titlebar/taskbar icons.
func configureNativeWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	// 1. Dark title bar + Windows 11 rounded corners
	dwmapi := windows.NewLazySystemDLL("dwmapi.dll")
	if proc := dwmapi.NewProc("DwmSetWindowAttribute"); proc.Find() == nil {
		const dwmwaUseImmersiveDarkMode = 20
		var useDark int32 = 1
		_, _, _ = proc.Call(hwnd, dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&useDark)), unsafe.Sizeof(useDark))

		const dwmwaWindowCornerPreference = 33
		const dwmwcpRound = 2
		var cornerPref int32 = dwmwcpRound
		_, _, _ = proc.Call(hwnd, dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&cornerPref)), unsafe.Sizeof(cornerPref))
	}

	user32 := windows.NewLazySystemDLL("user32.dll")

	// 2. Make window strictly non-resizable: remove WS_THICKFRAME and WS_MAXIMIZEBOX
	getStyle := user32.NewProc("GetWindowLongPtrW")
	setStyle := user32.NewProc("SetWindowLongPtrW")
	setPos := user32.NewProc("SetWindowPos")
	if getStyle.Find() == nil && setStyle.Find() == nil && setPos.Find() == nil {
		const (
			wsMaximizeBox   uintptr = 0x00010000
			wsThickFrame    uintptr = 0x00040000
			swpNomove       uintptr = 0x0002
			swpNosize       uintptr = 0x0001
			swpNozorder     uintptr = 0x0004
			swpFramechanged uintptr = 0x0020
		)
		gwlStyle := ^uintptr(15) // -16 (GWL_STYLE)
		style, _, _ := getStyle.Call(hwnd, gwlStyle)
		if style != 0 {
			newStyle := style &^ (wsThickFrame | wsMaximizeBox)
			if newStyle != style {
				_, _, _ = setStyle.Call(hwnd, gwlStyle, newStyle)
				_, _, _ = setPos.Call(hwnd, 0, 0, 0, 0, 0, swpNomove|swpNosize|swpNozorder|swpFramechanged)
			}
		}
	}

	// 3. Apply crisp vector-rendered NetCombine HICONs to title bar & taskbar
	if sendMsg := user32.NewProc("SendMessageW"); sendMsg.Find() == nil {
		smallH, bigH := loadAppHIcons()
		const (
			wmSetIcon uintptr = 0x0080
			iconSmall uintptr = 0
			iconBig   uintptr = 1
		)
		if smallH != 0 {
			_, _, _ = sendMsg.Call(hwnd, wmSetIcon, iconSmall, smallH)
		}
		if bigH != 0 {
			_, _, _ = sendMsg.Call(hwnd, wmSetIcon, iconBig, bigH)
		}
	}
}

func blendOver(fg, bg color.NRGBA) color.NRGBA {
	if fg.A == 255 {
		return fg
	}
	if fg.A == 0 {
		return bg
	}
	a := uint32(fg.A)
	inv := 255 - a
	return color.NRGBA{
		R: uint8((uint32(fg.R)*a + uint32(bg.R)*inv) / 255),
		G: uint8((uint32(fg.G)*a + uint32(bg.G)*inv) / 255),
		B: uint8((uint32(fg.B)*a + uint32(bg.B)*inv) / 255),
		A: 255,
	}
}

// drawBox draws a rounded panel sized to its content.
func drawBox(gtx layout.Context, bg, border color.NRGBA, radiusDp unit.Dp, pad layout.Inset, w layout.Widget) layout.Dimensions {
	return drawPanel(gtx, bg, border, radiusDp, pad, false, w)
}

// drawFillBox draws a rounded panel that grows to the incoming minimum size, so cards
// placed side by side (or in a Flexed slot) share one height instead of hugging content.
func drawFillBox(gtx layout.Context, bg, border color.NRGBA, radiusDp unit.Dp, pad layout.Inset, w layout.Widget) layout.Dimensions {
	return drawPanel(gtx, bg, border, radiusDp, pad, true, w)
}

func drawPanel(gtx layout.Context, bg, border color.NRGBA, radiusDp unit.Dp, pad layout.Inset, fill bool, w layout.Widget) layout.Dimensions {
	outerMin := gtx.Constraints.Min
	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			sz := gtx.Constraints.Min
			r := gtx.Dp(radiusDp)
			if r > sz.X/2 {
				r = sz.X / 2
			}
			if r > sz.Y/2 {
				r = sz.Y / 2
			}
			rr := clip.UniformRRect(image.Rectangle{Max: sz}, r)
			if border.A > 0 && sz.X > 2 && sz.Y > 2 {
				// Paint the outer rounded rect as border, then overpaint the inner rect with
				// an opaque fill. This eliminates Gio clip.Stroke corner-arc artifacts on small pills.
				paint.FillShape(gtx.Ops, border, rr.Op(gtx.Ops))
				ir := r - 1
				if ir < 0 {
					ir = 0
				}
				fill := bg
				if fill.A < 255 {
					fill = blendOver(fill, colInner)
				}
				innerRR := clip.UniformRRect(image.Rect(1, 1, sz.X-1, sz.Y-1), ir)
				paint.FillShape(gtx.Ops, fill, innerRR.Op(gtx.Ops))
			} else if bg.A > 0 {
				paint.FillShape(gtx.Ops, bg, rr.Op(gtx.Ops))
			}
			return layout.Dimensions{Size: sz}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			if fill {
				gtx.Constraints.Min = outerMin
			}
			return pad.Layout(gtx, w)
		}),
	)
}

func drawPill(gtx layout.Context, th *material.Theme, text string, fg, bg, border color.NRGBA) layout.Dimensions {
	return drawBox(gtx, bg, border, 14, layout.Inset{Top: 4, Bottom: 4, Left: 10, Right: 10}, func(gtx layout.Context) layout.Dimensions {
		lbl := material.Body2(th, text)
		lbl.TextSize = 11
		lbl.Color = fg
		lbl.Font.Weight = font.SemiBold
		return lbl.Layout(gtx)
	})
}

// drawActionButton draws a pill button. hover is the eased hover amount in [0,1].
func drawActionButton(gtx layout.Context, th *material.Theme, btn *widget.Clickable, text string, bg, fg color.NRGBA, disabled bool, hover float64) layout.Dimensions {
	effBg := bg
	effFg := fg
	if disabled {
		effBg.A = 110
		effFg.A = 140
	} else if hover > 0 {
		effBg = lerpColor(effBg, lighten(effBg, 16), hover)
	}

	return btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return drawBox(gtx, effBg, colBorder, 9, layout.Inset{Top: 8, Bottom: 8, Left: 14, Right: 14}, func(gtx layout.Context) layout.Dimensions {
			lbl := material.Body2(th, text)
			lbl.TextSize = 12
			lbl.Color = effFg
			lbl.Font.Weight = font.Bold
			return lbl.Layout(gtx)
		})
	})
}

func drawCircle(gtx layout.Context, diameter unit.Dp, col color.NRGBA) layout.Dimensions {
	px := gtx.Dp(diameter)
	rect := image.Rectangle{Max: image.Pt(px, px)}
	paint.FillShape(gtx.Ops, col, clip.Ellipse(rect).Op(gtx.Ops))
	return layout.Dimensions{Size: image.Pt(px, px)}
}

func drawProgressBar(gtx layout.Context, ratio float64, heightDp unit.Dp, track, fill color.NRGBA) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(heightDp)
	if w < 10 {
		w = 10
	}
	if h < 2 {
		h = 2
	}
	bgRect := clip.UniformRRect(image.Rectangle{Max: image.Pt(w, h)}, h/2)
	paint.FillShape(gtx.Ops, track, bgRect.Op(gtx.Ops))
	clamped := math.Max(0, math.Min(1.0, ratio))
	fillW := int(float64(w) * clamped)
	if fillW > 0 {
		if fillW < h {
			fillW = h
		}
		fgRect := clip.UniformRRect(image.Rectangle{Max: image.Pt(fillW, h)}, h/2)
		paint.FillShape(gtx.Ops, fill, fgRect.Op(gtx.Ops))
	}
	return layout.Dimensions{Size: image.Pt(w, h)}
}

func lighten(c color.NRGBA, delta uint8) color.NRGBA {
	add := func(v, d uint8) uint8 {
		if int(v)+int(d) > 255 {
			return 255
		}
		return v + d
	}
	return color.NRGBA{R: add(c.R, delta), G: add(c.G, delta), B: add(c.B, delta), A: c.A}
}

func drawCircleRing(gtx layout.Context, cx, cy, r, width float32, col color.NRGBA) {
	if r <= 1 || col.A == 0 {
		return
	}
	const steps = 96
	var p clip.Path
	p.Begin(gtx.Ops)
	for i := 0; i <= steps; i++ {
		ang := (float64(i) / float64(steps)) * 2.0 * math.Pi
		x := cx + r*float32(math.Cos(ang))
		y := cy + r*float32(math.Sin(ang))
		if i == 0 {
			p.MoveTo(f32.Pt(x, y))
		} else {
			p.LineTo(f32.Pt(x, y))
		}
	}
	paint.FillShape(gtx.Ops, col, clip.Stroke{Path: p.End(), Width: width}.Op())
}

func drawArcSweep(gtx layout.Context, cx, cy, r, width, startAng, sweepAng float32, col color.NRGBA) {
	if r <= 1 || col.A == 0 {
		return
	}
	const steps = 40
	var p clip.Path
	p.Begin(gtx.Ops)
	for i := 0; i <= steps; i++ {
		ang := float64(startAng) + (float64(i)/float64(steps))*float64(sweepAng)
		x := cx + r*float32(math.Cos(ang))
		y := cy + r*float32(math.Sin(ang))
		if i == 0 {
			p.MoveTo(f32.Pt(x, y))
		} else {
			p.LineTo(f32.Pt(x, y))
		}
	}
	paint.FillShape(gtx.Ops, col, clip.Stroke{Path: p.End(), Width: width}.Op())
}

// drawGoOrb draws the start orb. hover and startMix are eased amounts in [0,1]: hover
// brightens the halo, and startMix crossfades the idle rings into the orbiting comets, so
// pressing GO morphs the orb instead of switching frames. A disabled orb is drawn static.
func drawGoOrb(gtx layout.Context, th *material.Theme, btn *widget.Clickable, tSec, hover, startMix float64, disabled bool) layout.Dimensions {
	boxPx := gtx.Dp(290)
	cx := float32(boxPx) / 2
	cy := float32(boxPx) / 2
	innerR := float32(gtx.Dp(96))
	outerBaseR := float32(gtx.Dp(108))

	orbBright := color.NRGBA{R: 56, G: 189, B: 248, A: 255}
	orbMid := color.NRGBA{R: 56, G: 189, B: 248, A: 115}
	if disabled {
		orbBright = color.NRGBA{R: 113, G: 113, B: 122, A: 140}
		orbMid = color.NRGBA{R: 113, G: 113, B: 122, A: 55}
		hover, startMix = 0, 0
	}
	energy := math.Max(hover, startMix)

	return btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min = image.Pt(boxPx, boxPx)
		gtx.Constraints.Max = image.Pt(boxPx, boxPx)

		// Clip to the square's inscribed circle so expanding ripples fade without hard edges.
		canvasRect := image.Rect(0, 0, boxPx, boxPx)
		defer clip.Ellipse(canvasRect).Push(gtx.Ops).Pop()

		fillEllipse := func(r float32, c color.NRGBA) {
			if c.A == 0 || r <= 0 {
				return
			}
			ri := int(r)
			rect := image.Rect(int(cx)-ri, int(cy)-ri, int(cx)+ri, int(cy)+ri)
			paint.FillShape(gtx.Ops, c, clip.Ellipse(rect).Op(gtx.Ops))
		}

		// Ambient cyan halo; grows with hover and further while connecting.
		if !disabled {
			haloBoost := 1.0 + 0.45*hover + 0.85*startMix
			if haloBoost > 1.85 {
				haloBoost = 1.85
			}
			fillEllipse(innerR+float32(gtx.Dp(26)), color.NRGBA{R: 56, G: 189, B: 248, A: uint8(10 * haloBoost)})
			fillEllipse(innerR+float32(gtx.Dp(12)), color.NRGBA{R: 56, G: 189, B: 248, A: uint8(16 * haloBoost)})
		}

		// Dark orb core, warming slightly on hover / connect.
		coreCol := color.NRGBA{R: 14, G: 14, B: 18, A: 248}
		coreCol = lerpColor(coreCol, color.NRGBA{R: 18, G: 21, B: 28, A: 255}, hover)
		coreCol = lerpColor(coreCol, color.NRGBA{R: 18, G: 24, B: 32, A: 255}, startMix)
		fillEllipse(innerR, coreCol)
		if !disabled {
			glowA := lerpF(20, 32, energy)
			fillEllipse(innerR-float32(gtx.Dp(2)), color.NRGBA{R: 56, G: 189, B: 248, A: uint8(glowA)})
		}

		idleMix := 1 - startMix
		if idleMix > 0.001 {
			pulse := float32(0)
			if !disabled {
				pulse = float32(0.5 + 0.5*math.Sin(tSec*2.4))
				// Staggered ease-out ripples.
				for _, phase := range []float64{0.0, 0.5} {
					p := math.Mod(tSec*0.42+phase, 1.0)
					inv := 1.0 - p
					r := outerBaseR + float32(gtx.Dp(24))*float32(easeOutCubic(p))
					alpha := 80.0 * inv * inv * idleMix
					if alpha > 2 {
						drawCircleRing(gtx, cx, cy, r, float32(gtx.Dp(1.2)), color.NRGBA{R: 56, G: 189, B: 248, A: uint8(alpha)})
					}
				}
			}
			outerR := outerBaseR + float32(gtx.Dp(2.0))*pulse
			drawCircleRing(gtx, cx, cy, outerR, float32(gtx.Dp(1.3)), withAlpha(orbMid, idleMix))
			drawCircleRing(gtx, cx, cy, innerR, float32(gtx.Dp(2.1)), withAlpha(orbBright, idleMix))
			drawCircleRing(gtx, cx, cy, innerR-float32(gtx.Dp(5)), float32(gtx.Dp(0.8)), color.NRGBA{R: 255, G: 255, B: 255, A: uint8(28 * idleMix)})
		}

		if startMix > 0.001 {
			// Connecting: cyan & emerald counter-rotating comets.
			fastPulse := float32(0.5 + 0.5*math.Sin(tSec*5.2))
			drawCircleRing(gtx, cx, cy, outerBaseR+float32(gtx.Dp(2))*fastPulse, float32(gtx.Dp(1.2)), color.NRGBA{R: 56, G: 189, B: 248, A: uint8(55 * startMix)})
			drawCircleRing(gtx, cx, cy, innerR, float32(gtx.Dp(1.6)), color.NRGBA{R: 125, G: 211, B: 252, A: uint8(75 * startMix)})

			rot := float32(tSec * 4.6)
			drawCometArc(gtx, cx, cy, innerR, float32(gtx.Dp(3.4)), rot, float32(math.Pi*0.95), withAlpha(orbBright, startMix), true)
			drawCometArc(gtx, cx, cy, outerBaseR, float32(gtx.Dp(2.0)), -rot*0.72+float32(math.Pi), float32(math.Pi*0.65), color.NRGBA{R: 34, G: 197, B: 94, A: uint8(220 * startMix)}, false)
		}

		// Center GO text
		return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			lbl := material.H3(th, "GO")
			lbl.TextSize = 42
			lbl.Color = color.NRGBA{R: 244, G: 248, B: 255, A: 255}
			if disabled {
				lbl.Color = orbBright
			}
			lbl.Font.Weight = font.ExtraBold
			return lbl.Layout(gtx)
		})
	})
}

// drawCometArc draws a smooth tapered arc with a glowing leading head dot.
func drawCometArc(gtx layout.Context, cx, cy, radius, maxStroke, headAngle, tailSweep float32, col color.NRGBA, glowHead bool) {
	const segments = 16
	segSweep := tailSweep / float32(segments)
	for i := 0; i < segments; i++ {
		t := float32(i+1) / float32(segments) // 0->1 toward head
		start := headAngle - tailSweep + float32(i)*segSweep
		segCol := col
		segCol.A = uint8(float32(col.A) * t * t)
		stroke := maxStroke * (0.28 + 0.72*t)
		drawArcSweep(gtx, cx, cy, radius, stroke, start, segSweep*1.18, segCol)
	}
	hx := cx + radius*float32(math.Cos(float64(headAngle)))
	hy := cy + radius*float32(math.Sin(float64(headAngle)))
	if glowHead {
		gr := int(maxStroke * 1.9)
		paint.FillShape(gtx.Ops, color.NRGBA{R: col.R, G: col.G, B: col.B, A: 80},
			clip.Ellipse(image.Rect(int(hx)-gr, int(hy)-gr, int(hx)+gr, int(hy)+gr)).Op(gtx.Ops))
	}
	hr := int(maxStroke * 0.85)
	if hr < 2 {
		hr = 2
	}
	paint.FillShape(gtx.Ops, color.NRGBA{R: 240, G: 250, B: 255, A: col.A},
		clip.Ellipse(image.Rect(int(hx)-hr, int(hy)-hr, int(hx)+hr, int(hy)+hr)).Op(gtx.Ops))
}

// drawModeSwitch draws a recessed segmented Equal | Auto toggle. eqMix is the eased
// selection (1 = Equal, 0 = Auto) so the highlight crossfades between tabs; hoverEq and
// hoverAuto are eased hover amounts.
func drawModeSwitch(gtx layout.Context, th *material.Theme, btnEqual, btnAuto *widget.Clickable, eqMix, hoverEq, hoverAuto float64) layout.Dimensions {
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	hoverGrey := color.NRGBA{R: 32, G: 32, B: 38, A: 255}
	renderTab := func(gtx layout.Context, btn *widget.Clickable, label string, sel, hover float64) layout.Dimensions {
		return btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			fill := lerpColor(withAlpha(hoverGrey, hover), colPrimary, sel)
			fg := lerpColor(colMuted, white, math.Max(sel, hover*0.35))
			drawFn := func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: 6, Bottom: 6, Left: 14, Right: 14}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					l := material.Body2(th, label)
					l.TextSize = 12
					l.Color = fg
					l.Font.Weight = font.Bold
					return l.Layout(gtx)
				})
			}
			if fill.A > 0 {
				return drawBox(gtx, fill, color.NRGBA{}, 8, layout.Inset{}, drawFn)
			}
			return drawFn(gtx)
		})
	}
	return drawBox(gtx, colBg, colBorder, 10, layout.UniformInset(3), func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return renderTab(gtx, btnEqual, "Equal", eqMix, hoverEq)
			}),
			layout.Rigid(layout.Spacer{Width: 2}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return renderTab(gtx, btnAuto, "Auto", 1-eqMix, hoverAuto)
			}),
		)
	})
}

// drawTitleBarControls helpers render crisp monochrome Minimize and Close glyphs.
func drawMinimizeButton(gtx layout.Context, btn *widget.Clickable, hover float64) layout.Dimensions {
	w, h := gtx.Dp(34), gtx.Dp(26)
	return btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min = image.Pt(w, h)
		gtx.Constraints.Max = image.Pt(w, h)
		if hover > 0.001 {
			paint.FillShape(gtx.Ops, withAlpha(colSurface2, hover), clip.UniformRRect(image.Rect(0, 0, w, h), gtx.Dp(6)).Op(gtx.Ops))
		}
		lw := gtx.Dp(10)
		lh := gtx.Dp(1.5)
		if lh < 1 {
			lh = 1
		}
		x0 := (w - lw) / 2
		y0 := (h - lh) / 2
		fg := lerpColor(colMuted, colText, hover)
		paint.FillShape(gtx.Ops, fg, clip.Rect{Min: image.Pt(x0, y0), Max: image.Pt(x0+lw, y0+lh)}.Op())
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
}

func drawCloseButton(gtx layout.Context, btn *widget.Clickable, hover float64) layout.Dimensions {
	w, h := gtx.Dp(34), gtx.Dp(26)
	return btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min = image.Pt(w, h)
		gtx.Constraints.Max = image.Pt(w, h)
		if hover > 0.001 {
			paint.FillShape(gtx.Ops, withAlpha(color.NRGBA{R: 185, G: 28, B: 28, A: 255}, hover), clip.UniformRRect(image.Rect(0, 0, w, h), gtx.Dp(6)).Op(gtx.Ops))
		}
		fg := lerpColor(colMuted, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, hover)
		s := float32(gtx.Dp(8))
		cx := float32(w) / 2
		cy := float32(h) / 2
		hs := s / 2
		strokeW := float32(gtx.Dp(1.4))
		var p1 clip.Path
		p1.Begin(gtx.Ops)
		p1.MoveTo(f32.Pt(cx-hs, cy-hs))
		p1.LineTo(f32.Pt(cx+hs, cy+hs))
		paint.FillShape(gtx.Ops, fg, clip.Stroke{Path: p1.End(), Width: strokeW}.Op())
		var p2 clip.Path
		p2.Begin(gtx.Ops)
		p2.MoveTo(f32.Pt(cx+hs, cy-hs))
		p2.LineTo(f32.Pt(cx-hs, cy+hs))
		paint.FillShape(gtx.Ops, fg, clip.Stroke{Path: p2.End(), Width: strokeW}.Op())
		return layout.Dimensions{Size: image.Pt(w, h)}
	})
}

// drawDivider renders a crisp 1px horizontal hairline divider across the available width.
func drawDivider(gtx layout.Context, col color.NRGBA) layout.Dimensions {
	w := gtx.Constraints.Max.X
	if w <= 0 {
		return layout.Dimensions{}
	}
	paint.FillShape(gtx.Ops, col, clip.Rect{Max: image.Pt(w, 1)}.Op())
	return layout.Dimensions{Size: image.Pt(w, 1)}
}

// drawVerticalDivider renders a crisp 1px vertical hairline divider of the given height.
func drawVerticalDivider(gtx layout.Context, heightDp unit.Dp, col color.NRGBA) layout.Dimensions {
	h := gtx.Dp(heightDp)
	if h <= 0 {
		return layout.Dimensions{}
	}
	paint.FillShape(gtx.Ops, col, clip.Rect{Max: image.Pt(1, h)}.Op())
	return layout.Dimensions{Size: image.Pt(1, h)}
}

func adapterColor(kind model.AdapterKind) color.NRGBA {
	switch kind {
	case model.KindWiFi:
		return colGreen
	case model.KindCellular:
		return colAmber
	case model.KindOther:
		return colTx
	default:
		return colRx
	}
}

func adapterTint(kind model.AdapterKind) color.NRGBA {
	switch kind {
	case model.KindWiFi:
		return colGreenBg
	case model.KindCellular:
		return colAmberSoft
	case model.KindOther:
		return color.NRGBA{R: 167, G: 139, B: 250, A: 26}
	default:
		return colRxBg
	}
}

func drawSegmentedTrafficBar(gtx layout.Context, shares []model.AppAdapterShare) layout.Dimensions {
	const numSegs = 14
	segW := gtx.Dp(4.5)
	segH := gtx.Dp(13)
	gap := gtx.Dp(3)
	if segW < 3 {
		segW = 3
	}

	colors := make([]color.NRGBA, numSegs)
	idleSeg := color.NRGBA{R: 34, G: 34, B: 40, A: 255}
	for i := range colors {
		colors[i] = idleSeg
	}

	if len(shares) > 0 {
		idx := 0
		for _, s := range shares {
			cnt := int(math.Round((s.Percent / 100.0) * float64(numSegs)))
			if s.Percent > 0 && cnt == 0 {
				cnt = 1
			}
			c := adapterColor(s.Kind)
			for k := 0; k < cnt && idx < numSegs; k++ {
				colors[idx] = c
				idx++
			}
		}
		if idx > 0 && idx < numSegs {
			last := adapterColor(shares[len(shares)-1].Kind)
			for idx < numSegs {
				colors[idx] = last
				idx++
			}
		}
	}

	r := gtx.Dp(2)
	for i := 0; i < numSegs; i++ {
		x0 := i * (segW + gap)
		rect := image.Rect(x0, 0, x0+segW, segH)
		paint.FillShape(gtx.Ops, colors[i], clip.UniformRRect(rect, r).Op(gtx.Ops))
	}

	totalW := numSegs*segW + (numSegs-1)*gap
	return layout.Dimensions{Size: image.Pt(totalW, segH)}
}
