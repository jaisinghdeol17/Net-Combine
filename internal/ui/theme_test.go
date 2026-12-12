package ui

import (
	"testing"

	"gioui.org/font"
)

func TestDarkThemeLoadsInterFonts(t *testing.T) {
	th := newDarkTheme()
	if th.Face != "Inter" {
		t.Fatalf("expected Inter typeface, got %q", th.Face)
	}
	if th.Shaper == nil {
		t.Fatal("expected initialized text shaper")
	}
	faces, name := loadModernUIFontCollection()
	if name != "Inter" {
		t.Fatalf("unexpected font name: %q", name)
	}
	seen := make(map[font.Weight]bool)
	for _, f := range faces {
		if f.Font.Typeface == "Inter" {
			seen[f.Font.Weight] = true
		}
	}
	for _, w := range []font.Weight{font.Normal, font.Medium, font.SemiBold, font.Bold, font.ExtraBold} {
		if !seen[w] {
			t.Fatalf("expected Inter weight %v to be registered", w)
		}
	}
}
