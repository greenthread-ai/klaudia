package tui

import "testing"

// Every theme's chrome text must be readable on the theme's own background:
// tool headers and hints are drawn in the lifted muted tone.
func TestThemeChromeTextMeetsContrast(t *testing.T) {
	for _, th := range renderThemes {
		p := th.palette
		if p.muted == "" || p.bg == "" {
			continue
		}
		bg, _ := parseHex(p.bg)
		for _, tc := range []struct {
			what string
			min  float64
		}{{"text", minTextContrast}, {"border", minUIContrast}} {
			got, ok := parseHex(readableOn(p.muted, p.fg, p.bg, tc.min))
			if !ok {
				t.Fatalf("%s: unparsable lifted colour", th.id)
			}
			if c := contrast(got, bg); c < tc.min {
				t.Errorf("%s %s: contrast %.2f, want >= %.1f", th.id, tc.what, c, tc.min)
			}
		}
	}
}

func TestReadableOnKeepsAColourThatAlreadyPasses(t *testing.T) {
	if got := readableOn("#ffffff", "#cccccc", "#000000", minTextContrast); got != "#ffffff" {
		t.Fatalf("readableOn changed a passing colour to %s", got)
	}
	if got := readableOn("9", "#cccccc", "#000000", minTextContrast); got != "9" {
		t.Fatalf("readableOn changed an ANSI index to %s", got)
	}
}
