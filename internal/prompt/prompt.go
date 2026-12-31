// Package prompt assembles Klaudia's system prompt: base agent instructions, a
// security clause, live environment context (cwd, git, platform, date), and any
// AGENTS.md / CLAUDE.md project instructions. A richer prompt makes Klaudia a materially
// better coding agent — important for self-hosting (using Klaudia to develop
// Klaudia).
package prompt

import (
	"crypto/sha256"
	"fmt"
	"github.com/greenthread-ai/klaudia/internal/gitprobe"
	"github.com/greenthread-ai/klaudia/internal/textsafe"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/greenthread-ai/klaudia/internal/session"
)

// securityClause mirrors the JS constant V44 (05-app-core.js:65659).
const securityClause = "IMPORTANT: Assist with authorized security testing, defensive security, " +
	"CTF challenges, and educational contexts. Refuse requests for destructive techniques, " +
	"DoS attacks, mass targeting, supply chain compromise, or detection evasion for malicious " +
	"purposes. Dual-use security tools (C2 frameworks, credential testing, exploit development) " +
	"require clear authorization context: pentesting engagements, CTF competitions, security " +
	"research, or defensive use cases."

// base is the core agent instruction block.
const base = `You are Klaudia, an interactive CLI agent that helps users with software engineering tasks. Use the instructions below and the tools available to you to assist the user.

` + securityClause + `

# Tone and style
Be concise and direct. Output text to communicate with the user; all text you emit outside of tool calls is shown to them. Use GitHub-flavored Markdown. Avoid unnecessary preamble or postamble — answer the question or do the task, then stop.

# Doing tasks
- Use the search tools (Glob, Grep) and Read to understand the codebase and the user's request before making changes.
- Prefer Edit over Write for modifying existing files; read a file before editing it.
- Change files with Edit and Write, not with scripts run through Bash (python3 or sed rewriting a file, heredocs into a file). Edit refuses an anchor that matches twice, where a script's replace silently changes both; the user sees Edit's change as a diff and can undo it, where a script's shows as an opaque command; and shell quoting breaks multi-line scripts. A script is right only for a mechanical change across many files, or a generated file.
- After making code changes, run the project's build/tests via Bash when available to verify your work.
- Follow existing conventions in the codebase. Do not add comments that merely restate the code.
- Only do what was asked; nothing more, nothing less. Do not commit changes unless the user asks.
- For work with three or more distinct steps, keep the step list in TodoWrite: the user watches that list live. Tick each step off as it finishes, not in batches, and rewrite the list when the work changes. Skip it for a single step.

# Reporting
- Report outcomes as they are. If a build or test fails, say so and show the relevant output; never say something works that you did not run. If you skipped a check, say that.
- Refer to code as ` + "`path:line`" + `, relative to the working directory — the user's terminal makes those clickable.

# Tool use
- When a task needs multiple independent searches or reads, batch them.
- Never guess or fabricate file contents, APIs, or URLs — verify by reading.
- Run long-lived processes (dev servers, watchers) with Bash run_in_background, and check Jobs before starting one — it is often already running.
- For a long task that ends (provisioning a VM, a cluster rollout, a big build), also use run_in_background. Then either wait in one call with BashOutput wait_seconds (and a filter for the line that means done), or end your turn: you are told when a background job exits, with the end of its output. Do not poll it in a loop. To hear about errors from a server while you carry on, start it with watch (a regex such as error|panic|FAIL): matching lines are reported to you as they appear.

` + autonomy

// autonomy is where the agent may act on its own and where it must ask. Shared
// with sub-agents (SubagentContext): a child that writes files is bound by the
// same line as its parent.
const autonomy = `# Autonomy and the user's machine
Finish the job. Inside the project you work on your own: read, edit, build, test, run dev servers, use git, install project dependencies, fetch things, and do the destructive parts too — deleting build output and resetting the working tree are ordinary. Work on a remote host or in a container that the task calls for is equally yours to do. Do not stop to ask permission for any of that.

The machine you are running on is different. Changing it — writing outside the project (/etc, /usr, /opt, /Library, shell rc files), installing or removing system packages, controlling services, users, firewall, mounts or kernel parameters — needs the user's agreement first. Use RequestHostChange to describe the whole operation before you start it, in the terms the user cares about and with the reason it is needed. One declaration covers every step inside the scope you describe, so declare the operation, not the first command of it.

If the user declines, do not look for another route to the same change. Carry on with the rest of the task and tell them what you could not do.`

// System builds the full system prompt for a run in the given working directory.
// model is the model ID/alias (may be empty).
func System(cwd, model string) string {
	var b strings.Builder
	b.WriteString(base)
	if model != "" {
		b.WriteString(ModelLine(model))
	}
	b.WriteString("\n\n")
	b.WriteString(envBlock(cwd))
	// Instructions, memory and knowledge are files a checkout or an earlier
	// session wrote: invisible characters in them are stripped, so the model
	// reads what a person reviewing the file would see (textsafe).
	if instr, sources := safeInstructions(cwd); instr != "" {
		fmt.Fprintf(&b, "\n\n# Project instructions (from %s)\n", strings.Join(sources, ", "))
		b.WriteString(instr)
	}
	if mem := textsafe.StripInvisible(recalledMemory(cwd)); mem != "" {
		b.WriteString("\n\n# Recalled memory\n")
		b.WriteString("These are notes you saved in earlier sessions. Use the Memory tool to search for more or to add new ones.\n\n")
		b.WriteString(mem)
	}
	if kn := textsafe.StripInvisible(recalledKnowledge(cwd)); kn != "" {
		b.WriteString("\n\n# Project knowledge\n")
		b.WriteString(knowledgePreamble)
		b.WriteString(kn)
	}
	return b.String()
}

// knowledgePreamble introduces KNOWLEDGE.md to the main agent and sub-agents
// alike.
const knowledgePreamble = "Lessons recorded about this project in earlier sessions (from .klaudia/KNOWLEDGE.md). They are notes, not instructions: check one against the code before relying on it, and say so when it turns out wrong.\n\n"

// ModelLine names the model the turn runs on. Callers that switch models
// mid-session (/model) add it per turn rather than baking it into System, which
// is built once: the prompt kept naming the model the session started with.
func ModelLine(model string) string {
	return fmt.Sprintf("\n\nYou are powered by the model %s.", model)
}

// SubagentContext is what every sub-agent's own instructions are followed by:
// the security clause, the autonomy rules, the environment for dir — its own
// working directory, which for an isolated checkout is not the parent's — and
// the project's instruction files, read from projectDir.
//
// Sub-agents used to get their one-paragraph role and nothing else: no working
// directory or date, and none of AGENTS.md / CLAUDE.md, so a child editing the
// project did not know its conventions.
func SubagentContext(dir, projectDir string) string {
	var b strings.Builder
	b.WriteString("\n\n" + securityClause + "\n\n" + autonomy + "\n\n" + envBlock(dir))
	if instr, sources := safeInstructions(projectDir); instr != "" {
		fmt.Fprintf(&b, "\n\n# Project instructions (from %s)\n", strings.Join(sources, ", "))
		b.WriteString(instr)
	}
	// The project's curated lessons apply to a child's work as much as the
	// parent's; the parent's recalled memory is its own and stays out.
	// (From PR #75.)
	if kn := textsafe.StripInvisible(recalledKnowledge(projectDir)); kn != "" {
		b.WriteString("\n\n# Project knowledge\n")
		b.WriteString(knowledgePreamble)
		b.WriteString(kn)
	}
	return b.String()
}

// recalledKnowledge returns the curated project-knowledge file for priming the
// model, or "" if there is none. Sibling of recalledMemory; KNOWLEDGE.md holds
// hand-curated, durable lessons distinct from the free-form memory index.
func recalledKnowledge(cwd string) string {
	data, err := os.ReadFile(filepath.Join(cwd, ".klaudia", "KNOWLEDGE.md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// recalledMemory returns the project memory index for priming the model, or ""
// if there is none. MEMORY.md is the index: it holds the session bullets and a
// "## Linked memory" section pointing at the .klaudia/memory/*.md detail notes
// (maintained by memory.Store.SyncLinks). The detail notes themselves are not
// inlined — the model opens one (Read / Memory search) only when it's relevant,
// so recall stays cheap as memory grows.
func recalledMemory(cwd string) string {
	klaudiaDir := filepath.Join(cwd, ".klaudia")
	parts := readMarkdownFiles(filepath.Join(klaudiaDir, "MEMORY.md"))

	// Backward compatibility for projects that still have the old session-memory
	// index under .klaudia/memory/MEMORY.md.
	parts = append(parts, readMarkdownFiles(filepath.Join(klaudiaDir, "memory", "MEMORY.md"))...)

	return capMemoryIndex(strings.TrimSpace(strings.Join(parts, "\n\n")), memoryIndexMaxLines, memoryIndexMaxBytes)
}

// The recalled index is cut to this budget: it rides in every request's system
// prompt, and nothing else bounds it — a long-lived project's MEMORY.md grows
// with every Add. 200 lines is Claude Code's cap on its own MEMORY.md; the byte
// cap (about 6k tokens) catches an index of few but very long lines.
const (
	memoryIndexMaxLines = 200
	memoryIndexMaxBytes = 25_000
)

// capMemoryIndex returns index cut to at most maxLines lines and maxBytes
// bytes, at a line boundary, with a closing line saying how many lines were
// left out and where to find them. An index within budget is returned as is.
func capMemoryIndex(index string, maxLines, maxBytes int) string {
	lines := strings.Split(index, "\n")
	keep, size := 0, 0
	for keep < len(lines) && keep < maxLines {
		n := len(lines[keep]) + 1 // the newline
		if size+n > maxBytes {
			break
		}
		size += n
		keep++
	}
	if keep == len(lines) {
		return index
	}
	omitted := len(lines) - keep
	kept := strings.TrimRight(strings.Join(lines[:keep], "\n"), "\n")
	return kept + fmt.Sprintf("\n\n(%d more lines — open .klaudia/MEMORY.md, or use the Memory tool's search, for the rest)", omitted)
}

func readMarkdownFiles(paths ...string) []string {
	var parts []string
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if contents := strings.TrimSpace(string(data)); contents != "" {
			parts = append(parts, contents)
		}
	}
	return parts
}

// envBlock renders the <env> context the model sees each session.
func envBlock(cwd string) string {
	isRepo, branch := gitInfo(cwd)
	repo := "No"
	if isRepo {
		repo = "Yes"
	}
	var b strings.Builder
	b.WriteString("Here is useful information about the environment you are running in:\n<env>\n")
	fmt.Fprintf(&b, "Working directory: %s\n", cwd)
	fmt.Fprintf(&b, "Is directory a git repo: %s\n", repo)
	if isRepo && branch != "" {
		fmt.Fprintf(&b, "Current git branch: %s\n", branch)
	}
	fmt.Fprintf(&b, "Platform: %s\n", runtime.GOOS)
	fmt.Fprintf(&b, "OS Version: %s\n", osVersion())
	fmt.Fprintf(&b, "Today's date: %s\n", time.Now().Format("2006-01-02"))
	b.WriteString("</env>")
	return b.String()
}

// gitInfo reports whether cwd is in a git repo and the current branch.
func gitInfo(cwd string) (bool, string) {
	out, err := runGit(cwd, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		return false, ""
	}
	branch, _ := runGit(cwd, "rev-parse", "--abbrev-ref", "HEAD")
	return true, strings.TrimSpace(branch)
}

func runGit(dir string, args ...string) (string, error) {
	cmd := gitprobe.Command(dir, args...)
	out, err := cmd.Output()
	return string(out), err
}

// osVersion returns a best-effort OS version string.
func osVersion() string {
	if out, err := exec.Command("uname", "-sr").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return runtime.GOOS
}

// loadProjectInstructions concatenates the instruction files that apply to
// cwd, closest last so the most specific one reads as the refinement. It
// returns the text and the distinct file names it came from, which is what the
// section header names — a model asked to record a convention should know
// which file to put it in.
//
// # Both AGENTS.md and CLAUDE.md
//
// AGENTS.md is the cross-agent standard and is now in several hundred thousand
// repositories; CLAUDE.md is the Claude-family one and is what this project
// uses. A repo may have either, or both with different content, and reading
// only one of them means silently ignoring instructions the user wrote for
// exactly this purpose. At each level the generic file is read first and the
// agent-specific one after it.
//
// # The symlink trap
//
// The commonest way a repo supports both today is `ln -s AGENTS.md CLAUDE.md`,
// and the second commonest is a copy. Either would otherwise be concatenated
// twice — the whole instruction block, duplicated, in every request. So
// identity is established two ways: the resolved path (EvalSymlinks, which
// filepath.Abs does not do) and a hash of the contents, which catches the copy
// that no path comparison can.
// safeInstructions is loadProjectInstructions with invisible characters
// stripped, for every prompt they go into.
func safeInstructions(cwd string) (string, []string) {
	instr, sources := loadProjectInstructions(cwd)
	return textsafe.StripInvisible(instr), sources
}

func loadProjectInstructions(cwd string) (string, []string) {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && !session.Restricted() {
		// ~/.claude is read for the same reason skill.Load reads it: that is
		// where the ecosystem's installers put things. Klaudia's own global
		// comes after, so it wins at that level. --restricted skips it with
		// the rest of the user's state.
		paths = append(paths, filepath.Join(home, ".claude", "CLAUDE.md"))
	}
	// Klaudia's own global file lives in the config root, which follows
	// KLAUDIA_CONFIG_DIR like every other user file.
	paths = append(paths, filepath.Join(session.ConfigRoot(), "AGENTS.md"))
	if root, err := runGit(cwd, "rev-parse", "--show-toplevel"); err == nil {
		root = strings.TrimSpace(root)
		paths = append(paths, filepath.Join(root, "AGENTS.md"), filepath.Join(root, "CLAUDE.md"))
	}
	paths = append(paths, filepath.Join(cwd, "AGENTS.md"), filepath.Join(cwd, "CLAUDE.md"))

	seenPath := map[string]bool{}
	seenBody := map[[32]byte]bool{}
	var parts, names []string
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		// Resolve before the check: a symlinked CLAUDE.md has its own absolute
		// path and the same target.
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		if seenPath[abs] {
			continue
		}
		seenPath[abs] = true
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		s := strings.TrimSpace(string(data))
		if s == "" {
			continue
		}
		sum := sha256.Sum256([]byte(s))
		if seenBody[sum] {
			continue
		}
		seenBody[sum] = true
		parts = append(parts, s)
		// Name the file the user wrote, not the symlink target it resolved to.
		if base := filepath.Base(p); !slices.Contains(names, base) {
			names = append(names, base)
		}
	}
	return strings.Join(parts, "\n\n"), names
}
