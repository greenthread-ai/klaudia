//go:build darwin || linux

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// Found live: `klaudia -p` that stopped at --max-turns exited 3 and printed
// nothing at all — the model was mid-way through tool calls, so there was no
// answer for stdout, and nothing said why. It must say so on stderr, while
// the exit code and the json output stay as they were: automation reads
// those.
func TestPrintModeSaysItStoppedAtMaxTurns(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			env := newEnv(t)
			cmd := exec.Command(klaudiaBin, "-p", "spinforever", "--max-turns", "2", "--output-format", format,
				"--permission-mode", "bypassPermissions")
			cmd.Dir, cmd.Env = env.Project, env.environ()
			env.prompts++
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 3 {
				t.Fatalf("exit = %v, want 3\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
			}
			msg := stderr.String()
			for _, want := range []string{"--max-turns", "2", "unfinished"} {
				if !strings.Contains(msg, want) {
					t.Errorf("stderr lacks %q:\n%s", want, msg)
				}
			}
			if format == "json" {
				var out struct {
					Type       string `json:"type"`
					StopReason string `json:"stop_reason"`
					NumTurns   int    `json:"num_turns"`
				}
				if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &out); err != nil {
					t.Fatalf("stdout is no longer one json result: %v\n%s", err, stdout.String())
				}
				if out.Type != "result" || out.StopReason != "max_turns" || out.NumTurns != 2 {
					t.Errorf("json = %+v", out)
				}
			} else if strings.Contains(stdout.String(), "unfinished") {
				t.Errorf("the notice went to stdout, where the answer goes:\n%s", stdout.String())
			}
		})
	}
}
