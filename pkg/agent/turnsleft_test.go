package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/api"
)

// loopingProvider asks for the same tool call forever, and keeps every
// request, so a test can read what the loop told the model as it went.
type loopingProvider struct {
	mu   sync.Mutex
	turn anthropic.BetaMessage
	msgs [][]anthropic.BetaMessageParam
}

func (p *loopingProvider) StreamTurn(_ context.Context, params anthropic.BetaMessageNewParams, _ api.StreamSink) (anthropic.BetaMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.msgs = append(p.msgs, params.Messages)
	return p.turn, nil
}

// Found live: three of seven writing sub-agents hit their 50-turn limit with
// their work uncommitted, two of them straight after a test failure they had
// no turns left to read. The first they heard of the limit was the wrap-up.
// A sub-agent is told, early enough to act on it, how many turns it has left.
func TestSubAgentIsToldItsTurnsAreRunningOut(t *testing.T) {
	dir, path := fixtureFile(t)
	// limit → turns left at the first warning: a fifth of the budget, and
	// never fewer than three (one to finish, one to save, one to report).
	for limit, want := range map[int]int{50: 10, 12: 3, 4: 3} {
		p := &loopingProvider{turn: toolUseTurn(t, "tu1", "Read", map[string]any{"file_path": path})}
		if _, err := readOnlySpawner(t, p, dir, limit).Spawn(context.Background(), "Explore", "loop", nil); err != nil {
			t.Fatal(err)
		}
		// Request i (0-based) follows i tool batches, so it has limit-i turns left.
		var warnedAt []int
		for i, req := range p.msgs {
			for _, n := range lastUserTexts(req) {
				if strings.Contains(n, "turns left") && IsContextNote(n) {
					warnedAt = append(warnedAt, limit-i)
				}
			}
		}
		if len(warnedAt) == 0 {
			t.Errorf("limit %d: never told its turns were running out", limit)
			continue
		}
		if warnedAt[0] != want {
			t.Errorf("limit %d: first told with %d turns left, want %d", limit, warnedAt[0], want)
		}
		// Not nagged every turn: the warning, and at most one last call.
		if len(warnedAt) > 2 {
			t.Errorf("limit %d: told %d times (%v)", limit, len(warnedAt), warnedAt)
		}
	}
}

// lastUserTexts are the text blocks of a request's last message.
func lastUserTexts(req []anthropic.BetaMessageParam) []string {
	var out []string
	for _, b := range req[len(req)-1].Content {
		if b.OfText != nil {
			out = append(out, b.OfText.Text)
		}
	}
	return out
}

// The main loop is not counted down: the user is watching it.
func TestMainLoopIsNotToldTurnsLeft(t *testing.T) {
	dir, path := fixtureFile(t)
	p := &loopingProvider{turn: toolUseTurn(t, "tu1", "Read", map[string]any{"file_path": path})}
	read, err := tools.NewRead()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(p, tools.NewRegistry(read)).Run(context.Background(), Options{Prompt: "go", Model: "test", MaxTurns: 12,
		Permission: bypassPerm(), WorkingDir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	for _, req := range p.msgs {
		for _, n := range lastUserTexts(req) {
			if strings.Contains(n, "turns left") {
				t.Fatal("the main loop was counted down")
			}
		}
	}
}

// What the note says: how many are left, and to get to a safe state, save or
// commit if the task asked for that, and leave turns for the handover. The
// last call is short and says to stop.
func TestTurnsLeftNoteSaysWhatToDo(t *testing.T) {
	var msg anthropic.BetaMessageParam
	tellTurnsLeft(&msg, 10, 50, false)
	tellTurnsLeft(&msg, 2, 50, false)
	first, last := msg.Content[0].OfText.Text, msg.Content[1].OfText.Text
	for _, want := range []string{"10 of your 50 turns left", "safe state", "commit if your task asked", "handover", "exact command"} {
		if !strings.Contains(first, want) {
			t.Errorf("note lacks %q:\n%s", want, first)
		}
	}
	for _, want := range []string{"2 turns left", "start nothing new", "handover"} {
		if !strings.Contains(last, want) {
			t.Errorf("last call lacks %q:\n%s", want, last)
		}
	}
	if !IsContextNote(first) || !IsContextNote(last) {
		t.Error("the notes are not recognised as context notes")
	}
}

// In a worktree, committing saves nothing: the changes go back to the lead
// uncommitted and the commits are not carried over. So a sub-agent there is
// not told to commit to save its work, nor to cite commit hashes in its
// handover; it is told where its work goes.
func TestWorktreeSubagentIsToldItsWorkGoesBackUncommitted(t *testing.T) {
	root := gitRepo(t)
	file := filepath.Join(root, "a.txt")
	if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &loopingProvider{turn: toolUseTurn(t, "tu1", "Read", map[string]any{"file_path": file})}
	s := newTestSpawner(p, tools.NewRegistry(&readTool{}, &absWriteTool{}), "claude-opus-4-8", bypassPerm(), nil, 12).
		WithWorkingDir(root).WithIsolator(testIsolator(true))
	if _, err := s.Spawn(context.Background(), "general-purpose", "loop", nil); err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, req := range p.msgs {
		for _, n := range lastUserTexts(req) {
			if IsContextNote(n) && (strings.Contains(n, "turns left") || strings.Contains(n, "used all")) {
				notes = append(notes, n)
			}
		}
	}
	if len(notes) < 2 {
		t.Fatalf("notes = %d, want the warning and the wrap-up", len(notes))
	}
	for _, n := range notes {
		if strings.Contains(n, "commit if your task asked you to commit") || strings.Contains(n, "(or the commits you made)") {
			t.Errorf("a worktree sub-agent was told to save its work by committing:\n%s", n)
		}
		if !strings.Contains(n, "uncommitted") || !strings.Contains(n, "not carried over") {
			t.Errorf("a worktree sub-agent was not told where its work goes:\n%s", n)
		}
	}
}

// Out of turns, the last report is a handover another agent could pick up
// cold.
func TestOutOfTurnsAsksForAHandover(t *testing.T) {
	var msg anthropic.BetaMessageParam
	tellOutOfTurns(&msg, 50, false)
	text := msg.Content[0].OfText.Text
	for _, want := range []string{"handover", "done", "not done", "branch", "worktree", "uncommitted",
		"exact command", "output", "next step"} {
		if !strings.Contains(strings.ToLower(text), want) {
			t.Errorf("wrap-up lacks %q:\n%s", want, text)
		}
	}
}

// The lead hears that the work is unfinished and what it can do about it,
// and nothing is started for it.
func TestStoppedSubagentNoteOffersFinishOrHandOver(t *testing.T) {
	dir, path := fixtureFile(t)
	p := &loopingProvider{turn: toolUseTurn(t, "tu1", "Read", map[string]any{"file_path": path})}
	out, err := readOnlySpawner(t, p, dir, 3).Spawn(context.Background(), "Explore", "loop", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3-turn limit", "unfinished", "handover", "finish it yourself",
		"fresh sub-agent", "Nothing has been started"} {
		if !strings.Contains(out, want) {
			t.Errorf("the lead's note lacks %q:\n%s", want, out)
		}
	}
}
