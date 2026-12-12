package ui

import (
	"testing"
	"time"

	"netcombine/internal/model"
)

func TestAnimatorEasesAndSettles(t *testing.T) {
	an := newAnimator()
	now := time.Unix(0, 0)
	an.begin(now)
	if v := an.to("k", 10, 0.1); v != 10 {
		t.Fatalf("first use should start at target, got %v", v)
	}
	if an.active {
		t.Fatal("settled value must not request frames")
	}

	// Retarget: value moves toward 20 a little each frame, never overshooting.
	prev := 10.0
	for i := 0; i < 400; i++ {
		now = now.Add(16 * time.Millisecond)
		an.begin(now)
		v := an.to("k", 20, 0.1)
		if v < prev || v > 20 {
			t.Fatalf("frame %d: value %v not monotonic toward 20 (prev %v)", i, v, prev)
		}
		prev = v
		if v == 20 {
			if an.active {
				t.Fatal("reached target but still active")
			}
			return
		}
		if !an.active {
			t.Fatal("moving value must keep requesting frames")
		}
	}
	t.Fatalf("value never settled, last %v", prev)
}

func TestAnimatorCapsLongFrameGaps(t *testing.T) {
	an := newAnimator()
	now := time.Unix(0, 0)
	an.begin(now)
	an.set("k", 0)
	// A 5 s gap (window hidden, then shown) must not jump straight to the target.
	an.begin(now.Add(5 * time.Second))
	if v := an.to("k", 1, 0.1); v >= 0.5 {
		t.Fatalf("long gap jumped too far: %v", v)
	}
}

func TestStableTopAppsKeepsOrderUnlessClearlyFaster(t *testing.T) {
	a := &App{}
	app := func(name string, mbps float64) model.AppUsageState {
		return model.AppUsageState{Name: name, RxMbps: mbps}
	}

	got := a.stableTopApps([]model.AppUsageState{app("Chrome", 10), app("Steam", 9)})
	if got[0].Name != "Chrome" {
		t.Fatalf("initial order should follow engine ranking, got %v", got[0].Name)
	}

	// Steam is now slightly faster: rows should not swap.
	got = a.stableTopApps([]model.AppUsageState{app("Steam", 10.5), app("Chrome", 10)})
	if got[0].Name != "Chrome" {
		t.Fatalf("small lead should not reorder rows, got %v first", got[0].Name)
	}

	// Steam is now clearly faster: it moves up.
	got = a.stableTopApps([]model.AppUsageState{app("Steam", 30), app("Chrome", 10)})
	if got[0].Name != "Steam" {
		t.Fatalf("clear lead should reorder rows, got %v first", got[0].Name)
	}
}
