package cli

import (
	"runtime"
	"time"
)

// busyStagger is how far apart sub-agents that change files start while the
// machine is busy. Measured at 3 s only (docs/swarm.md).
const busyStagger = 3 * time.Second

// staggerWhenBusy is the spawner's gap between starts: none while the machine
// has a core to spare, or cannot say.
func staggerWhenBusy() time.Duration { return staggerFor(loadAverage()) }

func staggerFor(load float64, ok bool) time.Duration {
	if !ok || load < float64(runtime.NumCPU()) {
		return 0
	}
	return busyStagger
}
