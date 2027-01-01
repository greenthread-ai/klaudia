package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/greenthread-ai/klaudia/internal/agentrun"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// A sub-agent the exit cuts short records "interrupted (Klaudia exited)":
// exitContext marks the store closing before it cancels the run, so the end
// does not race the mark — on a signal (ctx cancelled) and on stop alike.
func TestExitContextRecordsInterruptedAtExit(t *testing.T) {
	for _, viaSignal := range []bool{true, false} {
		dir := t.TempDir()
		store, err := agentrun.Open(dir, "sess-1")
		if err != nil {
			t.Fatal(err)
		}
		parent, signal := context.WithCancel(context.Background())
		ctx, stop := exitContext(parent, store)
		store.Started(agent.RunStart{ID: "run_x", Type: "general-purpose", Description: "port it",
			Prompt: "Port it.", Worktree: "/wt/x", Time: time.Now()})
		ended := make(chan struct{})
		go func() { // the sub-agent: ends when its context is cancelled
			<-ctx.Done()
			store.Ended("run_x", agent.RunEnd{Status: agent.RunInterrupted})
			close(ended)
		}()
		if viaSignal {
			signal()
		} else {
			stop()
		}
		<-ended
		store.Close(time.Second)
		signal()
		stop()

		again, _ := agentrun.Open(dir, "")
		runs := again.Session("sess-1")
		if len(runs) != 1 || runs[0].How() != "interrupted (Klaudia exited)" {
			t.Fatalf("signal=%v: runs = %+v, want one interrupted at exit", viaSignal, runs)
		}
		note, notice := recovery{again}.Unfinished("sess-1")
		if !strings.Contains(note, "run_x") || !strings.Contains(notice, "run_x (general-purpose: port it): interrupted (Klaudia exited); its work is in /wt/x") {
			t.Fatalf("note %q\nnotice %q", note, notice)
		}
		again.Close(0)
	}
}

// A session another live Klaudia owns is not reported: its runs are that
// process's to report, and may still be working.
func TestRecoverySkipsSessionOwnedElsewhere(t *testing.T) {
	dir := t.TempDir()
	owner, _ := agentrun.Open(dir, "sess-2")
	owner.Started(agent.RunStart{ID: "run_y", Type: "Explore", ReadOnly: true, Time: time.Now()})
	owner.Ended("run_y", agent.RunEnd{Status: agent.RunInterrupted})
	defer owner.Close(0)
	other, _ := agentrun.Open(dir, "")
	defer other.Close(0)
	if note, notice := (recovery{other}).Unfinished("sess-2"); note != "" || notice != "" {
		t.Fatalf("reported a session another process owns: %q %q", note, notice)
	}
}
