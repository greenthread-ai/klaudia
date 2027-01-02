package cli

import (
	"runtime"
	"testing"
)

func TestStaggerOnlyWhenBusy(t *testing.T) {
	n := float64(runtime.NumCPU())
	if staggerFor(n-0.5, true) != 0 || staggerFor(n*9, false) != 0 || staggerFor(n, true) != busyStagger {
		t.Error("the gap does not follow the load")
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if l, ok := loadAverage(); !ok || l < 0 || l > 100000 {
			t.Errorf("load = %v, %v", l, ok)
		} else {
			t.Logf("load %.2f", l)
		}
	}
}
