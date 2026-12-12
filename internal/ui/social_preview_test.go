//go:build uipreview

// Renders the GitHub social preview card (docs/images/social-preview.png), the image shown
// when the repository link is shared. Usage:
//
//	go test -tags uipreview -run TestRenderSocialPreview ./internal/ui -args -out=docs/images
package ui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"netcombine/internal/logo"

	"gioui.org/font"
	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

func TestRenderSocialPreview(t *testing.T) {
	if *previewOut == "" {
		t.Skip("no -out directory")
	}
	// GitHub recommends 1280x640 (2:1).
	size := image.Pt(1280, 640)
	win, err := headless.NewWindow(size.X, size.Y)
	if err != nil {
		t.Fatalf("headless window: %v", err)
	}
	defer win.Release()

	th := newDarkTheme()
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(size)}

	// Background: dark base with two smooth radial glows in the logo's colours.
	bg := image.NewNRGBA(image.Rectangle{Max: size})
	type glowSpec struct {
		cx, cy, r float64
		c         [3]float64
		a         float64
	}
	glows := []glowSpec{
		{220, -40, 640, [3]float64{56, 189, 248}, 0.26},
		{1080, 700, 660, [3]float64{167, 139, 250}, 0.24},
		{640, 330, 520, [3]float64{34, 197, 94}, 0.05},
	}
	for y := 0; y < size.Y; y++ {
		for x := 0; x < size.X; x++ {
			r, g, b := float64(colBg.R), float64(colBg.G), float64(colBg.B)
			for _, gl := range glows {
				dx, dy := float64(x)-gl.cx, float64(y)-gl.cy
				d := (dx*dx + dy*dy) / (gl.r * gl.r)
				if d >= 1 {
					continue
				}
				k := gl.a * (1 - d) * (1 - d) // smooth falloff to zero at the edge
				r += (gl.c[0] - r) * k
				g += (gl.c[1] - g) * k
				b += (gl.c[2] - b) * k
			}
			bg.SetNRGBA(x, y, color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255})
		}
	}
	func() {
		g := gtx
		g.Constraints = layout.Exact(size)
		widget.Image{Src: paint.NewImageOp(bg), Fit: widget.Fill, Scale: 1}.Layout(g)
	}()

	// Centred content: logo and name, headline, description, badges.
	label := func(sz unit.Sp, txt string, c color.NRGBA, w font.Weight) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			l := material.Label(th, sz, txt)
			l.Color = c
			l.Font.Weight = w
			l.Alignment = text.Middle
			return l.Layout(gtx)
		}
	}
	chip := func(txt string, fg color.NRGBA) layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Left: 7, Right: 7}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				border := fg
				border.A = 110
				return drawBox(gtx, color.NRGBA{R: 16, G: 16, B: 20, A: 230}, border, 20, layout.Inset{Top: 9, Bottom: 9, Left: 18, Right: 18}, label(18, txt, fg, font.SemiBold))
			})
		})
	}
	layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min = image.Point{}
		return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						gtx.Constraints = layout.Exact(image.Pt(76, 76))
						return widget.Image{Src: paint.NewImageOp(logo.Render(152)), Fit: widget.Contain}.Layout(gtx)
					}),
					layout.Rigid(layout.Spacer{Width: 20}.Layout),
					layout.Rigid(label(54, "NetCombine", colText, font.ExtraBold)),
				)
			}),
			layout.Rigid(layout.Spacer{Height: 40}.Layout),
			layout.Rigid(label(58, "Merge your internet connections.", colText, font.ExtraBold)),
			layout.Rigid(label(58, "Use them as one.", colRx, font.ExtraBold)),
			layout.Rigid(layout.Spacer{Height: 24}.Layout),
			layout.Rigid(label(24, "Wi-Fi, Ethernet and phone tethering, working together for more speed.", colMuted, font.Normal)),
			layout.Rigid(layout.Spacer{Height: 38}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{}.Layout(gtx,
					chip("Free & open source", colGreen),
					chip("Windows 10 & 11", colRx),
					chip("x64 + ARM64", colTx),
				)
			}),
		)
	})

	if err := win.Frame(&ops); err != nil {
		t.Fatalf("frame: %v", err)
	}
	img := image.NewRGBA(image.Rectangle{Max: size})
	if err := win.Screenshot(img); err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	if err := os.MkdirAll(*previewOut, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(*previewOut, "social-preview.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
