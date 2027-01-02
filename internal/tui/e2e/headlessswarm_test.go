//go:build darwin || linux

package e2e

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runHeadless runs klaudia without a terminal and returns its exit code.
func runHeadless(t *testing.T, env *Env, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(klaudiaBin, args...)
	cmd.Dir, cmd.Env = env.Project, env.environ()
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return code, out.String(), errOut.String()
}

func TestHeadlessSwarmFlag(t *testing.T) {
	env := newEnv(t)
	for _, c := range []struct {
		args []string
		on   bool
	}{{[]string{"-p", "hello"}, false}, {[]string{"-p", "hello", "--swarm"}, true}, {[]string{"-p", "hello", "--swarm=3"}, true}} {
		code, _, errOut := runHeadless(t, env, "", c.args...)
		if got := strings.Contains(env.Mock.LastRequestBody(), "# Swarm mode: on"); code != 0 || got != c.on {
			t.Errorf("%q: exit %d, told swarm mode %v, want %v\n%s", c.args, code, got, c.on, errOut)
		}
	}
	before := env.Mock.Requests()
	for _, args := range [][]string{
		{"-p", "--swarm", "3", "hello"}, {"-p", "hello", "--swarm=99"}, {"--swarm"}, {"--input-format", "acp", "--swarm"}, {"-p", "/swarm on"},
	} {
		if code, _, errOut := runHeadless(t, env, "", args...); code != 2 || !strings.Contains(errOut, "swarm") {
			t.Errorf("%q: exit %d, want a usage error\n%s", args, code, errOut)
		}
	}
	if n := env.Mock.Requests() - before; n != 0 {
		t.Errorf("%d requests were made for bad command lines", n)
	}
	// stream-json takes the flag for every turn.
	code, _, errOut := runHeadless(t, env, `{"type":"user","message":{"role":"user","content":"hello"}}`+"\n",
		"--input-format", "stream-json", "--verbose", "--swarm")
	if code != 0 || !strings.Contains(env.Mock.LastRequestBody(), "# Swarm mode: on") {
		t.Errorf("stream-json: exit %d, or not told of swarm mode\n%s", code, errOut)
	}
}

// -p "/swarm <task>" starts sub-agents and waits for them; -p "/<skill>" runs
// the skill, with piped input as its argument.
func TestHeadlessSlashPrompts(t *testing.T) {
	env := newEnv(t)
	code, out, errOut := runHeadless(t, env, "", "-p", "/swarm 2 look around the building")
	if code != 0 || !strings.Contains(out, "The swarm has reported.") {
		t.Errorf("exit %d: %s\n%s", code, out, errOut)
	}
	if got := strings.Join(env.Mock.Prompts(), "\n"); !strings.Contains(got, "childtask: north wing") || !strings.Contains(got, "childtask: east wing") {
		t.Errorf("no sub-agents ran:\n%s", got)
	}

	dir := filepath.Join(env.Project, ".klaudia", "skills", "greet")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"),
		[]byte("---\nname: greet\ndescription: Greets\n---\nSKILLBODY say hello to $ARGUMENTS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runHeadless(t, env, "PIPEDNAME\n", "-p", "/greet")
	if body := env.Mock.LastRequestBody(); code != 0 || !strings.Contains(body, "SKILLBODY say hello to PIPEDNAME") {
		t.Errorf("exit %d, or the skill was not rendered\n%s", code, errOut)
	}
}

// --loop exits 5 when it stops short of the goal and 0 when it gets there;
// --swarm gives its rounds the several-step prompt.
func TestHeadlessLoopExitCodes(t *testing.T) {
	env := newEnv(t)
	spec := filepath.Join(env.Project, "PRD.md")
	if err := os.WriteFile(spec, []byte("# Goal\n\n- [ ] one\n- [ ] two\n- [ ] three\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runHeadless(t, env, "", "--loop", "--max-iterations", "1")
	if code != 5 || !strings.Contains(errOut, "goal not yet complete") || strings.Contains(errOut, "Error:") {
		t.Errorf("stopped early: exit %d, want 5\n%s", code, errOut)
	}
	if got := strings.Join(env.Mock.Prompts(), "\n"); strings.Contains(got, "more than one step") {
		t.Error("a round was told to take several steps without --swarm")
	}
	code, _, errOut = runHeadless(t, env, "", "--loop", "--swarm=4", "--max-iterations", "9")
	if code != 0 || !strings.Contains(errOut, "goal complete") {
		t.Errorf("finished: exit %d, want 0\n%s", code, errOut)
	}
	if got := strings.Join(env.Mock.Prompts(), "\n"); !strings.Contains(got, "Choose up to 4 independent steps") {
		t.Error("--swarm=4 did not reach the round's prompt")
	}
}
