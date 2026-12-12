package ui

import (
	"context"
	"fmt"
	"image"
	"os"
	"sync"
	"time"

	"netcombine/internal/installer"
	"netcombine/internal/netwin"
	"netcombine/internal/updater"

	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

type updatePhase int

const (
	updNone        updatePhase = iota // up to date, or the check could not reach GitHub
	updChecking                       // asking GitHub for the latest release
	updDownloading                    // downloading and verifying the new version
	updInstalling                     // handing over to the new version
	updFailed                         // the required update could not be installed
)

// updateState drives the mandatory update on launch: when a newer release exists,
// NetCombine installs it before it can be used.
type updateState struct {
	mu       sync.Mutex
	phase    updatePhase
	version  string
	progress float64
	err      string
	rel      *updater.Release
	btnRetry widget.Clickable
}

func (a *App) updatePhase() updatePhase {
	a.upd.mu.Lock()
	defer a.upd.mu.Unlock()
	return a.upd.phase
}

// updateBlocking reports whether the app must not be used yet (checking or updating).
func (a *App) updateBlocking() bool {
	return a.updatePhase() != updNone
}

func (a *App) setUpdate(f func(u *updateState)) {
	a.upd.mu.Lock()
	f(&a.upd)
	a.upd.mu.Unlock()
	a.win.Invalidate()
}

func (a *App) logUpdate(level, msg string) {
	if a.eng != nil {
		a.eng.Log(level, msg)
	}
}

// startUpdateCheck runs on every launch. If GitHub can't be reached the app opens
// normally; a newer release is always installed before the app can be used.
func (a *App) startUpdateCheck() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	updater.CleanupOld(exe)
	a.setUpdate(func(u *updateState) { u.phase = updChecking })
	go func() {
		rel, err := updater.Check(context.Background(), installer.AppVersion, updater.IsInstalled(exe))
		switch {
		case err != nil:
			a.logUpdate("warn", "Update check failed: "+err.Error())
			a.setUpdate(func(u *updateState) { u.phase = updNone })
		case rel == nil:
			a.setUpdate(func(u *updateState) { u.phase = updNone })
		default:
			a.logUpdate("info", fmt.Sprintf("NetCombine %s is available; updating from %s.", rel.Version, installer.AppVersion))
			a.runUpdate(rel, exe)
		}
	}()
}

func (a *App) runUpdate(rel *updater.Release, exe string) {
	a.setUpdate(func(u *updateState) {
		u.phase, u.version, u.progress, u.err, u.rel = updDownloading, rel.Version, 0, "", rel
	})
	fail := func(err error) {
		a.logUpdate("error", "Update to "+rel.Version+" failed: "+err.Error())
		a.setUpdate(func(u *updateState) { u.phase, u.err = updFailed, err.Error() })
		// The app can't be used until the update is installed, so make sure the user sees why
		// (NetCombine may have been started hidden in the tray).
		if a.hidden.Load() {
			a.showFromTray()
		}
	}

	var lastDraw time.Time
	path, err := updater.Download(context.Background(), rel, updater.DownloadDir(), func(p float64) {
		a.upd.mu.Lock()
		a.upd.progress = p
		a.upd.mu.Unlock()
		if time.Since(lastDraw) > 50*time.Millisecond || p >= 1 {
			lastDraw = time.Now()
			a.win.Invalidate()
		}
	})
	if err != nil {
		fail(err)
		return
	}

	a.setUpdate(func(u *updateState) { u.phase, u.progress = updInstalling, 1 })
	// Restore normal Windows networking before the files are replaced.
	if st := a.eng.Status(); st.Running || st.Starting {
		_ = a.eng.Stop()
	}
	// Let the new version become the running instance.
	if a.inst != nil {
		a.inst.Release()
		a.inst = nil
	}
	if err := updater.Apply(path, exe, updater.IsInstalled(exe)); err != nil {
		if inst, ok, _ := netwin.AcquireSingleInstance(); ok {
			a.inst = inst
			inst.WatchWake(a.showFromTray)
		}
		fail(err)
		return
	}
	a.logUpdate("info", "Installing NetCombine "+rel.Version+" and restarting.")
	a.quitApp()
}

func (a *App) handleUpdateActions(gtx layout.Context) {
	if !a.upd.btnRetry.Clicked(gtx) {
		return
	}
	a.upd.mu.Lock()
	rel, phase := a.upd.rel, a.upd.phase
	a.upd.mu.Unlock()
	if phase != updFailed {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if rel == nil {
		a.startUpdateCheck()
		return
	}
	go a.runUpdate(rel, exe)
}

// layoutUpdateScreen replaces the main screen while checking for or installing an update.
func (a *App) layoutUpdateScreen(gtx layout.Context) layout.Dimensions {
	a.handleUpdateActions(gtx)
	a.upd.mu.Lock()
	phase, version, progress, errMsg := a.upd.phase, a.upd.version, a.upd.progress, a.upd.err
	a.upd.mu.Unlock()

	title, sub := "Checking for updates…", "NetCombine "+installer.AppVersion
	subCol := colMuted
	showBar := false
	switch phase {
	case updDownloading:
		title = "Updating to NetCombine " + version
		sub = fmt.Sprintf("Downloading… %d%%", int(progress*100+0.5))
		showBar = true
	case updInstalling:
		title = "Updating to NetCombine " + version
		sub = "Installing… NetCombine will restart in a moment."
		showBar = true
	case updFailed:
		title = "NetCombine " + version + " is required"
		sub = "The update couldn't be installed: " + sentenceCase(errMsg)
		subCol = colRedText
	}

	return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				sz := gtx.Dp(64)
				gtx.Constraints.Min = image.Pt(sz, sz)
				gtx.Constraints.Max = image.Pt(sz, sz)
				return widget.Image{Src: a.logoOp, Fit: widget.Contain}.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: 18}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				l := material.H6(a.th, title)
				l.Color = colText
				l.TextSize = 20
				l.Font.Weight = font.Bold
				return l.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: 8}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Max.X = gtx.Dp(unit.Dp(520))
				l := material.Body2(a.th, sub)
				l.Color = subCol
				l.TextSize = 13
				l.Alignment = text.Middle
				l.MaxLines = 3
				return l.Layout(gtx)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if !showBar {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: 18}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					w := gtx.Dp(360)
					gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
					return drawProgressBar(gtx, progress, 6, colSurface, colRx)
				})
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if phase != updFailed {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: 20}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return drawActionButton(gtx, a.th, &a.upd.btnRetry, "Try again", colPrimary, colText, false, a.hov(&a.upd.btnRetry))
				})
			}),
		)
	})
}
