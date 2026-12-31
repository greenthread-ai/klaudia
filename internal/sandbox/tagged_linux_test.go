//go:build linux

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	return err == nil && !exited(string(stat))
}

// exited reads the state from a /proc/<pid>/stat line. A process that has
// exited still answers kill(0) as a zombie (Z), and again as dead (X) for the
// moment its parent is reaping it. The state follows the command name, which
// is in parentheses and may contain any character, so find the last one.
func exited(stat string) bool {
	rest := strings.TrimSpace(stat[strings.LastIndex(stat, ")")+1:])
	return strings.HasPrefix(rest, "Z") || strings.HasPrefix(rest, "X")
}

func TestExitedReadsTheState(t *testing.T) {
	for stat, want := range map[string]bool{
		"12 (sleep) S 1 12":  false,
		"12 (sleep) Z 1 12":  true,
		"12 (sleep) X 1 12":  true,
		"12 (a) Z b) R 1 12": false,
	} {
		if got := exited(stat); got != want {
			t.Errorf("exited(%q) = %v, want %v", stat, got, want)
		}
	}
}

// A process that leaves the command's group with setsid escaped the group
// kill and outlived Esc, /stopjob and the session.
func TestCancelKillsSetsidChild(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid")
	}
	pidfile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewLocal().Run(ctx, Request{Command: "setsid sh -c 'echo $$ > " + pidfile + "; exec sleep 300' & sleep 60"})
		close(done)
	}()
	var pid int
	for i := 0; i < 100 && pid == 0; i++ {
		time.Sleep(50 * time.Millisecond)
		if b, err := os.ReadFile(pidfile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
	}
	if pid == 0 {
		t.Fatal("the setsid child never started")
	}
	if pgid, _ := syscall.Getpgid(pid); pgid != pid {
		t.Fatalf("precondition: child should lead its own group (pgid %d, pid %d)", pgid, pid)
	}
	cancel()
	<-done
	deadline := time.Now().Add(killGrace + 2*time.Second)
	// One reading decides: asking again after the loop could disagree with the
	// answer that ended it (seen in CI, failing in 0.05s of a >2s wait).
	up := alive(pid)
	for up && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		up = alive(pid)
	}
	if up {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("setsid child %d survived the cancel", pid)
	}
}
