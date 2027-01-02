package tui

import (
	"image/color"

	"charm.land/bubbles/v2/textarea"
	"charm.land/lipgloss/v2"
)

// promptInputStyles is the textarea's styling for the current theme, set by
// applyChromeTheme. The textarea's defaults are ANSI greys picked for no
// particular background: the line being typed sat on a black (ANSI 0) band,
// which on any terminal whose background is not black drew a dark bar across
// the box, and the placeholder was ANSI 240, 2.9:1 on black and less on grey.
var promptInputStyles textarea.Styles

// inputStylesFor themes the textarea: no band behind the line being typed,
// the placeholder in the readable muted tone, and the "›" marker in the
// colour submitted prompts are echoed in, so typing and typed match.
func inputStylesFor(p themePalette, muted, marker color.Color) textarea.Styles {
	s := textarea.DefaultStyles(!p.light)
	for _, st := range []*textarea.StyleState{&s.Focused, &s.Blurred} {
		st.CursorLine = lipgloss.NewStyle()
		st.EndOfBuffer = lipgloss.NewStyle()
		st.Placeholder = lipgloss.NewStyle().Foreground(muted)
		st.Prompt = lipgloss.NewStyle().Bold(true).Foreground(marker)
	}
	return s
}

// The input is drawn inside a border.
//
// This is a fix for a complaint that looked like a layout problem and wasn't.
// A dim, full-width "model · mode · turns · tokens" line reads as a status bar,
// and status bars belong pinned to the bottom of a window — so when inline
// rendering left it sitting a few rows below the shell prompt, it looked
// broken. Two attempts at moving it down made things worse, because the
// position was never the issue: the line had no visible thing to belong to.
//
// Framing the input as a widget gives it one. The status line becomes a caption
// under the box you type into, which is true wherever on the screen it happens
// to be, so it stops looking misplaced without anyone having to pin it.

// Below these dimensions the two rows and two columns the border costs are
// worth more than the framing, so the input is drawn bare.
const (
	minBoxHeight = 10
	minBoxWidth  = 30
)

// promptGutter is the width reserved for the "› " marker on the first line.
const promptGutter = 2

// promptBoxStyle frames the input. Re-coloured by applyChromeTheme.
var promptBoxStyle = lipgloss.NewStyle()

// boxed reports whether the terminal has room for the framed input.
func (m *Model) boxed() bool {
	return m.height >= minBoxHeight && m.width >= minBoxWidth
}

// inputWidth is the textarea's content width. Five columns go to the border,
// its padding and the reserved last column when boxed, and to a matching margin
// when not — the same number either way, so crossing the threshold doesn't
// reflow what you typed.
func (m *Model) inputWidth() int {
	if w := m.width - 5; w >= 8 {
		return w
	}
	return 8
}

// promptBox renders the input, framed when there's room for it.
func (m *Model) promptBox() string {
	view := m.input.View()
	if !m.boxed() {
		return view
	}
	// width-1 total, border included (Lip Gloss v2 widths include it), deliberately one
	// short of the terminal: writing the last column parks the cursor in the
	// terminal's pending-wrap state, and inlineRenderer would clip the line
	// to width-1 anyway, cutting off the right border.
	return promptBoxStyle.Width(m.width - 1).Render(view)
}

// captionStyle indents a line so it reads as a caption under the box rather
// than as a separate full-width element.
func caption(s string) string {
	if s == "" {
		return ""
	}
	return "  " + s
}

// newPromptInput builds the textarea. The "› " marker on the first line matches
// the marker the transcript uses for submitted prompts, so what you are typing
// and what you typed look like the same kind of thing.
func newPromptInput() textarea.Model {
	in := textarea.New()
	// Short enough to fit the box on a narrow terminal. The key hints live in
	// the intro banner and /help; a placeholder that gets clipped mid-word
	// teaches nothing.
	in.Placeholder = "Ask Klaudia…"
	in.Prompt = ""
	in.ShowLineNumbers = false
	in.EndOfBufferCharacter = ' '
	in.CharLimit = 0
	in.MaxHeight = 6
	in.MinHeight = 1
	in.DynamicHeight = true
	in.KeyMap.InsertNewline = newKeymap(false).Newline
	// Only the help text changes here, not the keys. The widget also binds
	// Alt+Backspace and names that one, which a Mac terminal sends only when
	// Option acts as Meta; Ctrl+W always works. The other two share a
	// description so that they share a row of /help.
	in.KeyMap.DeleteWordBackward.SetHelp("ctrl+w", "delete the word before the cursor")
	in.KeyMap.DeleteBeforeCursor.SetHelp("ctrl+u", "delete to the start / end of the line")
	in.KeyMap.DeleteAfterCursor.SetHelp("ctrl+k", "delete to the start / end of the line")
	// Marker on the first line only: repeating it down a wrapped paste would
	// read as several prompts rather than one.
	in.SetPromptFunc(promptGutter, func(p textarea.PromptInfo) string {
		if p.LineNumber == 0 {
			return "› "
		}
		return "  "
	})
	in.Focus()
	return in
}
