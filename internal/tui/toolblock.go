package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/greenthread-ai/klaudia/internal/tools"
)

// A tool call is drawn as a block, after Claude Code's transcript:
//
//	● Bash(make test) · 12s
//	  ⎿  ok  github.com/…/tui  2.9s
//	     … 3 more lines · /last 7
//
// A status mark — green ● done, red ✗ failed (a glyph of its own, so failure
// still reads without colour), muted ⊘ blocked, muted ● under way — then the
// tool's name in bold and what it was called on, with the output hung under
// "⎿". Blocks are set apart by one blank line (gap). The old form, "✓ Bash
// make test" in the muted tone with its output indented under it, ran every
// call, its output and the narration together into one grey column.

type toolMark int

const (
	markOK toolMark = iota
	markErr
	markBlocked
	markPending
)

// Theme-derived; set by applyChromeTheme (applyToolTheme).
var (
	toolOKStyle   = chrome{baseStyle().Foreground(lipgloss.Color("2"))}
	toolNameStyle = chrome{baseStyle().Bold(true)}
	diffAddMark   = chrome{baseStyle().Foreground(lipgloss.Color("2"))}
	diffDelMark   = chrome{baseStyle().Foreground(lipgloss.Color("1"))}
)

const (
	nestFirst = "  ⎿  "
	nestRest  = "     "
)

// applyToolTheme derives the block and diff colours from a palette: a green
// and a red lifted to be legible on its background, and the diff rows tinted
// by mixing each into the background.
func applyToolTheme(p themePalette) {
	green, red, tint := "#3fb950", "#f85149", 0.18
	if p.light {
		green, red, tint = "#1a7f37", "#cf222e", 0.12
	}
	g := readableOn(green, p.fg, p.bg, minUIContrast)
	r := readableOn(red, p.fg, p.bg, minUIContrast)
	toolOKStyle = chrome{baseStyle().Foreground(lipgloss.Color(g))}
	toolNameStyle = chrome{baseStyle().Bold(true).Foreground(lipgloss.Color(p.fg))}
	addBG, delBG := lipgloss.Color(mix(p.bg, green, tint)), lipgloss.Color(mix(p.bg, red, tint))
	diffAddStyle = chrome{baseStyle().Foreground(lipgloss.Color(p.fg)).Background(addBG)}
	diffDelStyle = chrome{baseStyle().Foreground(lipgloss.Color(p.fg)).Background(delBG)}
	diffAddMark = chrome{baseStyle().Bold(true).Foreground(lipgloss.Color(g)).Background(addBG)}
	diffDelMark = chrome{baseStyle().Bold(true).Foreground(lipgloss.Color(r)).Background(delBG)}
}

// toolHeader is a block's first line: mark, name, (target), · extras.
func toolHeader(mk toolMark, name, target string, extras ...string) string {
	var mark string
	switch mk {
	case markOK:
		mark = toolOKStyle.Render("●")
	case markErr:
		mark = errStyle.Render("✗")
	case markBlocked:
		mark = toolStyle.Render("⊘")
	default:
		mark = toolStyle.Render("●")
	}
	nameSt := toolNameStyle
	if mk == markErr {
		nameSt = chrome{errStyle.Bold(true)}
	}
	s := mark + " " + nameSt.Render(name)
	if t := strings.TrimSpace(target); t != "" {
		s += toolStyle.Render("(" + t + ")")
	}
	for _, e := range extras {
		if e != "" {
			s += toolStyle.Render(" · " + e)
		}
	}
	return s
}

// toolHeaderWords is a header whose subject is a description rather than a
// call target: "● Read 3 files · main.go, go.mod".
func toolHeaderWords(mk toolMark, name, words string, extras ...string) string {
	s := toolHeader(mk, name, "", extras...)
	if words == "" {
		return s
	}
	head := toolHeader(mk, name, "")
	return head + toolStyle.Render(" "+words) + strings.TrimPrefix(s, head)
}

// nest hangs a rendered block under the header above it: "⎿" on its first
// line, the same indent on the rest. Two leading spaces, the indent the
// previews and diffs were written with, are replaced rather than added to.
func nest(block string) string {
	if strings.TrimSpace(ansi.Strip(block)) == "" {
		return ""
	}
	lines := strings.Split(block, "\n")
	for i, l := range lines {
		l = strings.TrimPrefix(l, "  ")
		if i == 0 {
			lines[i] = toolStyle.Render(nestFirst) + l
		} else {
			lines[i] = nestRest + l
		}
	}
	return strings.Join(lines, "\n")
}

// gap sets the next block apart from the last with one blank line, unless
// nothing has been written since the last gap (the start of the transcript,
// or two gaps in a row).
func (m *Model) gap() {
	m.flushReads()
	if m.sinceGap {
		m.commit(transcriptBlock{})
		m.sinceGap = false
	}
}

// condenseCommands shortens echoed compiler and linker invocations in a
// preview. A build log is mostly lines like "cc -std=c17 -Wall -Wextra … -c
// tests/c/test_core.c -o build/test/obj/test_core.o", each wrapping across
// two rows of the same twenty flags, and the only parts that differ are the
// input and the output. A line with six or more flags keeps its program, -c
// and -o with their files, and every non-flag word; the flags become "…".
// Display only: /last shows the output as the command printed it.
func condenseCommands(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		flags := 0
		for _, w := range f[1:] {
			if strings.HasPrefix(w, "-") {
				flags++
			}
		}
		if flags < 6 {
			continue
		}
		out := []string{f[0], "…"}
		for j := 1; j < len(f); j++ {
			w := f[j]
			switch {
			case (w == "-c" || w == "-o") && j+1 < len(f):
				out = append(out, w, f[j+1])
				j++
			case !strings.HasPrefix(w, "-"):
				out = append(out, w)
			}
		}
		lead := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[i] = lead + strings.Join(out, " ")
	}
	return strings.Join(lines, "\n")
}

// diffRow draws one row of a diff: the line number, then the mark and text
// on the row's tint. The tint ends with the text rather than being padded to
// a block: commit strips trailing spaces, styled or not, so a copied hunk has
// none (copyfmt.go), and that is worth more than a square edge.
func diffRow(num, mark, text string) string {
	switch mark {
	case "+":
		return toolStyle.Render(num) + diffAddMark.Render("+ ") + diffAddStyle.Render(text)
	case "-":
		return toolStyle.Render(num) + diffDelMark.Render("- ") + diffDelStyle.Render(text)
	default:
		return toolStyle.Render(num) + hintStyle.Render("  "+text)
	}
}

// endsBlank reports whether a rendered block leaves a blank line after it
// (an empty block, or one whose last line is blank), which already sets the
// next block apart: the banner ends that way, and a gap after it doubled it.
func endsBlank(rendered string) bool {
	i := strings.LastIndex(rendered, "\n")
	return strings.TrimSpace(ansi.Strip(rendered[i+1:])) == ""
}

// bashChanges decodes the files a command changed from its result's Data:
// the tool's own type in process, a JSON-shaped value from a transport.
func bashChanges(data map[string]any) []tools.FileChange {
	switch v := data["changed"].(type) {
	case nil:
		return nil
	case []tools.FileChange:
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var out []tools.FileChange
		if json.Unmarshal(b, &out) != nil {
			return nil
		}
		return out
	}
}

// maxChangeHunks is how many changed files get a hunk; the rest are named.
const maxChangeHunks = 5

// changesBlock lists the files a command changed, each with its hunk:
//
//	✎ src/core/engine.c · +42 -1
//	  603 + /* batching */
func (m *Model) changesBlock(cs []tools.FileChange) string {
	if len(cs) == 0 {
		return ""
	}
	var lines []string
	for i, c := range cs {
		if i == maxChangeHunks {
			var rest []string
			for _, r := range cs[i:] {
				rest = append(rest, r.Path)
			}
			lines = append(lines, toolStyle.Render(fmt.Sprintf("✎ %s more · %s", countOf(len(rest), "file"), shortList(rest, 4))))
			break
		}
		head := toolStyle.Render("✎ ") + toolNameStyle.Render(c.Path)
		switch {
		case c.Deleted:
			lines = append(lines, head+toolStyle.Render(" · deleted"))
		case !c.Known:
			lines = append(lines, head+toolStyle.Render(" · changed"))
		case c.Created:
			lines = append(lines, head+toolStyle.Render(" · new, "+countOf(strings.Count(strings.TrimSuffix(c.After, "\n"), "\n")+1, "line")))
		default:
			d := strings.Split(lineDiff(c.Before, c.After), "\n")
			sum := strings.TrimSpace(ansi.Strip(d[len(d)-1]))
			lines = append(lines, head+toolStyle.Render(" · "+sum))
			for _, l := range d[:len(d)-1] {
				lines = append(lines, "  "+l) // the hunk sits under its file
			}
		}
	}
	return strings.Join(lines, "\n")
}

// joinBlocks joins the non-empty blocks with newlines.
func joinBlocks(blocks ...string) string {
	var keep []string
	for _, b := range blocks {
		if b != "" {
			keep = append(keep, b)
		}
	}
	return strings.Join(keep, "\n")
}
