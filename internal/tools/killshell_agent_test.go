package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// fakeStopper is a background runner that can stop what it started.
type fakeStopper struct {
	running map[string]bool
	stopped []string
}

func (f *fakeStopper) Start(string, func(context.Context, func(string)) (string, error)) string {
	return ""
}

func (f *fakeStopper) Stop(id string) bool {
	if !f.running[id] {
		return false
	}
	delete(f.running, id)
	f.stopped = append(f.stopped, id)
	return true
}

// startOnly is a runner that cannot stop anything.
type startOnly struct{}

func (startOnly) Start(string, func(context.Context, func(string)) (string, error)) string {
	return ""
}

// KillShell is how the lead of a round stops a stuck sub-agent: an agent_N id
// goes to the conversation's background runner, not the shell store.
func TestKillShellStopsABackgroundSubAgent(t *testing.T) {
	ks, err := NewKillShell(NewJobStore(context.Background(), t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(tctx Context, id string) Result {
		t.Helper()
		raw, _ := json.Marshal(KillShellInput{ShellID: id})
		res, err := ks.Execute(context.Background(), tctx, raw)
		if err != nil || len(res) != 1 {
			t.Fatalf("Execute(%s) = %v, %v", id, res, err)
		}
		return res[0]
	}

	st := &fakeStopper{running: map[string]bool{"agent_2": true}}
	if r := run(Context{Background: st}, "agent_2"); r.IsError || !strings.Contains(r.Content, "agent_2") ||
		!strings.Contains(r.Content, "stopped") {
		t.Errorf("stopping a running sub-agent: %+v", r)
	}
	if len(st.stopped) != 1 || st.stopped[0] != "agent_2" {
		t.Errorf("stopped = %v, want [agent_2]", st.stopped)
	}
	// Already reported: an error saying so, not a shell-store miss.
	if r := run(Context{Background: st}, "agent_2"); !r.IsError || !strings.Contains(r.Content, "No background sub-agent agent_2") {
		t.Errorf("stopping a finished sub-agent: %+v", r)
	}
	// A runner that cannot stop, or none at all.
	for _, tctx := range []Context{{Background: startOnly{}}, {}} {
		if r := run(tctx, "agent_1"); !r.IsError || !strings.Contains(r.Content, "No background sub-agent agent_1") {
			t.Errorf("no stopper: %+v", r)
		}
	}
	// A shell id is not sent to the runner.
	if r := run(Context{Background: st}, "bash_1"); !r.IsError || len(st.stopped) != 1 {
		t.Errorf("bash_1 went to the sub-agent runner: %+v, stopped %v", r, st.stopped)
	}
	d, _ := ks.Description(context.Background())
	if !strings.Contains(d, "agent_N") {
		t.Errorf("description does not mention agent ids: %s", d)
	}
}
