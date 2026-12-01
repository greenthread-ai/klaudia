package tui

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/colorprofile"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// The gallery renders a working session — tool calls, output, edits, a
// failure and the live status region — through the real Model, as one SVG
// per theme, for judging the transcript's look by eye:
//
//	go test ./internal/tui -run Gallery -gallery=/tmp/gallery
//
// It asserts nothing and writes nothing unless -gallery is given.
var galleryDir = flag.String("gallery", "", "write SVG renders of a sample session into this directory")

func TestGallery(t *testing.T) {
	if *galleryDir == "" {
		t.Skip("pass -gallery=<dir> to render")
	}
	if err := os.MkdirAll(*galleryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func(p colorprofile.Profile) { termProfile = p }(termProfile)
	termProfile = colorprofile.TrueColor
	defer applyChromeTheme(defaultChromePalette)
	for _, th := range renderThemes {
		frame := gallerySession(t, th.id)
		path := filepath.Join(*galleryDir, th.id+".svg")
		if err := os.WriteFile(path, []byte(frameSVG(frame, th.palette)), 0o644); err != nil {
			t.Fatal(err)
		}
		if th.id == "klaudia" {
			_ = os.WriteFile(filepath.Join(*galleryDir, "klaudia.txt"), []byte(frame), 0o644)
		}
	}
}

func gallerySession(t *testing.T, theme string) string {
	t.Helper()
	m := newTestModel()
	m.resize(132, 60)
	m.ready = true
	m.setTheme(theme) // chrome, input and Markdown, as /theme does
	ev := func(e agent.Event) { m.renderEvent(e) }
	n := 0
	tool := func(name string, input map[string]any, content string, isErr bool) {
		n++
		id := "t" + string(rune('a'+n))
		ev(agent.Event{Type: agent.EventToolUse, ToolName: name, ToolUseID: id, Input: input})
		ev(agent.Event{Type: agent.EventToolResult, ToolName: name, ToolUseID: id, Content: content, IsError: isErr})
	}
	say := func(s string) {
		ev(agent.Event{Type: agent.EventAssistant, Text: s + "\n"})
	}

	m.state = stateRunning
	tool("Bash", map[string]any{"command": "python3 - <<'EOF'\np='src/backends/metal/metal_backend.m'\ns=open(p).read()\ns=s.replace('''batch''', '''batch2''')\nEOF"},
		"/opt/homebrew/bin/bash: -c: line 116: unexpected EOF while looking for matching `''\n\n[exit code 2]", true)
	tool("Bash", map[string]any{"command": "grep -n 'score_batch = \\|batchPipeline' src/backends/cpu/*.c src/backends/metal/*.m"},
		"src/backends/cpu/cpu_opt.c:160:    .score_batch = cpu_opt_score_batch,\nsrc/backends/cpu/cpu_ref.c:108:    .score_batch = cpu_ref_score_batch,\nsrc/backends/metal/metal_backend.m:338:    .score_batch = metal", false)
	say("All three backends have batch kernels; only my trailing grep failed, on quoting. Next is the coalescing in `engine.c`:")
	tool("Edit", map[string]any{"file_path": "src/core/topk.c", "old_string": "uint32_t mem_topk(const mem_snapshot *s, const float *scores,\n                  size_t n)", "new_string": "uint32_t mem_topk(const mem_snapshot *s, const float *scores,\n                  const mem_row_range *ranges, size_t nranges)"},
		"The file src/core/topk.c has been updated successfully.", false)
	tool("Bash", map[string]any{"command": "make build/test/test_core 2>&1 | grep -E 'error|warning' | head -20"},
		strings.Repeat("cc -std=c17 -Wall -Wextra -Wpedantic -Wshadow -Wstrict-prototypes -Wvla -Wformat=2 -Werror -Iinclude -Ithird_party/sqlite -Isrc/core -Ibuild/gen -DMEM_HAVE_METAL -O2 -g -DMEM_ENABLE_TEST_HOOKS -c tests/c/test_core.c -o build/test/obj/tests/c/test_core.o\n", 3)+
			"cpu-neon batched parity: 480 searches, 367 submissions, 184 batched queries, mismatches 0\nconcurrency: 144367 check", false)
	ev(agent.Event{Type: agent.EventToolUse, ToolName: "Bash", ToolUseID: "py", Input: map[string]any{"command": "python3 tools/add_batching.py src/core/engine.c"}})
	ev(agent.Event{Type: agent.EventToolResult, ToolName: "Bash", ToolUseID: "py", Content: "inserted 1 section",
		Data: map[string]any{"changed": []tools.FileChange{{Path: "src/core/engine.c", Known: true,
			Before: "static mem_status scratch_get(mem_db *db);\n\nint run(void) {\n    return 0;\n}\n",
			After:  "static mem_status scratch_get(mem_db *db);\n\n/* batching */\nstatic void coalesce(mem_db *db);\n\nint run(void) {\n    return 0;\n}\n"}}}})
	say("Wiring is clean. Now the complete suite: tests, both sanitizers, Metal and the SDK.")
	ev(agent.Event{Type: agent.EventToolUse, ToolName: "Bash", ToolUseID: "live",
		Input: map[string]any{"command": "make test && make sanitize && make tsan && make test-metal && make sdk-test"}})
	now := time.Now()
	m.clock.begin(now.Add(-7 * time.Minute))
	m.lastEventAt = now.Add(-75 * time.Second)
	m.activeToolStart = now.Add(-75 * time.Second)
	m.now = func() time.Time { return now }
	return m.transcript.String() + "\n" + m.frame()
}
