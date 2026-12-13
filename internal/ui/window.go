package ui

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"netcombine/internal/autostart"
	"netcombine/internal/engine"
	"netcombine/internal/logo"
	"netcombine/internal/model"
	"netcombine/internal/netwin"
	"netcombine/internal/version"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

type adapterWidgets struct {
	toggle widget.Bool
	// While a toggle is being applied in the background, the switch keeps showing the
	// user's choice instead of snapping back to the (not yet updated) polled status.
	pending    bool
	pendingVal bool
	pendingAt  time.Time
}

// Animation keys. Per-adapter and per-app values are keyed by their identity so each
// card's numbers ease independently.
type animKey string

type adapterAnimKey struct {
	field string
	idx   uint32
}

const (
	keyScreenFade animKey = "screenFade"
	keyOrbStart   animKey = "orbStart"
	keyModeEqual  animKey = "modeEqual"
)

// statusPollInterval is how often the dashboard reads the engine's numbers. Once a second
// keeps the figures readable; faster made every digit flicker like an unfinished app.
const statusPollInterval = time.Second

// formatMbps shows whole megabits from 10 Mbps up and one decimal below, so the large
// numbers don't churn through tenths that nobody can read at a glance.
func formatMbps(v float64) string {
	if v < 0.05 {
		return "0 Mbps"
	}
	if v >= 9.95 {
		return fmt.Sprintf("%.0f Mbps", v)
	}
	return fmt.Sprintf("%.1f Mbps", v)
}

// App is the single-binary native GPU desktop UI backed directly in-memory by *engine.Engine.
type App struct {
	eng *engine.Engine
	win *app.Window
	th  *material.Theme

	btnPower     widget.Clickable
	btnAdmin     widget.Clickable
	btnModeEqual widget.Clickable
	btnModeAuto  widget.Clickable
	btnMinimize  widget.Clickable
	btnClose     widget.Clickable

	adapters map[uint32]*adapterWidgets

	iconMu sync.Mutex
	icons  map[string]paint.ImageOp
	noIcon map[string]bool
	logoOp paint.ImageOp

	peakRxMbps    float64
	peakTxMbps    float64
	animStart     time.Time
	connectAnimAt time.Time

	anim         *animator // UI goroutine only
	lastShowDash bool      // UI goroutine only
	appOrder     []string  // UI goroutine only: last displayed top-app order

	toggleMu    sync.Mutex
	toggleWant  map[uint32]model.AdapterConfig
	toggleApply sync.Mutex
	elevating   atomic.Bool

	inst          *netwin.SingleInstance
	tray          *trayController
	hwndMu        sync.Mutex
	hwnd          uintptr
	hidden        atomic.Bool
	quitRequested atomic.Bool
	balloonShown  atomic.Bool

	upd updateState // mandatory update on launch (update.go)

	mu      sync.Mutex
	uiError string
	status  model.EngineStatus
}

// Run opens the native Windows Direct3D window and runs the event loop until quit.
func Run(eng *engine.Engine) error {
	return RunWithInstance(eng, nil)
}

// RunWithInstance opens the native Windows UI, attaches a tray icon so closing
// the window keeps NetCombine running in the background, and listens for
// single-instance wake signals to bring the window back to the foreground.
func RunWithInstance(eng *engine.Engine, inst *netwin.SingleInstance) error {
	w := new(app.Window)
	w.Option(
		app.Title("NetCombine — Multi-WAN Internet Combiner"),
		app.Decorated(false),
		app.Size(unit.Dp(1080), unit.Dp(582)),
		app.MinSize(unit.Dp(1080), unit.Dp(582)),
		app.MaxSize(unit.Dp(1080), unit.Dp(582)),
	)

	a := &App{
		eng:        eng,
		win:        w,
		th:         newDarkTheme(),
		inst:       inst,
		adapters:   make(map[uint32]*adapterWidgets),
		icons:      make(map[string]paint.ImageOp),
		noIcon:     make(map[string]bool),
		logoOp:     paint.NewImageOp(logo.Render(96)),
		animStart:  time.Now(),
		status:     eng.Status(),
		anim:       newAnimator(),
		toggleWant: make(map[uint32]model.AdapterConfig),
	}

	a.tray = newTrayController(trayHooks{
		onOpen:            a.showFromTray,
		onToggleCombine:   a.toggleCombine,
		onExit:            a.quitApp,
		getStatus:         a.currentTraySnapshot,
		isAutoStart:       autostart.Enabled,
		onToggleAutoStart: a.toggleAutoStart,
	}, a.currentTraySnapshot())
	defer a.tray.Close()

	if inst != nil {
		inst.WatchWake(a.showFromTray)
	}

	// Every launch checks GitHub for a newer release and installs it before the app can be used.
	a.startUpdateCheck()

	stopTick := make(chan struct{})
	defer close(stopTick)
	go func() {
		ticker := time.NewTicker(statusPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopTick:
				return
			case <-ticker.C:
				st := a.eng.Status()
				a.applyPolledStatus(st)
				if a.tray != nil {
					a.tray.SetStatus(traySnapshotFromStatus(st))
				}
				if !a.hidden.Load() {
					w.Invalidate()
				}
			}
		}
	}()

	var ops op.Ops
	var winConfigured bool
	for {
		switch e := w.Event().(type) {
		case app.Win32ViewEvent:
			if e.Valid() {
				hwnd := e.HWND
				a.setHWND(hwnd)
				if !winConfigured {
					winConfigured = true
					w.Run(func() {
						configureNativeWindow(hwnd)
					})
					if StartInTray {
						// Started by "Start with Windows": stay in the tray until opened.
						a.hidden.Store(true)
						a.balloonShown.Store(true)
						w.Run(func() { hideNativeWindow(hwnd) })
					}
				}
			} else {
				a.setHWND(0)
			}
		case *app.ClosingEvent:
			if !a.quitRequested.Load() {
				e.Abort()
				a.hidden.Store(true)
				go a.hideToTray()
			}
		case app.DestroyEvent:
			return e.Err
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			a.layout(gtx)
			e.Frame(gtx.Ops)
		}
	}
}

func (a *App) setHWND(hwnd uintptr) {
	a.hwndMu.Lock()
	a.hwnd = hwnd
	a.hwndMu.Unlock()
}

func (a *App) getHWND() uintptr {
	a.hwndMu.Lock()
	defer a.hwndMu.Unlock()
	return a.hwnd
}

func traySnapshotFromStatus(st model.EngineStatus) trayStatusSnapshot {
	return trayStatusSnapshot{
		Running:     st.Running,
		Starting:    st.Starting,
		Elevated:    st.Elevated,
		ActiveLinks: st.ActiveInterfaces,
		TotalLinks:  len(st.Adapters),
	}
}

func (a *App) currentTraySnapshot() trayStatusSnapshot {
	return traySnapshotFromStatus(a.eng.Status())
}

func (a *App) hideToTray() {
	a.hidden.Store(true)
	hwnd := a.getHWND()
	if hwnd != 0 {
		a.win.Run(func() {
			hideNativeWindow(hwnd)
		})
	} else {
		a.win.Perform(system.ActionMinimize)
	}
	if a.tray != nil && !a.balloonShown.Swap(true) {
		st := a.eng.Status()
		if st.Running {
			a.tray.ShowBalloon(
				"NetCombine is running in the background",
				"Multi-WAN combining stays active in the system tray. Click the icon to reopen or right-click to Exit.",
			)
		} else {
			a.tray.ShowBalloon(
				"NetCombine moved to the system tray",
				"NetCombine stays ready in the background. Click the icon to reopen or right-click to Exit.",
			)
		}
	}
}

func (a *App) showFromTray() {
	a.hidden.Store(false)
	hwnd := a.getHWND()
	if hwnd != 0 {
		a.win.Run(func() {
			showAndFocusNativeWindow(hwnd)
		})
	}
	a.win.Perform(system.ActionRaise)
	a.refreshStatus()
	a.win.Invalidate()
}

// StartInTray makes the window start hidden in the tray (set by the --tray flag).
var StartInTray bool

// toggleAutoStart turns "Start with Windows" on or off from the tray menu.
func (a *App) toggleAutoStart() {
	var err error
	if autostart.Enabled() {
		err = autostart.Disable()
	} else {
		exe, xerr := os.Executable()
		if xerr != nil {
			err = xerr
		} else {
			err = autostart.Enable(exe)
		}
	}
	if err != nil {
		a.setUIError("Start with Windows: " + err.Error())
		if a.eng != nil {
			a.eng.Log("error", "Start with Windows: "+err.Error())
		}
	}
}

func (a *App) quitApp() {
	a.quitRequested.Store(true)
	a.hidden.Store(false)
	if a.tray != nil {
		a.tray.Close()
	}
	a.win.Perform(system.ActionClose)
}

func (a *App) toggleCombine() {
	st := a.eng.Status()
	if st.Starting || (!st.Running && (!st.Elevated || st.ActiveInterfaces == 0)) {
		return
	}
	if !st.Running && a.updateBlocking() {
		return // a required update must be installed first
	}
	a.setUIError("")
	running := st.Running
	a.mu.Lock()
	if running {
		a.connectAnimAt = time.Time{}
	} else {
		a.connectAnimAt = time.Now()
	}
	a.mu.Unlock()
	if !a.hidden.Load() {
		a.win.Invalidate()
	}
	go func() {
		var err error
		if running {
			err = a.eng.Stop()
		} else {
			err = a.eng.Start()
		}
		if err != nil {
			a.setUIError(err.Error())
		}
		a.refreshStatus()
		if a.tray != nil {
			a.tray.SetStatus(a.currentTraySnapshot())
		}
		if !a.hidden.Load() {
			a.win.Invalidate()
		}
	}()
}

func (a *App) refreshStatus() {
	a.applyPolledStatus(a.eng.Status())
}

func (a *App) applyPolledStatus(st model.EngineStatus) {
	a.mu.Lock()
	if !st.Running && a.status.Running {
		a.peakRxMbps = 0
		a.peakTxMbps = 0
	}
	a.status = st
	if st.TotalRxMbps > a.peakRxMbps {
		a.peakRxMbps = st.TotalRxMbps
	}
	if st.TotalTxMbps > a.peakTxMbps {
		a.peakTxMbps = st.TotalTxMbps
	}
	a.mu.Unlock()
}

func (a *App) snapshotStatus() (model.EngineStatus, float64, float64, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status, a.peakRxMbps, a.peakTxMbps, a.uiError
}

func (a *App) setUIError(msg string) {
	a.mu.Lock()
	a.uiError = msg
	a.mu.Unlock()
	a.win.Invalidate()
}

func (a *App) layout(gtx layout.Context) layout.Dimensions {
	a.anim.begin(gtx.Now)

	// Fill background
	paint.FillShape(gtx.Ops, colBg, clip.Rect{Max: gtx.Constraints.Max}.Op())

	st, peakRx, peakTx, uiErr := a.snapshotStatus()
	a.handleTopActions(gtx, st)

	a.mu.Lock()
	connAt := a.connectAnimAt
	holdOrb := !connAt.IsZero() && gtx.Now.Sub(connAt) < 850*time.Millisecond
	if holdOrb && !st.Starting && !st.Running && (st.LastError != "" || uiErr != "") {
		holdOrb = false
		a.connectAnimAt = time.Time{}
		connAt = time.Time{}
	}
	a.mu.Unlock()

	// Crossfade + short rise whenever the view flips between the GO screen and the dashboard.
	showDash := st.Running && !holdOrb
	if showDash != a.lastShowDash {
		a.lastShowDash = showDash
		a.anim.set(keyScreenFade, 0)
	}
	fade := a.anim.to(keyScreenFade, 1, 0.11)

	goAnimating := false
	dims := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return a.layoutTopChrome(gtx, st)
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if a.updateBlocking() {
				return a.layoutUpdateScreen(gtx)
			}
			if fade < 0.999 {
				defer paint.PushOpacity(gtx.Ops, float32(fade)).Pop()
				defer op.Offset(image.Pt(0, int(float64(gtx.Dp(10))*(1-fade)))).Push(gtx.Ops).Pop()
			}
			// Screen 1: GO start screen, animated until combining is running.
			if !showDash {
				if !connAt.IsZero() && (st.Running || st.Starting || holdOrb) {
					st.Starting = true
					if st.Running || st.PreflightStage == "" {
						st.PreflightStage = "Connecting active links..."
					}
				}
				goAnimating = st.Elevated && (st.ActiveInterfaces > 0 || st.Starting)
				return a.layoutGoScreen(gtx, st, uiErr)
			}
			a.mu.Lock()
			a.connectAnimAt = time.Time{}
			a.mu.Unlock()

			// Screen 2: Full active combining dashboard (fixed non-scrolling layout)
			return layout.Inset{Top: 12, Bottom: 12, Left: 14, Right: 14}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				var kids []layout.FlexChild
				if st.LastError != "" || uiErr != "" {
					kids = append(kids,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return a.layoutErrorBanner(gtx, st, uiErr)
						}),
						layout.Rigid(layout.Spacer{Height: 8}.Layout),
					)
				}
				kids = append(kids,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return a.layoutHeroRow(gtx, st, peakRx, peakTx)
					}),
					layout.Rigid(layout.Spacer{Height: 9}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return a.layoutAdaptersSection(gtx, st)
					}),
					layout.Rigid(layout.Spacer{Height: 9}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return a.layoutTopAppsSection(gtx, st)
					}),
				)
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
			})
		}),
	)

	// Request the next frame only while something is moving. An empty InvalidateCmd is
	// paced to the display's vsync (60/120/144 Hz) instead of a fixed 16 ms timer, which
	// beat against the refresh rate and caused visible judder.
	if !a.hidden.Load() && (goAnimating || a.anim.active) {
		gtx.Execute(op.InvalidateCmd{})
	}
	return dims
}

// hov returns the eased hover amount for a clickable.
func (a *App) hov(btn *widget.Clickable) float64 {
	return a.anim.to(btn, b2f(btn.Hovered()), 0.07)
}

func (a *App) layoutTopChrome(gtx layout.Context, st model.EngineStatus) layout.Dimensions {
	if a.btnMinimize.Clicked(gtx) {
		a.win.Perform(system.ActionMinimize)
	}
	if a.btnClose.Clicked(gtx) {
		a.hidden.Store(true)
		go a.hideToTray()
	}

	barH := gtx.Dp(38)
	barBg := color.NRGBA{R: 11, G: 11, B: 14, A: 255}

	pillDot := colIdleDot
	pillText := fmt.Sprintf("Ready • %d %s", st.ActiveInterfaces, plural(st.ActiveInterfaces, "Link", "Links"))
	pillFg := colMuted
	pillBg := colSurface
	if !st.Elevated {
		pillDot = colAmber
		pillText = "Admin Required"
		pillFg = colAmber
		pillBg = colAmberSoft
	} else if st.Starting {
		pillDot = colRx
		pillText = "Connecting"
		pillFg = colRx
		pillBg = colRxBg
	} else if st.Running {
		pillDot = colGreen
		pillText = fmt.Sprintf("%d/%d Links Active", st.ActiveInterfaces, len(st.Adapters))
		pillFg = colGreen
		pillBg = colGreenBg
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
											lp := gtx.Dp(20)
											gtx.Constraints.Min = image.Pt(lp, lp)
											gtx.Constraints.Max = image.Pt(lp, lp)
											return widget.Image{Src: a.logoOp, Fit: widget.Contain}.Layout(gtx)
										}),
										layout.Rigid(layout.Spacer{Width: 9}.Layout),
										layout.Rigid(func(gtx layout.Context) layout.Dimensions {
											t := material.Body2(a.th, "NetCombine")
											t.TextSize = 13
											t.Color = colText
											t.Font.Weight = font.Bold
											return t.Layout(gtx)
										}),
										layout.Rigid(layout.Spacer{Width: 6}.Layout),
										layout.Rigid(func(gtx layout.Context) layout.Dimensions {
											t := material.Body2(a.th, "v"+version.Version)
											t.TextSize = 11
											t.Color = colMuted
											return t.Layout(gtx)
										}),
										layout.Rigid(layout.Spacer{Width: 10}.Layout),
										layout.Rigid(func(gtx layout.Context) layout.Dimensions {
											return drawBox(gtx, pillBg, colBorder, 12, layout.Inset{Top: 3, Bottom: 3, Left: 8, Right: 10}, func(gtx layout.Context) layout.Dimensions {
												return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
													layout.Rigid(func(gtx layout.Context) layout.Dimensions {
														return drawCircle(gtx, 6, pillDot)
													}),
													layout.Rigid(layout.Spacer{Width: 6}.Layout),
													layout.Rigid(func(gtx layout.Context) layout.Dimensions {
														s := material.Body2(a.th, pillText)
														s.TextSize = 10.5
														s.Color = pillFg
														s.Font.Weight = font.SemiBold
														return s.Layout(gtx)
													}),
												)
											})
										}),
									)
								})
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return drawMinimizeButton(gtx, &a.btnMinimize, a.hov(&a.btnMinimize))
							}),
							layout.Rigid(layout.Spacer{Width: 4}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return drawCloseButton(gtx, &a.btnClose, a.hov(&a.btnClose))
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

func (a *App) layoutGoScreen(gtx layout.Context, st model.EngineStatus, uiErr string) layout.Dimensions {
	tSec := gtx.Now.Sub(a.animStart).Seconds()
	// While connecting the orb shows its animated comets; it only looks disabled when
	// starting is impossible (clicks while starting are ignored by toggleCombine).
	orbDisabled := !st.Elevated || (st.ActiveInterfaces == 0 && !st.Starting)
	startMix := a.anim.to(keyOrbStart, b2f(st.Starting), 0.16)
	eqMix := a.anim.to(keyModeEqual, b2f(st.Mode == model.ModeEqual), 0.08)
	isEqual := st.Mode == model.ModeEqual

	return layout.UniformInset(18).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return a.layoutErrorBanner(gtx, st, uiErr)
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return drawGoOrb(gtx, a.th, &a.btnPower, tSec, a.hov(&a.btnPower), startMix, orbDisabled)
						}),
						layout.Rigid(layout.Spacer{Height: 14}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							statusTxt := fmt.Sprintf("%d Active %s Ready", st.ActiveInterfaces, plural(st.ActiveInterfaces, "Connection", "Connections"))
							statusCol := colMuted
							if !st.Elevated {
								statusTxt = "Administrator access is needed to create the virtual adapter"
								statusCol = colAmber
							} else if st.Starting {
								statusTxt = st.PreflightStage
								if statusTxt == "" {
									statusTxt = "Initializing Wintun & adapters..."
								}
								statusCol = colRx
							} else if st.ActiveInterfaces == 0 {
								statusTxt = "Connect an internet adapter to begin"
								statusCol = colRedText
							}
							lbl := material.Body1(a.th, statusTxt)
							lbl.TextSize = 14
							lbl.Color = statusCol
							lbl.Font.Weight = font.SemiBold
							return lbl.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							if st.Elevated {
								return layout.Dimensions{}
							}
							return layout.Inset{Top: 12}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								label := "Restart as Administrator"
								if a.elevating.Load() {
									label = "Waiting for permission..."
								}
								return drawActionButton(gtx, a.th, &a.btnAdmin, label, colAmberBg, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, a.elevating.Load(), a.hov(&a.btnAdmin))
							})
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							if len(st.Adapters) == 0 {
								return layout.Dimensions{}
							}
							var chips []layout.FlexChild
							shown := 0
							for _, ad := range st.Adapters {
								if !ad.Config.Enabled {
									continue
								}
								if shown >= 4 {
									break
								}
								dotCol := adapterColor(ad.Info.Kind)
								if !ad.Healthy {
									dotCol = colAmber
								}
								name := ad.Info.Name
								detail := ""
								if ad.Healthy && ad.LatencyMs >= 0 {
									detail = fmt.Sprintf("%d ms", ad.LatencyMs)
								} else if !ad.Healthy {
									detail = "offline"
								}
								if shown > 0 {
									chips = append(chips, layout.Rigid(layout.Spacer{Width: 8}.Layout))
								}
								chips = append(chips, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return drawBox(gtx, colInner, colBorder, 8, layout.Inset{Top: 4, Bottom: 4, Left: 9, Right: 10}, func(gtx layout.Context) layout.Dimensions {
										return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return drawCircle(gtx, 7, dotCol)
											}),
											layout.Rigid(layout.Spacer{Width: 6}.Layout),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												l := material.Body2(a.th, name)
												l.TextSize = 11.5
												l.Color = colText
												l.Font.Weight = font.SemiBold
												return l.Layout(gtx)
											}),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												if detail == "" {
													return layout.Dimensions{}
												}
												return layout.Inset{Left: 6}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
													l := material.Body2(a.th, detail)
													l.TextSize = 11
													l.Color = colMuted
													return l.Layout(gtx)
												})
											}),
										)
									})
								}))
								shown++
							}
							if len(chips) == 0 {
								return layout.Dimensions{}
							}
							return layout.Inset{Top: 12}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Alignment: layout.Middle}.Layout(gtx, chips...)
							})
						}),
						layout.Rigid(layout.Spacer{Height: 16}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return drawModeSwitch(gtx, a.th, &a.btnModeEqual, &a.btnModeAuto, eqMix, a.hov(&a.btnModeEqual), a.hov(&a.btnModeAuto))
						}),
						layout.Rigid(layout.Spacer{Height: 8}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							hint := "Auto scales traffic share by link speed"
							if isEqual {
								hint = "Equal divides traffic share evenly across links"
							}
							l := material.Body2(a.th, hint)
							l.TextSize = 11.5
							l.Color = colMuted
							return l.Layout(gtx)
						}),
					)
				})
			}),
		)
	})
}

func (a *App) handleTopActions(gtx layout.Context, st model.EngineStatus) {
	if a.btnAdmin.Clicked(gtx) && a.elevating.CompareAndSwap(false, true) {
		// The UAC consent prompt blocks the calling thread, so never run it on the UI goroutine.
		go func() {
			defer func() {
				a.elevating.Store(false)
				a.win.Invalidate()
			}()
			if a.inst != nil {
				a.inst.Release()
				a.inst = nil
			}
			if err := netwin.RelaunchElevated(); err != nil {
				if inst, ok, _ := netwin.AcquireSingleInstance(); ok {
					a.inst = inst
					inst.WatchWake(a.showFromTray)
				}
				a.setUIError("Elevation cancelled or failed: " + err.Error())
				return
			}
			a.quitApp()
		}()
	}

	if a.btnModeEqual.Clicked(gtx) && st.Mode != model.ModeEqual {
		a.eng.SetMode(model.ModeEqual)
		a.refreshStatus()
		a.win.Invalidate()
	}

	if a.btnModeAuto.Clicked(gtx) && st.Mode != model.ModeAuto {
		a.eng.SetMode(model.ModeAuto)
		a.refreshStatus()
		a.win.Invalidate()
	}

	if a.btnPower.Clicked(gtx) {
		a.toggleCombine()
	}
}

func (a *App) layoutErrorBanner(gtx layout.Context, st model.EngineStatus, uiErr string) layout.Dimensions {
	msg := st.LastError
	if msg == "" {
		msg = uiErr
	}
	if msg == "" {
		return layout.Dimensions{}
	}
	msg = sentenceCase(msg)
	return layout.N.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min.X = 0
		return drawBox(gtx, colRedBg, color.NRGBA{R: 239, G: 68, B: 68, A: 90}, 10, layout.Inset{Top: 9, Bottom: 9, Left: 12, Right: 14}, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return drawCircle(gtx, 7, colRedText)
				}),
				layout.Rigid(layout.Spacer{Width: 9}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := material.Body2(a.th, msg)
					lbl.Color = color.NRGBA{R: 252, G: 165, B: 165, A: 255}
					lbl.TextSize = 12
					lbl.Font.Weight = font.Medium
					lbl.MaxLines = 2
					return lbl.Layout(gtx)
				}),
			)
		})
	})
}

// sentenceCase capitalises the first letter of an engine error for display.
func sentenceCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (a *App) layoutHeroRow(gtx layout.Context, st model.EngineStatus, peakRx, peakTx float64) layout.Dimensions {
	heroH := gtx.Dp(122)
	return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Start}.Layout(gtx,
		layout.Flexed(0.46, func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y = heroH
			gtx.Constraints.Max.Y = heroH
			return a.layoutControlCard(gtx, st)
		}),
		layout.Rigid(layout.Spacer{Width: 12}.Layout),
		layout.Flexed(0.54, func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y = heroH
			gtx.Constraints.Max.Y = heroH
			return a.layoutTelemetryCard(gtx, st, peakRx, peakTx)
		}),
	)
}

func (a *App) layoutControlCard(gtx layout.Context, st model.EngineStatus) layout.Dimensions {
	cardBorder := colBorder
	if st.Running {
		cardBorder = colBorderOn
	}
	eqMix := a.anim.to(keyModeEqual, b2f(st.Mode == model.ModeEqual), 0.08)
	return drawFillBox(gtx, colSurface, cardBorder, 13, layout.Inset{Top: 13, Bottom: 12, Left: 15, Right: 15}, func(gtx layout.Context) layout.Dimensions {
		dotCol := colIdleDot
		title := "Ready to Combine"
		isEqual := st.Mode == model.ModeEqual
		modeDesc := "Shares traffic by link speed & latency"
		if isEqual {
			modeDesc = "Splits traffic evenly across links"
		}

		meta := fmt.Sprintf("%d active %s ready", st.ActiveInterfaces, plural(st.ActiveInterfaces, "link", "links"))
		if !st.Elevated {
			meta = "Administrator privileges required"
		}
		btnText := "Start Combining"
		btnBg := colPrimary
		btnFg := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		btnDisabled := !st.Elevated || st.ActiveInterfaces == 0

		if st.Running {
			dotCol = colGreen
			title = "Combining Active"
			meta = fmt.Sprintf("%d of %d links combined", st.ActiveInterfaces, len(st.Adapters))
			btnText = "Stop Combining"
			btnBg = colRed
			btnDisabled = false
		} else if st.Starting {
			dotCol = colAmber
			title = "Starting Combiner..."
			if st.PreflightStage != "" {
				meta = st.PreflightStage
			} else {
				meta = "Checking links..."
			}
			btnText = "Starting..."
			btnDisabled = true
		}

		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return drawCircle(gtx, 9, dotCol)
							}),
							layout.Rigid(layout.Spacer{Width: 10}.Layout),
							layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										t := material.Body1(a.th, title)
										t.TextSize = 15.5
										t.Font.Weight = font.Bold
										t.MaxLines = 1
										return t.Layout(gtx)
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										m := material.Body2(a.th, meta)
										m.TextSize = 11.5
										m.Color = colMuted
										m.MaxLines = 1
										return m.Layout(gtx)
									}),
								)
							}),
						)
					}),
					layout.Rigid(layout.Spacer{Width: 10}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if !st.Elevated {
							return drawActionButton(gtx, a.th, &a.btnAdmin, "Restart as Admin", colAmberBg, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, a.elevating.Load(), a.hov(&a.btnAdmin))
						}
						return drawActionButton(gtx, a.th, &a.btnPower, btnText, btnBg, btnFg, btnDisabled, a.hov(&a.btnPower))
					}),
				)
			}),
			layout.Flexed(1, layout.Spacer{}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return drawDivider(gtx, colBorder)
			}),
			layout.Flexed(1, layout.Spacer{}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								l := material.Body2(a.th, "LOAD BALANCING")
								l.TextSize = 10
								l.Color = colMuted
								l.Font.Weight = font.Bold
								return l.Layout(gtx)
							}),
							layout.Rigid(layout.Spacer{Height: 3}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								d := material.Body2(a.th, modeDesc)
								d.TextSize = 12
								d.Color = colText
								d.MaxLines = 1
								return d.Layout(gtx)
							}),
						)
					}),
					layout.Rigid(layout.Spacer{Width: 10}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return drawModeSwitch(gtx, a.th, &a.btnModeEqual, &a.btnModeAuto, eqMix, a.hov(&a.btnModeEqual), a.hov(&a.btnModeAuto))
					}),
				)
			}),
		)
	})
}

func (a *App) layoutTelemetryCard(gtx layout.Context, st model.EngineStatus, peakRx, peakTx float64) layout.Dimensions {
	// Numbers change once per poll instead of rolling every frame toward the next value.
	rx, tx := st.TotalRxMbps, st.TotalTxMbps
	return drawFillBox(gtx, colSurface, colBorder, 13, layout.Inset{Top: 14, Bottom: 14, Left: 18, Right: 18}, func(gtx layout.Context) layout.Dimensions {
		dotCol := colIdleDot
		linkLbl := "Idle"
		linkCol := colMuted
		if st.Running {
			dotCol = colGreen
			linkLbl = "Up " + formatUptime(st.UptimeSec)
			linkCol = colGreen
		}

		// Center the KPI row vertically: the card is stretched to match the control card.
		return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return a.layoutTelemetryRow(gtx, st, rx, tx, peakRx, peakTx, dotCol, linkLbl, linkCol)
		})
	})
}

func (a *App) layoutTelemetryRow(gtx layout.Context, st model.EngineStatus, rx, tx, peakRx, peakTx float64, dotCol color.NRGBA, linkLbl string, linkCol color.NRGBA) layout.Dimensions {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1.0, func(gtx layout.Context) layout.Dimensions {
			return a.layoutHeroKPI(gtx, "DOWNLOAD", formatMbps(rx), "Peak "+formatMbps(peakRx), colRx, colMuted)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Left: 14, Right: 14}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return drawVerticalDivider(gtx, 72, colBorder)
			})
		}),
		layout.Flexed(1.0, func(gtx layout.Context) layout.Dimensions {
			return a.layoutHeroKPI(gtx, "UPLOAD", formatMbps(tx), "Peak "+formatMbps(peakTx), colTx, colMuted)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Left: 14, Right: 14}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return drawVerticalDivider(gtx, 72, colBorder)
			})
		}),
		layout.Flexed(0.92, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					l := material.Body2(a.th, "SESSION")
					l.TextSize = 10
					l.Color = colMuted
					l.Font.Weight = font.Bold
					return l.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Height: 6}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					v := material.H5(a.th, fmt.Sprintf("%d %s", st.ActiveConns, plural(int(st.ActiveConns), "Flow", "Flows")))
					v.TextSize = 21
					v.Color = colText
					v.Font.Weight = font.ExtraBold
					v.MaxLines = 1
					return v.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Height: 8}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return drawCircle(gtx, 7, dotCol)
						}),
						layout.Rigid(layout.Spacer{Width: 6}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							s := material.Body2(a.th, linkLbl)
							s.TextSize = 11.5
							s.Color = linkCol
							s.Font.Weight = font.SemiBold
							return s.Layout(gtx)
						}),
					)
				}),
			)
		}),
	)
}

func (a *App) layoutHeroKPI(gtx layout.Context, title, value, sub string, valCol, subCol color.NRGBA) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			l := material.Body2(a.th, title)
			l.TextSize = 10
			l.Color = colMuted
			l.Font.Weight = font.Bold
			return l.Layout(gtx)
		}),
		layout.Rigid(layout.Spacer{Height: 6}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			v := material.H5(a.th, value)
			v.TextSize = 21
			v.Color = valCol
			v.Font.Weight = font.ExtraBold
			v.MaxLines = 1
			return v.Layout(gtx)
		}),
		layout.Rigid(layout.Spacer{Height: 8}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			s := material.Body2(a.th, sub)
			s.TextSize = 11.5
			s.Color = subCol
			s.Font.Weight = font.Medium
			s.MaxLines = 1
			return s.Layout(gtx)
		}),
	)
}

func (a *App) layoutAdaptersSection(gtx layout.Context, st model.EngineStatus) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					h := material.Body1(a.th, "Network Connections")
					h.TextSize = 14.5
					h.Font.Weight = font.Bold
					return h.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Width: 8}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return drawPill(gtx, a.th, fmt.Sprintf("%d", len(st.Adapters)), colMuted, colSurface2, colBorder)
				}),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					tip := material.Body2(a.th, "Toggle adapters for instant cutover")
					tip.TextSize = 11
					tip.Color = colMuted
					tip.Alignment = text.End
					return tip.Layout(gtx)
				}),
			)
		}),
		layout.Rigid(layout.Spacer{Height: 6}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			a.pruneAdapterWidgets(st.Adapters)
			if len(st.Adapters) == 0 {
				return drawBox(gtx, colSurface, colBorder, 12, layout.UniformInset(16), func(gtx layout.Context) layout.Dimensions {
					lbl := material.Body2(a.th, "No active adapters detected.")
					lbl.Color = colMuted
					return lbl.Layout(gtx)
				})
			}

			cols := len(st.Adapters)
			if cols < 1 {
				cols = 1
			}
			if cols > 4 {
				cols = 4
			}
			if gtx.Constraints.Max.X < gtx.Dp(620) {
				cols = 1
			} else if gtx.Constraints.Max.X < gtx.Dp(860) && cols > 2 {
				cols = 2
			}
			gap := gtx.Dp(12)
			cardW := (gtx.Constraints.Max.X - gap*(cols-1)) / cols
			maxCards := len(st.Adapters)
			if maxCards > cols {
				maxCards = cols
			}

			cardH := gtx.Dp(132)
			var rowKids []layout.FlexChild
			for idx := 0; idx < maxCards; idx++ {
				adapter := st.Adapters[idx]
				rowKids = append(rowKids, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.X = cardW
					gtx.Constraints.Max.X = cardW
					gtx.Constraints.Min.Y = cardH
					return a.layoutAdapterCard(gtx, adapter)
				}))
				if idx < maxCards-1 {
					rowKids = append(rowKids, layout.Rigid(layout.Spacer{Width: 12}.Layout))
				}
			}
			return layout.Flex{Alignment: layout.Start}.Layout(gtx, rowKids...)
		}),
	)
}

// pruneAdapterWidgets drops widget state for adapters that disappeared. It runs on the
// UI goroutine, the only goroutine that touches a.adapters.
func (a *App) pruneAdapterWidgets(list []model.AdapterState) {
	if len(a.adapters) <= len(list) {
		present := 0
		for _, ad := range list {
			if _, ok := a.adapters[ad.Info.IfIndex]; ok {
				present++
			}
		}
		if present == len(a.adapters) {
			return
		}
	}
	seen := make(map[uint32]bool, len(list))
	for _, ad := range list {
		seen[ad.Info.IfIndex] = true
	}
	for idx := range a.adapters {
		if !seen[idx] {
			delete(a.adapters, idx)
			for _, f := range []string{"rx", "tx", "share", "on"} {
				a.anim.forget(adapterAnimKey{f, idx})
			}
		}
	}
}

// applyAdapterToggle applies an adapter on/off change in the background: disabling closes
// every flow on that adapter, which must not stall the UI. Rapid clicks coalesce, and the
// most recent choice always wins.
func (a *App) applyAdapterToggle(idx uint32, cfg model.AdapterConfig) {
	a.toggleMu.Lock()
	a.toggleWant[idx] = cfg
	a.toggleMu.Unlock()
	go func() {
		a.toggleApply.Lock()
		defer a.toggleApply.Unlock()
		a.toggleMu.Lock()
		want, ok := a.toggleWant[idx]
		delete(a.toggleWant, idx)
		a.toggleMu.Unlock()
		if !ok {
			return
		}
		a.eng.UpdateAdapter(idx, want)
		a.refreshStatus()
		if a.tray != nil {
			a.tray.SetStatus(a.currentTraySnapshot())
		}
		if !a.hidden.Load() {
			a.win.Invalidate()
		}
	}()
}

func (a *App) getAdapterWidgets(ad model.AdapterState) *adapterWidgets {
	aw, ok := a.adapters[ad.Info.IfIndex]
	if !ok {
		aw = &adapterWidgets{}
		aw.toggle.Value = ad.Config.Enabled
		a.adapters[ad.Info.IfIndex] = aw
	}
	return aw
}

func (a *App) layoutAdapterCard(gtx layout.Context, ad model.AdapterState) layout.Dimensions {
	aw := a.getAdapterWidgets(ad)

	if aw.toggle.Update(gtx) {
		aw.pending, aw.pendingVal, aw.pendingAt = true, aw.toggle.Value, gtx.Now
		cfg := ad.Config
		cfg.Enabled = aw.toggle.Value
		a.applyAdapterToggle(ad.Info.IfIndex, cfg)
	} else if aw.pending && (ad.Config.Enabled == aw.pendingVal || gtx.Now.Sub(aw.pendingAt) > 3*time.Second) {
		aw.pending = false
	}
	if !aw.pending {
		aw.toggle.Value = ad.Config.Enabled
	}
	// Render the card optimistically in the state the user just chose.
	ad.Config.Enabled = aw.toggle.Value

	idx := ad.Info.IfIndex
	live := ad.Config.Enabled && ad.Healthy
	rxMbps, txMbps := ad.RxMbps, ad.TxMbps
	share := a.anim.to(adapterAnimKey{"share", idx}, ad.EffectiveShare, 0.28)
	onMix := a.anim.to(adapterAnimKey{"on", idx}, b2f(live), 0.12)

	accentCol := adapterColor(ad.Info.Kind)
	enabledMix := b2f(ad.Config.Enabled)
	cardBg := lerpColor(colDisabledBg, colSurface, enabledMix)
	borderCol := lerpColor(colBorder, color.NRGBA{R: accentCol.R, G: accentCol.G, B: accentCol.B, A: 90}, onMix)

	kindBadge := "ETH"
	switch ad.Info.Kind {
	case model.KindWiFi:
		kindBadge = "WIFI"
	case model.KindCellular:
		kindBadge = "4G/5G"
	}
	kindFg := accentCol
	kindBg := adapterTint(ad.Info.Kind)

	healthTxt := "Disabled"
	healthCol := colMuted
	if ad.Config.Enabled {
		if ad.Healthy {
			healthCol = colGreen
			if ad.LatencyMs >= 0 {
				healthTxt = fmt.Sprintf("Online • %dms", ad.LatencyMs)
			} else {
				healthTxt = "Online"
			}
		} else {
			healthCol = colRedText
			healthTxt = "Offline"
		}
	}

	shareColor := lerpColor(colIdleDot, accentCol, onMix)

	return drawBox(gtx, cardBg, borderCol, 13, layout.Inset{Top: 11, Bottom: 11, Left: 14, Right: 14}, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			// Header: badge + name + inline status dot + description + toggle
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return drawBox(gtx, kindBg, colBorder, 8, layout.Inset{Top: 7, Bottom: 7, Left: 9, Right: 9}, func(gtx layout.Context) layout.Dimensions {
							l := material.Body2(a.th, kindBadge)
							l.TextSize = 10
							l.Color = kindFg
							l.Font.Weight = font.ExtraBold
							return l.Layout(gtx)
						})
					}),
					layout.Rigid(layout.Spacer{Width: 10}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										n := material.Body1(a.th, ad.Info.Name)
										n.TextSize = 13.5
										n.Font.Weight = font.Bold
										n.MaxLines = 1
										if !ad.Config.Enabled {
											n.Color = colMuted
										}
										return n.Layout(gtx)
									}),
									layout.Rigid(layout.Spacer{Width: 8}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return drawCircle(gtx, 6, healthCol)
									}),
									layout.Rigid(layout.Spacer{Width: 5}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										h := material.Body2(a.th, healthTxt)
										h.TextSize = 11
										h.Color = healthCol
										h.Font.Weight = font.SemiBold
										return h.Layout(gtx)
									}),
								)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								d := material.Body2(a.th, ad.Info.Description)
								d.TextSize = 11
								d.Color = colMuted
								d.MaxLines = 1
								return d.Layout(gtx)
							}),
						)
					}),
					layout.Rigid(layout.Spacer{Width: 8}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						sw := material.Switch(a.th, &aw.toggle, "Include adapter")
						sw.Color.Enabled = colPrimary
						sw.Color.Disabled = colIdleDot
						sw.Color.Track = color.NRGBA{R: 46, G: 46, B: 56, A: 255}
						return sw.Layout(gtx)
					}),
				)
			}),
			layout.Rigid(layout.Spacer{Height: 10}.Layout),
			// Stats
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return drawBox(gtx, colInner, colBorder, 9, layout.Inset{Top: 7, Bottom: 7, Left: 12, Right: 12}, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1.0, func(gtx layout.Context) layout.Dimensions {
							return a.layoutMiniStat(gtx, "Download", formatMbps(rxMbps), lerpColor(colMuted, colRx, enabledMix))
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Left: 8, Right: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return drawVerticalDivider(gtx, 22, colBorder)
							})
						}),
						layout.Flexed(1.0, func(gtx layout.Context) layout.Dimensions {
							return a.layoutMiniStat(gtx, "Upload", formatMbps(txMbps), lerpColor(colMuted, colTx, enabledMix))
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Left: 8, Right: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return drawVerticalDivider(gtx, 22, colBorder)
							})
						}),
						layout.Flexed(0.65, func(gtx layout.Context) layout.Dimensions {
							return a.layoutMiniStat(gtx, "Flows", fmt.Sprintf("%d", ad.ActiveConns), lerpColor(colMuted, colText, enabledMix))
						}),
					)
				})
			}),
			layout.Rigid(layout.Spacer{Height: 8}.Layout),
			// Share Bar + Transferred
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{}.Layout(gtx,
							layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								l := material.Body2(a.th, "Traffic Share  •  "+formatBytes(ad.RxBytes+ad.TxBytes))
								l.TextSize = 11
								l.Color = colMuted
								return l.Layout(gtx)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								v := material.Body2(a.th, fmt.Sprintf("%.0f%%", share))
								v.TextSize = 11
								v.Color = shareColor
								v.Font.Weight = font.Bold
								return v.Layout(gtx)
							}),
						)
					}),
					layout.Rigid(layout.Spacer{Height: 5}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return drawProgressBar(gtx, share/100.0, 5, colInner, shareColor)
					}),
				)
			}),
		)
	})
}

func (a *App) getAppIcon(exePath string) (paint.ImageOp, bool) {
	if exePath == "" {
		return paint.ImageOp{}, false
	}
	a.iconMu.Lock()
	if op, ok := a.icons[exePath]; ok {
		a.iconMu.Unlock()
		return op, true
	}
	if a.noIcon[exePath] {
		a.iconMu.Unlock()
		return paint.ImageOp{}, false
	}
	a.iconMu.Unlock()

	img := netwin.ExtractExeIcon(exePath)
	a.iconMu.Lock()
	defer a.iconMu.Unlock()
	if img == nil {
		a.noIcon[exePath] = true
		return paint.ImageOp{}, false
	}
	op := paint.NewImageOp(img)
	a.icons[exePath] = op
	return op, true
}

func (a *App) layoutTopAppsSection(gtx layout.Context, st model.EngineStatus) layout.Dimensions {
	return drawFillBox(gtx, colSurface, colBorder, 13, layout.Inset{Top: 10, Bottom: 10, Left: 14, Right: 14}, func(gtx layout.Context) layout.Dimensions {
		var legendKids []layout.FlexChild
		for i, ad := range st.Adapters {
			item := ad
			if i > 0 {
				legendKids = append(legendKids, layout.Rigid(layout.Spacer{Width: 10}.Layout))
			}
			legendKids = append(legendKids, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return drawCircle(gtx, 7, adapterColor(item.Info.Kind))
					}),
					layout.Rigid(layout.Spacer{Width: 5}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						l := material.Body2(a.th, item.Info.Name)
						l.TextSize = 11
						l.Color = colMuted
						return l.Layout(gtx)
					}),
				)
			}))
		}

		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						h := material.Body1(a.th, "Top Apps")
						h.TextSize = 13.5
						h.Font.Weight = font.Bold
						return h.Layout(gtx)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Alignment: layout.Middle, Spacing: layout.SpaceStart}.Layout(gtx, legendKids...)
					}),
				)
			}),
			layout.Rigid(layout.Spacer{Height: 6}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Left: 10, Right: 10, Bottom: 3}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1.3, func(gtx layout.Context) layout.Dimensions {
							l := material.Body2(a.th, "APP")
							l.TextSize = 10
							l.Color = colMuted
							l.Font.Weight = font.Bold
							return l.Layout(gtx)
						}),
						layout.Flexed(0.75, func(gtx layout.Context) layout.Dimensions {
							l := material.Body2(a.th, "DOWNLOAD")
							l.TextSize = 10
							l.Color = colMuted
							l.Font.Weight = font.Bold
							return l.Layout(gtx)
						}),
						layout.Flexed(0.75, func(gtx layout.Context) layout.Dimensions {
							l := material.Body2(a.th, "UPLOAD")
							l.TextSize = 10
							l.Color = colMuted
							l.Font.Weight = font.Bold
							return l.Layout(gtx)
						}),
						layout.Flexed(1.5, func(gtx layout.Context) layout.Dimensions {
							l := material.Body2(a.th, "ADAPTER SHARE")
							l.TextSize = 10
							l.Color = colMuted
							l.Font.Weight = font.Bold
							l.Alignment = text.End
							return l.Layout(gtx)
						}),
					)
				})
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: 1, Bottom: 5}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return drawDivider(gtx, colBorder)
				})
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if len(st.TopApps) == 0 {
					a.appOrder = a.appOrder[:0]
					return layout.Inset{Top: 12, Bottom: 8, Left: 10, Right: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						lbl := material.Body2(a.th, "Waiting for application network traffic...")
						lbl.TextSize = 12
						lbl.Color = colMuted
						return lbl.Layout(gtx)
					})
				}

				rowSep := color.NRGBA{R: 255, G: 255, B: 255, A: 14}
				apps := a.stableTopApps(st.TopApps)
				var rows []layout.FlexChild
				for i, appSt := range apps {
					item := appSt
					rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return a.layoutAppUsageRow(gtx, item)
					}))
					if i < len(apps)-1 {
						rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Left: 10, Right: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return drawDivider(gtx, rowSep)
							})
						}))
					}
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
			}),
		)
	})
}

// stableTopApps keeps the previously displayed order of the top apps unless one clearly
// overtakes another (25% and 0.3 Mbps faster), so rows stop swapping places every poll
// when two apps run at similar speeds.
func (a *App) stableTopApps(apps []model.AppUsageState) []model.AppUsageState {
	prevRank := make(map[string]int, len(a.appOrder))
	for i, n := range a.appOrder {
		prevRank[n] = i
	}
	rate := func(x model.AppUsageState) float64 { return x.RxMbps + x.TxMbps }
	clearlyFaster := func(x, y model.AppUsageState) bool { return rate(x) > rate(y)*1.25+0.3 }
	above := func(x, y model.AppUsageState) bool {
		px, okx := prevRank[x.Name]
		py, oky := prevRank[y.Name]
		if !okx || !oky {
			return false // keep the engine's ranking for newly listed apps
		}
		if px < py {
			return !clearlyFaster(y, x)
		}
		return clearlyFaster(x, y)
	}
	out := append([]model.AppUsageState(nil), apps...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && above(out[j], out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	a.appOrder = a.appOrder[:0]
	for _, x := range out {
		a.appOrder = append(a.appOrder, x.Name)
	}
	return out
}

func (a *App) layoutAppUsageRow(gtx layout.Context, item model.AppUsageState) layout.Dimensions {
	iconOp, hasIcon := a.getAppIcon(item.ExePath)
	initial := "?"
	if len(item.Name) > 0 {
		initial = strings.ToUpper(item.Name[:1])
	}

	return layout.Inset{Top: 7, Bottom: 7, Left: 10, Right: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1.3, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						boxPx := gtx.Dp(24)
						return drawBox(gtx, colSurface2, colBorder, 7, layout.UniformInset(2), func(gtx layout.Context) layout.Dimensions {
							if hasIcon {
								imgW := boxPx - gtx.Dp(4)
								gtx.Constraints.Min = image.Pt(imgW, imgW)
								gtx.Constraints.Max = image.Pt(imgW, imgW)
								return widget.Image{Src: iconOp, Fit: widget.Contain}.Layout(gtx)
							}
							lbl := material.Body2(a.th, initial)
							lbl.TextSize = 10.5
							lbl.Color = colRx
							lbl.Font.Weight = font.ExtraBold
							lbl.Alignment = text.Middle
							gtx.Constraints.Min = image.Pt(gtx.Dp(18), gtx.Dp(18))
							return layout.Center.Layout(gtx, lbl.Layout)
						})
					}),
					layout.Rigid(layout.Spacer{Width: 9}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						n := material.Body2(a.th, item.Name)
						n.TextSize = 12.5
						n.Font.Weight = font.SemiBold
						n.MaxLines = 1
						return n.Layout(gtx)
					}),
				)
			}),
			layout.Flexed(0.75, func(gtx layout.Context) layout.Dimensions {
				dl := material.Body2(a.th, "↓ "+formatMbps(item.RxMbps))
				dl.TextSize = 12
				dl.Color = colRx
				dl.Font.Weight = font.Bold
				return dl.Layout(gtx)
			}),
			layout.Flexed(0.75, func(gtx layout.Context) layout.Dimensions {
				ul := material.Body2(a.th, "↑ "+formatMbps(item.TxMbps))
				ul.TextSize = 12
				ul.Color = colTx
				ul.Font.Weight = font.SemiBold
				return ul.Layout(gtx)
			}),
			layout.Flexed(1.5, func(gtx layout.Context) layout.Dimensions {
				var pctKids []layout.FlexChild
				for i, s := range item.AdapterShares {
					sh := s
					if i > 0 {
						pctKids = append(pctKids, layout.Rigid(layout.Spacer{Width: 6}.Layout))
					}
					pctKids = append(pctKids, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						lbl := material.Body2(a.th, fmt.Sprintf("%.0f%%", sh.Percent))
						lbl.TextSize = 11
						lbl.Color = adapterColor(sh.Kind)
						lbl.Font.Weight = font.Bold
						return lbl.Layout(gtx)
					}))
				}
				pctKids = append(pctKids,
					layout.Rigid(layout.Spacer{Width: 10}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return drawSegmentedTrafficBar(gtx, item.AdapterShares)
					}),
				)
				return layout.Flex{Alignment: layout.Middle, Spacing: layout.SpaceStart}.Layout(gtx, pctKids...)
			}),
		)
	})
}

func (a *App) layoutMiniStat(gtx layout.Context, k, v string, vc color.NRGBA) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			kl := material.Body2(a.th, k)
			kl.TextSize = 10
			kl.Color = colMuted
			return kl.Layout(gtx)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			vl := material.Body1(a.th, v)
			vl.TextSize = 12.5
			vl.Color = vc
			vl.Font.Weight = font.Bold
			return vl.Layout(gtx)
		}),
	)
}

func formatBytes(bytes uint64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	val := float64(bytes)
	u := -1
	for val >= 1024 && u < len(units)-1 {
		val /= 1024.0
		u++
	}
	if val >= 100 {
		return fmt.Sprintf("%.0f %s", val, units[u])
	}
	return fmt.Sprintf("%.1f %s", val, units[u])
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// formatUptime renders a session duration as "45s", "12m 05s" or "3h 07m".
func formatUptime(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	h, m, sd := sec/3600, (sec%3600)/60, sec%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %02ds", m, sd)
	default:
		return fmt.Sprintf("%ds", sd)
	}
}
