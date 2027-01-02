package cli

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// loadAverage is the one-minute load: struct loadavg is three fixed-point
// uint32s, then, aligned to 8, the long they are scaled by.
func loadAverage() (float64, bool) {
	b, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(b) < 24 {
		return 0, false
	}
	scale := binary.LittleEndian.Uint64(b[16:])
	if scale == 0 {
		return 0, false
	}
	return float64(binary.LittleEndian.Uint32(b)) / float64(scale), true
}
