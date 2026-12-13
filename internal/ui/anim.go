package ui

import (
	"image/color"
	"math"
	"time"
)

// animator eases displayed values toward their targets with frame-rate independent
// exponential smoothing. It is only touched from the UI (frame) goroutine.
//
// Each frame calls begin(gtx.Now); every to() that has not yet settled marks the frame
// active, and the caller then requests exactly one more vsync-paced frame. Once every
// value has settled no further frames are requested, so an idle window costs no CPU.
type animator struct {
	vals   map[any]float64
	last   time.Time
	dt     float64
	active bool
}

func newAnimator() *animator {
	return &animator{vals: make(map[any]float64)}
}

// maxFrameStep caps the step taken after a long gap between frames (data-driven
// redraws arrive once a second), so the first frame of a transition doesn't jump.
const maxFrameStep = 1.0 / 30.0

func (an *animator) begin(now time.Time) {
	if an.last.IsZero() {
		an.dt = 0
	} else {
		an.dt = math.Min(math.Max(now.Sub(an.last).Seconds(), 0), maxFrameStep)
	}
	an.last = now
	an.active = false
}

// to moves the value stored under key toward target with time constant tau (seconds)
// and returns the value to draw this frame. A key seen for the first time starts at target.
func (an *animator) to(key any, target, tau float64) float64 {
	v, ok := an.vals[key]
	if !ok {
		an.vals[key] = target
		return target
	}
	if v == target {
		return v
	}
	v += (target - v) * (1 - math.Exp(-an.dt/tau))
	if math.Abs(target-v) <= 0.001*math.Max(1, math.Abs(target)) {
		v = target
	} else {
		an.active = true
	}
	an.vals[key] = v
	return v
}

// set jumps key to v immediately (used to restart a transition from a known point).
func (an *animator) set(key any, v float64) {
	an.vals[key] = v
}

// forget drops a key so its next use starts fresh at its target.
func (an *animator) forget(key any) {
	delete(an.vals, key)
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func lerpF(a, b, t float64) float64 { return a + (b-a)*t }

// lerpColor blends two colours channel by channel; t is clamped to [0,1].
func lerpColor(a, b color.NRGBA, t float64) color.NRGBA {
	t = math.Max(0, math.Min(1, t))
	mix := func(x, y uint8) uint8 { return uint8(math.Round(lerpF(float64(x), float64(y), t))) }
	return color.NRGBA{R: mix(a.R, b.R), G: mix(a.G, b.G), B: mix(a.B, b.B), A: mix(a.A, b.A)}
}

// withAlpha scales a colour's alpha by f in [0,1].
func withAlpha(c color.NRGBA, f float64) color.NRGBA {
	c.A = uint8(math.Round(float64(c.A) * math.Max(0, math.Min(1, f))))
	return c
}

// easeOutCubic maps linear progress t in [0,1] to a decelerating curve.
func easeOutCubic(t float64) float64 {
	t = math.Max(0, math.Min(1, t))
	inv := 1 - t
	return 1 - inv*inv*inv
}
