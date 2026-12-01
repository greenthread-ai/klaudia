package tui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// WCAG 2 contrast minimums: body text (AA), and non-text UI such as borders.
const (
	minTextContrast = 4.5
	minUIContrast   = 3.0
)

// readableOn returns c, or c blended toward toward in small steps until it
// reaches min contrast on bg; toward itself if no blend does. Colours are
// "#rrggbb"; anything else (an ANSI index, "") is returned unchanged, since
// its rendered value is the terminal's to decide.
func readableOn(c, toward, bg string, min float64) string {
	cr, ok1 := parseHex(c)
	tr, ok2 := parseHex(toward)
	br, ok3 := parseHex(bg)
	if !ok1 || !ok2 || !ok3 {
		return c
	}
	if contrast(cr, br) >= min {
		return c
	}
	for step := 1; step <= 20; step++ {
		t := float64(step) / 20
		var mixed [3]float64
		for i := range mixed {
			mixed[i] = cr[i] + (tr[i]-cr[i])*t
		}
		if contrast(mixed, br) >= min {
			return toHex(mixed)
		}
	}
	return toward
}

func parseHex(s string) ([3]float64, bool) {
	var out [3]float64
	s = strings.TrimPrefix(s, "#")
	if len(s) != 6 {
		return out, false
	}
	for i := range out {
		v, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			return out, false
		}
		out[i] = float64(v)
	}
	return out, true
}

func toHex(c [3]float64) string {
	return fmt.Sprintf("#%02x%02x%02x", int(math.Round(c[0])), int(math.Round(c[1])), int(math.Round(c[2])))
}

func luminance(c [3]float64) float64 {
	var l [3]float64
	for i, v := range c {
		v /= 255
		if v <= 0.03928 {
			l[i] = v / 12.92
		} else {
			l[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
}

func contrast(a, b [3]float64) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// mix blends a toward b by t (0..1); either unparsable returns a.
func mix(a, b string, t float64) string {
	ar, ok1 := parseHex(a)
	br, ok2 := parseHex(b)
	if !ok1 || !ok2 {
		return a
	}
	var out [3]float64
	for i := range out {
		out[i] = ar[i] + (br[i]-ar[i])*t
	}
	return toHex(out)
}
