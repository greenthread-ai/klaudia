package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What a tool says when a call cannot work has to tell the model what would.
func TestMessagesAModelCanActOn(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"sub/a.go":  "package a\n",
		"twice.txt": "if x {\n\tdo()\n}\nother\nif x {\n\t\tdo()\n}\nsame\nsame\n",
		"empty.txt": "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk := func(tool Tool, err error) Tool {
		if err != nil {
			t.Fatal(err)
		}
		return tool
	}
	glob, gerr := NewGlob()
	grep, rerr := NewGrep()
	edit, eerr := NewEdit()
	read, derr := NewRead()
	tests := []struct {
		name  string
		tool  Tool
		input map[string]any
		want  string
		isErr bool
	}{
		{"glob, absolute pattern", mk(glob, gerr), map[string]any{"pattern": dir + "/**/*.go"}, filepath.Join(dir, "sub", "a.go"), false},
		{"glob, missing directory", glob, map[string]any{"pattern": "*.go", "path": "nowhere"}, "nowhere", true},
		{"glob, nothing there", glob, map[string]any{"pattern": "*.rs"}, "No files found", false},
		{"grep, bad pattern", mk(grep, rerr), map[string]any{"pattern": "foo("}, "RE2", true},
		{"grep, missing directory", grep, map[string]any{"pattern": "foo", "path": "nowhere"}, "nowhere", true},
		{"edit, several near matches", mk(edit, eerr), map[string]any{"file_path": "twice.txt", "old_string": "if x {\n  do()\n}", "new_string": "y"}, "2 place(s), at lines 1, 5", true},
		{"edit, not unique", edit, map[string]any{"file_path": "twice.txt", "old_string": "same", "new_string": "y"}, "2 matches, at lines 8, 9", true},
		{"read, past the end", mk(read, derr), map[string]any{"file_path": "twice.txt", "offset": 500}, "offset 500 is past the end: the file has 9 line(s)", false},
		{"read, empty", read, map[string]any{"file_path": "empty.txt"}, "empty", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.input)
			res, err := tc.tool.Execute(context.Background(), Context{WorkingDir: dir}, raw)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(res[0].Content, tc.want) || res[0].IsError != tc.isErr {
				t.Errorf("error=%v %q, want error=%v with %q", res[0].IsError, res[0].Content, tc.isErr, tc.want)
			}
		})
	}
	agent, err := NewAgent(nil, []AgentTypeInfo{{Name: "Explore"}, {Name: "Plan"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.ValidateInput(json.RawMessage(`{"description":"d","prompt":"p","subagent_type":"nope"}`)); err == nil || !strings.Contains(err.Error(), "Explore, Plan") {
		t.Errorf("unknown type: %v, want the valid ones listed", err)
	}
}
