package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/greenthread-ai/klaudia/pkg/plan"
)

// planMinRows is what the expanded panel may use however short the terminal,
// as long as the input below it still fits.
const planMinRows = 8

// planRows is how many rows the panel may take when the rest of the live
// region needs below rows. The panel shows every step in full when there is
// room, so the limit is the screen's: up to two thirds of it, leaving some of
// the transcript in view, and never so much that clampBottom, which trims from
// the top, would eat the panel's own header.
//
// It was a flat 8 rows, which on a tall terminal hid finished and later steps
// ("+2 more") above rows of empty space, with no key to show them.
func (m *Model) planRows(below int) int {
	if m.height <= 0 {
		return planMinRows
	}
	return min(max(planMinRows, m.height*2/3), m.height-1-below)
}

// planVisible reports whether the panel has anything to show.
//
// Hidden once every step is done, as Claude Code does: a finished list is
// history, and the "plan updated · 7/7" line in scrollback already records it.
// Kept while idle with steps remaining, which is the opposite of Codex's
// behaviour and is what its users filed as a bug (openai/codex#18920) — the
// list is most useful exactly when the turn has ended and the user is deciding
// what to say next.
func planVisible(snap plan.Snapshot) bool {
	return len(snap.Items) > 0 && snap.Remaining() > 0
}

// planTitle is "Plan" only once a plan is approved; before that it is the
// model's working list, and calling it the plan is how a research checklist
// came to read as the approved plan's steps.
func planTitle(snap plan.Snapshot) string {
	if snap.Approved {
		return "Plan"
	}
	return "Steps"
}

// renderWorkList draws a step list at width in at most maxRows rows, or ""
// when it is hidden. title names whose list it is ("Plan", "Goal") and suffix
// follows the count (" · iteration 2/6"). One panel draws both, so a /goal run
// shows its checklist where a plan shows its steps instead of leaving a stale
// plan up while it works.
//
// Steps wrap rather than truncate, and the one under way shows its content,
// not its active form: models write that much shorter ("Finishing round A2
// hair" for "Phase A round 2: hair (fix silhouette, blind compare)"), so the
// step being worked on was the one with least said about it.
func renderWorkList(snap plan.Snapshot, title, suffix string, collapsed bool, width, maxRows int) string {
	if !planVisible(snap) {
		return ""
	}
	limit := max(width-4, 20) // caption indent plus fitLiveRegion's last-column rule
	fit := func(s string) string { return ansi.Truncate(s, limit, "…") }
	count := fmt.Sprintf("%s %d/%d%s", title, snap.Completed(), len(snap.Items), suffix)

	if collapsed || maxRows < 2 {
		line := "▸ " + count
		if a, ok := snap.Active(); ok {
			line += " · " + activeLabel(a)
		}
		const hint = "  (ctrl+t)"
		return caption(bannerStyle.Render(ansi.Truncate(line, max(limit-len(hint), 10), "…")) + hintStyle.Render(hint))
	}

	lines := []string{caption(bannerStyle.Render(fit("▾ "+count)) + hintStyle.Render("  (ctrl+t to collapse)"))}
	item := func(it plan.Item) []string {
		mark, render := "  ○ ", func(s string) string { return s }
		switch it.Status {
		case plan.StatusCompleted:
			mark, render = "  ✓ ", func(s string) string { return toolStyle.Render(s) }
		case plan.StatusInProgress:
			mark, render = "  ● ", func(s string) string { return askStyle.Render(s) }
		}
		var out []string
		text := strings.Join(strings.Fields(it.Content), " ")
		for _, ln := range strings.Split(ansi.Wrap(text, limit-4, ""), "\n") {
			out = append(out, caption(render(mark+ln)))
			mark = "    "
		}
		return out
	}

	// Everything fits: keep the finished steps in place, so the list reads in
	// the order it was written.
	var all []string
	for _, it := range snap.Items {
		all = append(all, item(it)...)
	}
	if len(all) <= maxRows-1 {
		return strings.Join(append(lines, all...), "\n")
	}

	// Too long: fold the finished steps into one line and show what is left,
	// in order, as far as the budget goes. What is left is what the user is
	// watching for; what is done is a count.
	budget := maxRows - 1
	if done := snap.Completed(); done > 0 && budget > 1 {
		lines = append(lines, caption(toolStyle.Render(fit(fmt.Sprintf("  ✓ %d done", done)))))
		budget--
	}
	var open [][]string
	total := 0
	for _, it := range snap.Items {
		if !it.Done() {
			rows := item(it)
			open = append(open, rows)
			total += len(rows)
		}
	}
	if total > budget && budget > 1 {
		budget-- // one row for the "+k more" line
	}
	for i, rows := range open {
		if len(rows) > budget {
			if i == 0 { // one step longer than the panel: as much as fits
				lines, i = append(lines, rows[:budget]...), 1
			}
			if rest := len(open) - i; rest > 0 && len(lines) < maxRows {
				lines = append(lines, caption(hintStyle.Render(fmt.Sprintf("  +%d more", rest))))
			}
			break
		}
		lines = append(lines, rows...)
		budget -= len(rows)
	}
	return strings.Join(lines, "\n")
}

// activeLabel is how the step being worked on reads in the one-line form:
// "Running the tests" rather than "Run the tests". The model supplies both forms; an empty
// ActiveForm falls back to the imperative rather than to a blank line.
func activeLabel(it plan.Item) string {
	if s := strings.TrimSpace(it.ActiveForm); s != "" {
		return s
	}
	return it.Content
}

// todoResultLine replaces TodoWrite's result in scrollback with a one-line
// count.
//
// The full checklist used to be reprinted after every update — the transcript
// of a ten-step plan worked through carried ten copies of it, each differing in
// one box. The panel now shows the list live; scrollback only needs to say
// that it changed and how far along it was. Counted from the tool's own output
// rather than the panel's snapshot, because the plan event for this change
// arrives after the tool_result does.
func todoResultLine(content string) string {
	total, done := 0, 0
	// Anything that is not the header or a box is kept: TodoWrite appends a
	// note when the plan file could not be written, and folding the list must
	// not fold that away with it.
	var rest []string
	for _, ln := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(trimmed, "[x]"):
			total++
			done++
		case strings.HasPrefix(trimmed, "[ ]"), strings.HasPrefix(trimmed, "[~]"):
			total++
		case trimmed == "" || trimmed == "Todos updated:":
		default:
			rest = append(rest, ln)
		}
	}
	if total == 0 {
		return content
	}
	return strings.Join(append([]string{fmt.Sprintf("plan updated · %d/%d done", done, total)}, rest...), "\n")
}

// exitPlanResultLine folds ExitPlanMode's result to what the user needs. The
// result is written for the model — "record the plan's steps with TodoWrite
// now…", six lines of it — and the user has just answered the question it
// reports, so all that is news to them is where the plan was saved. Anything
// that is not an approval (a refusal, a save error) is shown as written.
func exitPlanResultLine(content string) string {
	const savedAt = "The approved plan is saved at "
	if !strings.HasPrefix(content, "Plan approved") {
		return content
	}
	line := "plan approved"
	if i := strings.Index(content, savedAt); i >= 0 {
		path := content[i+len(savedAt):]
		if j := strings.IndexAny(path, ", \n"); j >= 0 {
			path = path[:j]
		}
		line += " · saved to " + path
	}
	if i := strings.Index(content, "(The plan could not be saved"); i >= 0 {
		line += " " + strings.TrimSpace(content[i:])
	}
	return line
}
