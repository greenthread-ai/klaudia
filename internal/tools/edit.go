package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/schema"
)

// EditInput is the Edit tool's input.
type EditInput struct {
	FilePath   string `json:"file_path" jsonschema:"description=The path to the file to modify (absolute, or relative to the working directory)"`
	OldString  string `json:"old_string" jsonschema:"description=The text to replace"`
	NewString  string `json:"new_string" jsonschema:"description=The text to replace it with (must differ from old_string)"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"description=Replace all occurrences (default false: old_string must be unique)"`
}

// Edit performs an exact string replacement in a file, mirroring the JS Edit
// tool: old_string must be unique unless replace_all is set.
type Edit struct {
	schema *schema.Schema
}

// NewEdit constructs the Edit tool.
func NewEdit() (*Edit, error) {
	s, err := schema.For[EditInput]()
	if err != nil {
		return nil, fmt.Errorf("edit: build schema: %w", err)
	}
	return &Edit{schema: s}, nil
}

func (e *Edit) Name() string { return "Edit" }

func (e *Edit) Description(context.Context) (string, error) {
	return "Performs an exact string replacement in a file. file_path may be absolute or " +
		"relative to the working directory. old_string must be non-empty and match exactly (including " +
		"whitespace) and be unique in the file, unless replace_all is true. new_string " +
		"must differ from old_string.", nil
}

func (e *Edit) InputSchema() json.RawMessage { return e.schema.Raw }

func (e *Edit) ValidateInput(raw json.RawMessage) error {
	if err := e.schema.Validate(raw); err != nil {
		return err
	}
	var in EditInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.FilePath) == "" {
		return fmt.Errorf("file_path is required")
	}
	// An empty old_string matches between every rune: replace_all would splice
	// new_string all through the file, and a single edit fails as "not unique".
	if in.OldString == "" {
		return fmt.Errorf("old_string must not be empty; use Write to create a file or replace its whole content")
	}
	if in.OldString == in.NewString {
		return fmt.Errorf("old_string and new_string must differ")
	}
	return nil
}

// PermissionRequest: the rule specifier is the target file path.
func (e *Edit) PermissionRequest(raw json.RawMessage) permission.PermissionRequest {
	var in EditInput
	_ = json.Unmarshal(raw, &in)
	return permission.PermissionRequest{Specifier: in.FilePath}
}

// CheckPermissions: Edit is a file-mutating (edit-class) tool.
func (e *Edit) CheckPermissions(pctx permission.Context, _ permission.PermissionRequest) permission.Decision {
	return editClassDecision(pctx)
}

func normalizeEditStrings(oldString, newString, content string) (string, string) {
	oldNorm := normalizeEditNewlines(oldString, content)
	newNorm := newString
	if oldNorm != oldString {
		switch {
		case strings.Contains(oldNorm, "\r\n") && !strings.Contains(oldString, "\r\n"):
			newNorm = strings.ReplaceAll(strings.ReplaceAll(newString, "\r\n", "\n"), "\n", "\r\n")
		case !strings.Contains(oldNorm, "\r\n") && strings.Contains(oldString, "\r\n"):
			newNorm = strings.ReplaceAll(newString, "\r\n", "\n")
		}
	}
	return oldNorm, newNorm
}

func normalizeEditNewlines(s, content string) string {
	if strings.Contains(content, s) {
		return s
	}
	if strings.Contains(s, "\r\n") && !strings.Contains(content, "\r\n") {
		lf := strings.ReplaceAll(s, "\r\n", "\n")
		if strings.Contains(content, lf) {
			return lf
		}
	}
	if strings.Contains(s, "\n") && strings.Contains(content, "\r\n") {
		crlf := strings.ReplaceAll(s, "\n", "\r\n")
		if strings.Contains(content, crlf) {
			return crlf
		}
	}
	return s
}

func editNotFoundMessage(content, oldString string) string {
	msg := "old_string not found in file. No edits were made."
	if suggestion := editHint(content, oldString); suggestion != "" {
		msg += " " + suggestion
	}
	return msg
}

func editHint(content, oldString string) string {
	trimmed := strings.TrimSpace(oldString)
	if trimmed == "" {
		return "old_string is empty or whitespace-only."
	}
	if strings.Contains(content, trimmed) {
		return "Hint: the trimmed text exists; check leading/trailing whitespace or indentation."
	}
	return "Hint: old_string must match exactly, including whitespace. Use Read immediately before Edit and include surrounding unchanged context."
}

func (e *Edit) Execute(_ context.Context, tctx Context, raw json.RawMessage) ([]Result, error) {
	var in EditInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	in.FilePath = resolveExistingPath(tctx, in.FilePath) // relative to the working dir; see pathrepair.go

	data, err := os.ReadFile(in.FilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return []Result{{Content: fmt.Sprintf("File does not exist: %s", in.FilePath), IsError: true}}, nil
		}
		return []Result{{Content: fmt.Sprintf("Error reading file: %v", err), IsError: true}}, nil
	}
	content := string(data)

	oldString, newString := normalizeEditStrings(in.OldString, in.NewString, content)
	count := strings.Count(content, oldString)

	// Whitespace-tolerant fallback: weaker models routinely get leading/trailing
	// whitespace or blank lines slightly wrong and then retry the identical Edit
	// forever. When the exact text isn't found, try to locate the block by
	// comparing lines trimmed of surrounding whitespace; if exactly one block
	// matches, edit that real span. Only for single (non-replace_all) edits, and
	// only on a unique match, so we never silently edit the wrong place.
	flexible := false
	if count == 0 && !in.ReplaceAll {
		if span, ok := flexibleMatch(content, oldString); ok {
			oldString = span
			count = 1
			flexible = true
		}
	}

	if count == 0 {
		if starts := flexibleMatches(content, oldString); len(starts) > 0 {
			return []Result{{Content: fmt.Sprintf("old_string does not match exactly. Ignoring indentation it matches %d place(s), at %s. No edits were made. "+
				"Copy the file's exact whitespace, and include enough surrounding lines to pick one.", len(starts), lineList(starts)), IsError: true}}, nil
		}
		return []Result{{Content: editNotFoundMessage(content, oldString), IsError: true}}, nil
	}
	if count > 1 && !in.ReplaceAll {
		return []Result{{Content: fmt.Sprintf("old_string is not unique (%d matches, at %s). Provide more context or set replace_all=true.", count, lineList(exactMatches(content, oldString))), IsError: true}}, nil
	}

	// Where the change starts, for the frontend's hunk (Result.Data). The
	// first occurrence, which is the only one without replace_all.
	line := 0
	if i := strings.Index(content, oldString); i >= 0 {
		line = strings.Count(content[:i], "\n") + 1
	}
	var updated string
	if in.ReplaceAll {
		updated = strings.ReplaceAll(content, oldString, newString)
	} else {
		updated = strings.Replace(content, oldString, newString, 1)
	}

	// Atomic, and keeps the original file mode.
	if err := writeFileAtomic(in.FilePath, []byte(updated), 0o644); err != nil {
		return []Result{{Content: fmt.Sprintf("Error writing file: %v", err), IsError: true}}, nil
	}

	n := 1
	if in.ReplaceAll {
		n = count
	}
	noun := "replacements"
	if n == 1 {
		noun = "replacement"
	}
	msg := fmt.Sprintf("Edited %s (%d %s)", in.FilePath, n, noun)
	if flexible {
		msg += " — old_string was matched ignoring surrounding whitespace; verify the result with Read if it matters."
	}
	r := Result{Content: msg}
	if line > 0 {
		r.Data = map[string]any{"line": line}
	}
	return []Result{r}, nil
}

// flexibleMatch locates oldString in content allowing per-line differences in
// leading/trailing whitespace (the common way a model's old_string drifts from
// the file). It compares the two as sequences of trimmed lines and, when
// exactly one window of content matches, returns that window's original text
// (with the file's real whitespace) so the caller can do an exact replacement.
// It returns ("", false) on zero or multiple matches — ambiguity is never
// resolved silently.
func flexibleMatch(content, oldString string) (string, bool) {
	starts := flexibleMatches(content, oldString)
	if len(starts) != 1 {
		return "", false // none, or ambiguous
	}
	n := strings.Count(strings.TrimRight(oldString, "\n"), "\n") + 1
	lines := strings.Split(content, "\n")
	return strings.Join(lines[starts[0]-1:starts[0]-1+n], "\n"), true
}

// exactMatches lists the lines (from 1) where s occurs in content.
func exactMatches(content, s string) []int {
	var starts []int
	for at := 0; s != ""; {
		i := strings.Index(content[at:], s)
		if i < 0 {
			break
		}
		starts = append(starts, 1+strings.Count(content[:at+i], "\n"))
		at += i + len(s)
	}
	return starts
}

// lineList writes line numbers for a message, the first few of many.
func lineList(lines []int) string {
	const most = 10
	var b strings.Builder
	b.WriteString("line")
	if len(lines) != 1 {
		b.WriteString("s")
	}
	for i, n := range lines {
		if i == most {
			fmt.Fprintf(&b, " and %d more", len(lines)-most)
			break
		}
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, " %d", n)
	}
	return b.String()
}

// flexibleMatches lists the lines (from 1) where flexibleMatch's comparison
// succeeds.
func flexibleMatches(content, oldString string) []int {
	oldLines := strings.Split(strings.TrimRight(oldString, "\n"), "\n")
	if len(oldLines) == 0 || (len(oldLines) == 1 && strings.TrimSpace(oldLines[0]) == "") {
		return nil // nothing meaningful to match
	}
	contentLines := strings.Split(content, "\n")
	if len(oldLines) > len(contentLines) {
		return nil
	}

	trimmedEqual := func(start int) bool {
		for k, ol := range oldLines {
			if strings.TrimSpace(contentLines[start+k]) != strings.TrimSpace(ol) {
				return false
			}
		}
		return true
	}

	var starts []int
	for i := 0; i+len(oldLines) <= len(contentLines); i++ {
		if trimmedEqual(i) {
			starts = append(starts, i+1)
		}
	}
	return starts
}
