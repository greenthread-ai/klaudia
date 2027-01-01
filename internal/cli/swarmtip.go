package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/greenthread-ai/klaudia/internal/gitprobe"
	"github.com/greenthread-ai/klaudia/internal/session"
	"github.com/greenthread-ai/klaudia/internal/tui"
)

const (
	// swarmTipFiles is the project size from which /swarm is worth a mention:
	// in a small one, a sub-agent costs more than reading the files. A guess.
	swarmTipFiles = 300
	// swarmTipShows is how many starts mention it before it is taken as read.
	swarmTipShows = 3
)

// swarmTip is the banner's line about /swarm, or "" when it would not help:
// the project is small or not a git one, /swarm has been used here, or the
// line has been shown swarmTipShows times on this machine. Anything that goes
// wrong is a reason not to show it.
func swarmTip(cwd, configRoot string, limit int) string {
	if configRoot == "" {
		return ""
	}
	path := filepath.Join(configRoot, "cache", "swarm-tip")
	shown := 0
	if b, err := os.ReadFile(path); err == nil {
		if shown, err = strconv.Atoi(strings.TrimSpace(string(b))); err != nil {
			return ""
		}
	}
	if shown >= swarmTipShows {
		return ""
	}
	prompts, _ := session.NewPromptHistory(session.PromptHistoryPath(cwd), tui.MaxInputHistory).Load()
	for _, p := range prompts {
		if strings.HasPrefix(p, "/swarm") {
			return ""
		}
	}
	if trackedFiles(cwd) < swarmTipFiles {
		return ""
	}
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil ||
		os.WriteFile(path, []byte(strconv.Itoa(shown+1)), 0o644) != nil {
		return "" // could not be counted, so it would show for ever
	}
	return fmt.Sprintf("tip: big project — /swarm <task> splits work between up to %d sub-agents", limit)
}

// trackedFiles counts the files git tracks under dir, or 0. Bounded in time
// because it runs before the prompt appears.
func trackedFiles(dir string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", gitprobe.Args("ls-files", "-z")...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	return bytes.Count(out, []byte{0})
}
