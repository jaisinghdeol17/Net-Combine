package ui

import (
	"fmt"
	"image"
	"image/color"
	"sync"

	"netcombine/internal/installer"
	"netcombine/internal/logo"

	"gioui.org/app"
	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

type setupPhase int

const (
	phaseReady setupPhase = iota
	phaseWorking
	phaseDone
	phaseError
)

type setupApp struct {
	win        *app.Window
	th         *material.Theme
	logoOp     paint.ImageOp
	isUninst   bool
	installDir string
	payloadGz  []byte

	chkDesktop   widget.Bool
	chkStartMenu widget.Bool
	chkLaunch    widget.Bool

	btnMin     widget.Clickable
	btnClose   widget.Clickable
	btnCancel  widget.Clickable
	btnPrimary widget.Clickable

	mu       sync.Mutex
	phase    setupPhase
	progress float64
	stepText string
	errText  string
}

// RunInstaller launches the native dark-mode NetCombine Windows Setup wizard.
func RunInstaller(payloadGzip []byte, installDir string) error {
	if installDir == "" {
		installDir = installer.DefaultInstallDir()
	}
	return runSetupWindow(&setupApp{
		th:           newDarkTheme(),
		logoOp:       paint.NewImageOp(logo.Render(128)),
		installDir:   installDir,
		payloadGz:    payloadGzip,
		chkDesktop:   widget.Bool{Value: true},
		chkStartMenu: widget.Bool{Value: true},
		chkLaunch:    widget.Bool{Value: true},
		stepText:     "Ready to install",
	})
}

// RunUninstaller launches the native dark-mode NetCombine Uninstaller wizard.
func RunUninstaller(installDir string) error {
	if installDir == "" {
		installDir = installer.DefaultInstallDir()
	}
	return runSetupWindow(&setupApp{
		th:         newDarkTheme(),
		logoOp:     paint.NewImageOp(logo.Render(128)),
		isUninst:   true,
		installDir: installDir,
		stepText:   "Ready to uninstall",
	})
}

func runSetupWindow(s *setupApp) error {
	w := new(app.Window)
	title := "NetCombine Setup"
	if s.isUninst {
		title = "Uninstall NetCombine"
	}
	w.Option(
		app.Title(title),
		app.Decorated(false),
		app.Size(unit.Dp(540), unit.Dp(408)),
		app.MinSize(unit.Dp(540), unit.Dp(408)),
		app.MaxSize(unit.Dp(540), unit.Dp(408)),
	)
	s.win = w

	var ops op.Ops
	var winConfigured bool
	for {
		switch e := w.Event().(type) {
		case app.Win32ViewEvent:
			if e.Valid() && !winConfigured {
				winConfigured = true
				hwnd := e.HWND
				w.Run(func() {
					configureNativeWindow(hwnd)
				})
			}
		case app.DestroyEvent:
			return e.Err
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			s.layout(gtx)
			e.Frame(gtx.Ops)
		}
	}
}

func (s *setupApp) snapshot() (setupPhase, float64, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase, s.progress, s.stepText, s.errText
}

func (s *setupApp) startWork() {
	s.mu.Lock()
	if s.phase != phaseReady {
		s.mu.Unlock()
		return
	}
	s.phase = phaseWorking
	s.progress = 0.05
	s.errText = ""
	s.mu.Unlock()
	s.win.Invalidate()

	go func() {
		var err error
		if s.isUninst {
			err = installer.Uninstall(installer.UninstallOptions{
				InstallDir: s.installDir,
				OnProgress: func(p float64, msg string) {
					s.mu.Lock()
					s.progress = p
					s.stepText = msg
					s.mu.Unlock()
					s.win.Invalidate()
				},
			})
		} else {
			err = installer.Install(installer.Options{
				InstallDir:            s.installDir,
				CreateDesktopShortcut: s.chkDesktop.Value,
				CreateStartMenu:       s.chkStartMenu.Value,
				LaunchAfter:           s.chkLaunch.Value,
				PayloadGzip:           s.payloadGz,
				OnProgress: func(p float64, msg string) {
					s.mu.Lock()
					s.progress = p
					s.stepText = msg
					s.mu.Unlock()
					s.win.Invalidate()
				},
			})
		}
		s.mu.Lock()
		if err != nil {
			s.phase = phaseError
			s.errText = err.Error()
		} else {
			s.phase = phaseDone
			s.progress = 1.0
		}
		s.mu.Unlock()
		s.win.Invalidate()
	}()
}

func (s *setupApp) layout(gtx layout.Context) layout.Dimensions {
	paint.FillShape(gtx.Ops, colBg, clip.Rect{Max: gtx.Constraints.Max}.Op())

	if s.btnMin.Clicked(gtx) {
		s.win.Perform(system.ActionMinimize)
	}
	if s.btnClose.Clicked(gtx) || s.btnCancel.Clicked(gtx) {
		s.win.Perform(system.ActionClose)
	}

	phase, prog, stepTxt, errTxt := s.snapshot()
	if s.btnPrimary.Clicked(gtx) {
		switch phase {
		case phaseReady:
			s.startWork()
		case phaseDone:
			if !s.isUninst && s.chkLaunch.Value {
				_ = installer.LaunchInstalled(s.installDir)
			}
			s.win.Perform(system.ActionClose)
		case phaseError:
			s.win.Perform(system.ActionClose)
		}
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return s.layoutTopBar(gtx)
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: 22, Bottom: 20, Left: 24, Right: 24}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return s.layoutHeader(gtx, phase)
					}),
					layout.Rigid(layout.Spacer{Height: 18}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return s.layoutBody(gtx, phase, prog, stepTxt, errTxt)
					}),
					layout.Rigid(layout.Spacer{Height: 16}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return s.layoutFooter(gtx, phase)
					}),
				)
			})
		}),
	)
}

func (s *setupApp) layoutTopBar(gtx layout.Context) layout.Dimensions {
	barH := gtx.Dp(38)
	barBg := color.NRGBA{R: 11, G: 11, B: 14, A: 255}
	title := "NetCombine Setup"
	if s.isUninst {
		title = "Uninstall NetCombine"
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Stack{}.Layout(gtx,
				layout.Expanded(func(gtx layout.Context) layout.Dimensions {
					sz := image.Pt(gtx.Constraints.Max.X, barH)
					paint.FillShape(gtx.Ops, barBg, clip.Rect{Max: sz}.Op())
					return layout.Dimensions{Size: sz}
				}),
				layout.Stacked(func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min = image.Pt(gtx.Constraints.Max.X, barH)
					gtx.Constraints.Max = image.Pt(gtx.Constraints.Max.X, barH)
					return layout.Inset{Left: 14, Right: 8}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								w := gtx.Constraints.Max.X
								h := barH
								defer clip.Rect{Max: image.Pt(w, h)}.Push(gtx.Ops).Pop()
								system.ActionInputOp(system.ActionMove).Add(gtx.Ops)

								gtx.Constraints.Min = image.Pt(w, h)
								gtx.Constraints.Max = image.Pt(w, h)
								return layout.W.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
									gtx.Constraints.Min = image.Point{}
									return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
										layout.Rigid(func(gtx layout.Context) layout.Dimensions {
											lp := gtx.Dp(18)
											gtx.Constraints.Min = image.Pt(lp, lp)
											gtx.Constraints.Max = image.Pt(lp, lp)
											return widget.Image{Src: s.logoOp, Fit: widget.Contain}.Layout(gtx)
										}),
										layout.Rigid(layout.Spacer{Width: 9}.Layout),
										layout.Rigid(func(gtx layout.Context) layout.Dimensions {
											t := material.Body2(s.th, title)
											t.TextSize = 12.5
											t.Color = colText
											t.Font.Weight = font.SemiBold
											return t.Layout(gtx)
										}),
									)
								})
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return drawMinimizeButton(gtx, &s.btnMin, b2f(s.btnMin.Hovered()))
							}),
							layout.Rigid(layout.Spacer{Width: 4}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return drawCloseButton(gtx, &s.btnClose, b2f(s.btnClose.Hovered()))
							}),
						)
					})
				}),
			)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return drawDivider(gtx, colBorder)
		}),
	)
}

func (s *setupApp) layoutHeader(gtx layout.Context, phase setupPhase) layout.Dimensions {
	head := "Install NetCombine"
	sub := "Multi-WAN Internet Combiner  •  v" + installer.AppVersion
	if s.isUninst {
		head = "Uninstall NetCombine"
		sub = "Remove application files, shortcuts, and routes"
	}
	if phase == phaseDone {
		if s.isUninst {
			head = "NetCombine Uninstalled"
			sub = "All components have been removed cleanly."
		} else {
			head = "NetCombine Installed"
			sub = "Ready to combine your internet connections."
		}
	} else if phase == phaseWorking {
		if s.isUninst {
			head = "Removing NetCombine..."
		} else {
			head = "Installing NetCombine..."
		}
	}

	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if phase == phaseDone {
				return drawDoneBadge(gtx, 46)
			}
			lp := gtx.Dp(46)
			gtx.Constraints.Min = image.Pt(lp, lp)
			gtx.Constraints.Max = image.Pt(lp, lp)
			return widget.Image{Src: s.logoOp, Fit: widget.Contain}.Layout(gtx)
		}),
		layout.Rigid(layout.Spacer{Width: 14}.Layout),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					t := material.H6(s.th, head)
					t.TextSize = 19
					t.Color = colText
					t.Font.Weight = font.Bold
					return t.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Height: 3}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					m := material.Body2(s.th, sub)
					m.TextSize = 12
					m.Color = colMuted
					return m.Layout(gtx)
				}),
			)
		}),
	)
}

func (s *setupApp) layoutBody(gtx layout.Context, phase setupPhase, prog float64, stepTxt, errTxt string) layout.Dimensions {
	switch phase {
	case phaseReady:
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return drawFillBox(gtx, colSurface, colBorder, 11, layout.Inset{Top: 11, Bottom: 11, Left: 14, Right: 14}, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							l := material.Body2(s.th, "DESTINATION FOLDER")
							l.TextSize = 10
							l.Color = colMuted
							l.Font.Weight = font.Bold
							return l.Layout(gtx)
						}),
						layout.Rigid(layout.Spacer{Height: 4}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							p := material.Body2(s.th, s.installDir)
							p.TextSize = 12.5
							p.Color = colText
							p.Font.Weight = font.Medium
							return p.Layout(gtx)
						}),
					)
				})
			}),
			layout.Rigid(layout.Spacer{Height: 14}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if s.isUninst {
					return drawBox(gtx, colSurface, colBorder, 11, layout.UniformInset(14), func(gtx layout.Context) layout.Dimensions {
						l := material.Body2(s.th, "This will stop any active NetCombine process, restore Windows routing, and remove installed files and shortcuts.")
						l.TextSize = 12
						l.Color = colMuted
						return l.Layout(gtx)
					})
				}
				return drawFillBox(gtx, colSurface, colBorder, 11, layout.Inset{Top: 12, Bottom: 12, Left: 14, Right: 14}, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return s.layoutSetupCheck(gtx, &s.chkDesktop, "Create Desktop shortcut")
						}),
						layout.Rigid(layout.Spacer{Height: 10}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return s.layoutSetupCheck(gtx, &s.chkStartMenu, "Add Start Menu shortcut & uninstaller")
						}),
						layout.Rigid(layout.Spacer{Height: 10}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return s.layoutSetupCheck(gtx, &s.chkLaunch, "Launch NetCombine after installation")
						}),
					)
				})
			}),
		)
	case phaseWorking:
		return drawBox(gtx, colSurface, colBorder, 11, layout.UniformInset(18), func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							l := material.Body2(s.th, stepTxt)
							l.TextSize = 12.5
							l.Color = colText
							l.Font.Weight = font.Medium
							return l.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							p := material.Body2(s.th, fmt.Sprintf("%.0f%%", prog*100))
							p.TextSize = 12
							p.Color = colRx
							p.Font.Weight = font.Bold
							return p.Layout(gtx)
						}),
					)
				}),
				layout.Rigid(layout.Spacer{Height: 12}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return drawProgressBar(gtx, prog, 8, colInner, colRx)
				}),
			)
		})
	case phaseDone:
		return drawBox(gtx, colSurface, colBorderOn, 11, layout.UniformInset(18), func(gtx layout.Context) layout.Dimensions {
			msg := "NetCombine has been installed to " + s.installDir + " and registered in Windows Apps & Features."
			if s.isUninst {
				msg = "NetCombine has been cleanly uninstalled from this PC."
			}
			l := material.Body2(s.th, msg)
			l.TextSize = 12.5
			l.Color = colText
			return l.Layout(gtx)
		})
	default:
		return drawBox(gtx, colRedBg, color.NRGBA{R: 239, G: 68, B: 68, A: 120}, 11, layout.UniformInset(16), func(gtx layout.Context) layout.Dimensions {
			l := material.Body2(s.th, "Setup failed: "+errTxt)
			l.TextSize = 12.5
			l.Color = colRedText
			return l.Layout(gtx)
		})
	}
}

func (s *setupApp) layoutFooter(gtx layout.Context, phase setupPhase) layout.Dimensions {
	primaryLabel := "Install"
	primaryBg := colPrimary
	if s.isUninst && phase == phaseReady {
		primaryLabel = "Uninstall"
		primaryBg = colRed
	}
	if phase == phaseWorking {
		primaryLabel = "Installing..."
		if s.isUninst {
			primaryLabel = "Removing..."
		}
	} else if phase == phaseDone {
		primaryLabel = "Finish"
		if s.isUninst {
			primaryLabel = "Close"
		}
	} else if phase == phaseError {
		primaryLabel = "Close"
		primaryBg = colRed
	}

	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, layout.Spacer{}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if phase != phaseReady {
				return layout.Dimensions{}
			}
			return drawActionButton(gtx, s.th, &s.btnCancel, "Cancel", colSurface2, colText, false, b2f(s.btnCancel.Hovered()))
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if phase != phaseReady {
				return layout.Dimensions{}
			}
			return layout.Spacer{Width: 10}.Layout(gtx)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return drawActionButton(gtx, s.th, &s.btnPrimary, primaryLabel, primaryBg, white, phase == phaseWorking, b2f(s.btnPrimary.Hovered()))
		}),
	)
}

func (s *setupApp) layoutSetupCheck(gtx layout.Context, b *widget.Bool, label string) layout.Dimensions {
	return b.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				sz := gtx.Dp(18)
				bg := colInner
				border := colBorderHi
				if b.Value {
					bg = colPrimary
					border = colPrimary
				}
				return drawBox(gtx, bg, border, 5, layout.Inset{}, func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min = image.Pt(sz, sz)
					gtx.Constraints.Max = image.Pt(sz, sz)
					if b.Value {
						var p clip.Path
						p.Begin(gtx.Ops)
						p.MoveTo(f32.Pt(float32(sz)*0.24, float32(sz)*0.52))
						p.LineTo(f32.Pt(float32(sz)*0.44, float32(sz)*0.72))
						p.LineTo(f32.Pt(float32(sz)*0.78, float32(sz)*0.30))
						paint.FillShape(gtx.Ops, color.NRGBA{R: 255, G: 255, B: 255, A: 255},
							clip.Stroke{Path: p.End(), Width: float32(gtx.Dp(2.0))}.Op())
					}
					return layout.Dimensions{Size: image.Pt(sz, sz)}
				})
			}),
			layout.Rigid(layout.Spacer{Width: 10}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				l := material.Body2(s.th, label)
				l.TextSize = 12.5
				l.Color = colText
				l.Font.Weight = font.Medium
				return l.Layout(gtx)
			}),
		)
	})
}

func drawDoneBadge(gtx layout.Context, sizeDp unit.Dp) layout.Dimensions {
	px := gtx.Dp(sizeDp)
	paint.FillShape(gtx.Ops, colGreenBg, clip.Ellipse(image.Rect(0, 0, px, px)).Op(gtx.Ops))
	drawCircleRing(gtx, float32(px)/2, float32(px)/2, float32(px)/2-2, float32(gtx.Dp(1.8)), colGreen)
	var p clip.Path
	p.Begin(gtx.Ops)
	p.MoveTo(f32.Pt(float32(px)*0.28, float32(px)*0.52))
	p.LineTo(f32.Pt(float32(px)*0.44, float32(px)*0.68))
	p.LineTo(f32.Pt(float32(px)*0.74, float32(px)*0.34))
	paint.FillShape(gtx.Ops, colGreen, clip.Stroke{Path: p.End(), Width: float32(gtx.Dp(2.8))}.Op())
	return layout.Dimensions{Size: image.Pt(px, px)}
}
