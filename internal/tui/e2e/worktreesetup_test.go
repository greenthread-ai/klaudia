//go:build darwin || linux

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The WorktreeSetup hook builds an ignored folder in the project, [subagents]
// copy puts it in the sub-agent's worktree, and a command there can use it. A
// repository's own hook is not run with nobody to ask.
func TestWorktreeSetupAndCopy(t *testing.T) {
	script := func(prompt string, step int) Reply {
		switch {
		case strings.Contains(prompt, "usecache"):
			if step == 0 {
				return Reply{Calls: []ToolCall{{"Bash", map[string]any{
					"command": "cp deps/built.txt result.txt && pwd >> result.txt", "description": "Use the built folder"}}}}
			}
			return Reply{Text: "Used it."}
		case strings.Contains(prompt, "launchcache"):
			if step < 2 {
				return Reply{Calls: []ToolCall{{"Agent", map[string]any{
					"description": "user of the cache", "subagent_type": "general-purpose", "prompt": "usecache now"}}}}
			}
			return Reply{Text: "Both finished."}
		}
		return defaultScript(prompt, step)
	}
	const hook = "\n[[hooks]]\nevent = \"WorktreeSetup\"\ncommand = \"mkdir -p deps && echo built >> deps/built.txt\"\n"
	for _, c := range []struct {
		name string
		user bool
	}{{"user's hook", true}, {"repository's hook", false}} {
		t.Run(c.name, func(t *testing.T) {
			env := newEnv(t)
			env.Mock = newMock(t, script)
			project := "contextWindow = 128000\n\n[subagents]\ncopy = [\"deps\"]\n"
			cfg := userConfigFor(env)
			if c.user {
				cfg += hook
			} else {
				project += hook
			}
			for path, text := range map[string]string{
				filepath.Join(env.Config, "config.toml"):              cfg,
				filepath.Join(env.Project, ".klaudia", "config.toml"): project,
				filepath.Join(env.Project, ".gitignore"):              "deps/\n",
			} {
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			gitInit(t, env.Project)
			code, _, errOut := runHeadless(t, env, "", "-p", "launchcache", "--permission-mode", "bypassPermissions")
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, errOut)
			}
			got, _ := os.ReadFile(filepath.Join(env.Project, "result.txt"))
			built, _ := os.ReadFile(filepath.Join(env.Project, "deps", "built.txt"))
			if !c.user {
				if len(built) != 0 || !strings.Contains(errOut, "will not run") {
					t.Errorf("an unapproved repository hook ran, or nothing was said: %q\n%s", built, errOut)
				}
				return
			}
			// Two sub-agents, one setup.
			if string(built) != "built\n" {
				t.Errorf("setup ran other than once: %q", built)
			}
			if !strings.HasPrefix(string(got), "built\n") || !strings.Contains(string(got), "worktrees") {
				t.Errorf("result.txt = %q, want the built file copied inside a worktree\n%s", got, errOut)
			}
		})
	}
}
