package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/config"
	"github.com/greenthread-ai/klaudia/internal/session"
	"github.com/greenthread-ai/klaudia/internal/tui"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

func TestParallelAgentDefaultsAgree(t *testing.T) {
	if config.DefaultParallelAgents != agent.DefaultParallelAgents {
		t.Errorf("config says %d, agent says %d", config.DefaultParallelAgents, agent.DefaultParallelAgents)
	}
}

func TestSwarmTip(t *testing.T) {
	repo := func(files int) string {
		dir := t.TempDir()
		for i := 0; i < files; i++ {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d", i)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		return dir
	}
	t.Setenv("HOME", t.TempDir())
	big, small := repo(swarmTipFiles), repo(3)

	if got := swarmTip(small, t.TempDir(), 5); got != "" {
		t.Errorf("small project: %q", got)
	}
	if got := swarmTip(t.TempDir(), t.TempDir(), 5); got != "" {
		t.Errorf("not a git project: %q", got)
	}
	root := t.TempDir()
	for i := 0; i < swarmTipShows; i++ {
		if got := swarmTip(big, root, 7); !strings.Contains(got, "/swarm") || !strings.Contains(got, "up to 7") {
			t.Fatalf("start %d: %q", i+1, got)
		}
	}
	if got := swarmTip(big, root, 7); got != "" {
		t.Errorf("still shown after %d starts: %q", swarmTipShows, got)
	}
	hist := session.NewPromptHistory(session.PromptHistoryPath(big), tui.MaxInputHistory)
	if err := hist.Append("/swarm audit it"); err != nil {
		t.Fatal(err)
	}
	if got := swarmTip(big, t.TempDir(), 5); got != "" {
		t.Errorf("shown to someone who has used it: %q", got)
	}
}
