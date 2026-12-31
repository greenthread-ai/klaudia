package tui

import (
	"context"
	"testing"
	"time"
)

func TestWatchTerminal(t *testing.T) {
	tests := []struct {
		name    string
		present []bool // successive answers; the last repeats
		want    bool   // reported gone
	}{
		{name: "gone", present: []bool{true, true, false}, want: true},
		{name: "one failed check", present: []bool{true, false, true}},
		{name: "never a terminal", present: []bool{false}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
			defer cancel()
			i, gone := 0, false
			watchTerminal(ctx, func() { gone = true }, time.Millisecond, func() bool {
				v := tc.present[min(i, len(tc.present)-1)]
				i++
				return v
			})
			if gone != tc.want {
				t.Errorf("gone = %v, want %v", gone, tc.want)
			}
		})
	}
}
