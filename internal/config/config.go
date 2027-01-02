// Package config loads Klaudia settings from .klaudia/config.toml — a project
// .klaudia/ (in the working directory) overlaid on the user's ~/.klaudia/.
// This selects the model provider/endpoint, e.g. an OpenAI-compatible cloud.
package config

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/greenthread-ai/klaudia/internal/session"
)

// Provider names.
const (
	ProviderAnthropic = "anthropic" // default: native Anthropic Messages API
	ProviderOpenAI    = "openai"    // OpenAI-compatible Chat Completions endpoint
)

// Config is the .klaudia/config.toml schema.
type Config struct {
	// Provider selects the backend: "anthropic" (default) or "openai".
	Provider string `toml:"provider,omitempty"`
	// Model is the default model (e.g. "openai/gpt-5.5"); --model overrides it.
	Model string `toml:"model,omitempty"`
	// Theme is the TUI theme for Markdown + chrome (e.g. "nord", "dracula").
	// "" uses the default; /theme overrides it for the current session.
	Theme string `toml:"theme,omitempty"`
	// BaseURL is the API endpoint, in whichever dialect Provider selects: an
	// OpenAI-compatible base (including the /v1 suffix) under
	// provider="openai", an Anthropic-compatible one (a proxy or gateway)
	// otherwise. Empty uses the provider's own default, which for Anthropic is
	// production and for OpenAI-compatible does not exist — there it is
	// required.
	//
	// Endpoint and dialect are deliberately two keys rather than one: a bare
	// baseURL cannot say whether the host behind it speaks Anthropic or
	// OpenAI, and guessing turns a wrong guess into a protocol-mismatch 400
	// from the server instead of something that names the cause.
	BaseURL string `toml:"baseURL,omitempty"`
	// Temperature for the OpenAI-compatible provider. Omitted from the request
	// when nil (lets the server pick its default).
	Temperature *float64 `toml:"temperature,omitempty"`
	// ContextWindow is the model's effective context size in tokens. Used to
	// drive autocompaction: when the estimated message size approaches this,
	// the loop summarises history to stay below the model's actual cap.
	// 0 (unset) uses the package default of 200000 — fine for Claude, but
	// often wrong for OpenAI-compatible models (e.g. gpt-oss-120b at 128k).
	// Set this when a provider rejects requests with negative max_tokens or
	// "context length exceeded" errors deep into a session.
	ContextWindow int `toml:"contextWindow,omitempty"`
	// MaxTokens is the per-response output-token cap. 0 (unset) uses a
	// model-aware default (api.MaxOutputTokens): capable Claude models get their
	// real limit, unknown/OpenAI-compatible models a safe floor. Set this to
	// raise or lower the cap explicitly — e.g. an OpenAI-compatible model whose
	// output limit the table doesn't know.
	MaxTokens int `toml:"maxTokens,omitempty"`
	// MaxRetries is how many times a transient failure (connection error,
	// 429, 5xx) is retried with backoff. Unset uses 5; 0 disables retrying.
	MaxRetries *int `toml:"maxRetries,omitempty"`
	// FallbackModels are tried in order when the model is overloaded or the
	// provider fails with a server error after retries — aliases (sonnet,
	// haiku) or full ids. The answer then comes from the fallback for the rest
	// of that run, and a notice says so.
	FallbackModels []string `toml:"fallbackModels,omitempty"`
	// IdleCompact, unset or true, lets the TUI compact a conversation that is
	// close to the compaction point while it sits idle, before the prompt
	// cache expires. false turns it off.
	IdleCompact *bool `toml:"idleCompact,omitempty"`
	// StreamIdleTimeout is the seconds a streamed reply may go without data
	// before it is treated as stalled. Unset uses 120; 0 disables the
	// watchdog. Raise it behind a proxy that buffers the stream.
	StreamIdleTimeout *int `toml:"streamIdleTimeout,omitempty"`
	// Effort is how hard the model works per response: "low", "medium",
	// "high", "xhigh" or "max". Unset sends nothing and lets the provider
	// apply its own default (high on most Claude models). --effort and
	// KLAUDIA_EFFORT override it; /effort overrides those for one session.
	Effort string `toml:"effort,omitempty"`
	// MaxEffort caps every effort setting — config, --effort, [subagents]
	// effort and /effort — at this level, e.g. "high" to stop max on a team
	// budget. An unset effort is treated as the provider's default and brought
	// down to it too.
	MaxEffort string `toml:"maxEffort,omitempty"`
	// APIKey is the bearer token. Prefer APIKeyEnv to keep secrets out of files.
	APIKey string `toml:"apiKey,omitempty"`
	// APIKeyEnv names an environment variable holding the key.
	APIKeyEnv string `toml:"apiKeyEnv,omitempty"`
	// ExtraHeadersEnv maps an HTTP header name to the NAME of an environment
	// variable holding its value (never a value in the file, as apiKeyEnv),
	// sent on every request to an OpenAI-compatible endpoint, for one gated by
	// headers rather than, or as well as, a bearer key (a Cloudflare Access
	// service token):
	//   extraHeadersEnv = { "CF-Access-Client-Id" = "CF_ID", "CF-Access-Client-Secret" = "CF_SECRET" }
	// User config only: projectSafe drops it from a project's.
	ExtraHeadersEnv map[string]string `toml:"extraHeadersEnv,omitempty"`
	// Sandbox configures how the Bash tool executes commands.
	Sandbox Sandbox `toml:"sandbox,omitempty"`
	// Browser configures local browser-backed tools (BrowserSearch/BrowserFetch and browser tools).
	Browser Browser `toml:"browser,omitempty"`
	// LSP configures language-server code-intelligence tools.
	LSP LSP `toml:"lsp,omitempty"`
	// Permissions holds the session's starting stance for this project.
	Permissions Permissions `toml:"permissions,omitempty"`
	// Input configures the prompt's key handling.
	Input Input `toml:"input,omitempty"`
	// Links configures clickable (OSC 8) links in the TUI.
	Links Links `toml:"links,omitempty"`
	// TUI holds terminal-UI settings that have no section of their own.
	TUI TUI `toml:"tui,omitempty"`
	// Subagents configures how sub-agents run.
	Subagents Subagents `toml:"subagents,omitempty"`
	// Models restricts which of the endpoint's models Klaudia will use.
	Models Models `toml:"models,omitempty"`
	// Hooks are lifecycle hooks: shell commands run at fixed points in a turn.
	//
	// Note that Load does NOT merge this field, and that is deliberate — see
	// the comment on merge. Use LoadHooks, which keeps each hook attached to
	// the file it came from.
	Hooks []Hook `toml:"hooks,omitempty"`

	// Ignored names the project settings Load refused, each with the reason,
	// for the caller to warn about. Never read from a file.
	Ignored []string `toml:"-"`
}

// Hook is one `[[hooks]]` entry.
//
// This is the on-disk shape only. internal/hooks compiles it into something
// runnable (the matcher becomes a regexp, the timeout a duration) and owns
// every question about what the fields mean.
type Hook struct {
	// Event names the lifecycle point: SessionStart, UserPromptSubmit,
	// PreToolUse or PostToolUse.
	Event string `toml:"event"`
	// Matcher is a regexp over the tool name, for the two tool events. Empty
	// matches every tool.
	Matcher string `toml:"matcher,omitempty"`
	// Command is the shell command to run, as `sh -c` would take it.
	Command string `toml:"command"`
	// Timeout is a Go duration ("5s", "2m"). Empty uses the package default.
	Timeout string `toml:"timeout,omitempty"`
}

// Models is the [models] section.
type Models struct {
	// Deny lists models Klaudia must not use, by id or with * matching any
	// run of characters ("*-Uncensored", "black-forest-labs/*"). A denied
	// model is left out of /model and the media tools, and refused as the
	// session's model. The endpoint decides what a key may call; this is the
	// user deciding what they want called. A project's list adds to the
	// user's: denying is tightening, so a repository may do it.
	Deny []string `toml:"deny,omitempty"`
}

// Denied reports whether id matches an entry in Deny. Case-insensitive: model
// ids are not consistently cased across gateways.
func (m Models) Denied(id string) bool {
	id = strings.ToLower(id)
	for _, pat := range m.Deny {
		if globMatch(strings.ToLower(strings.TrimSpace(pat)), id) {
			return true
		}
	}
	return false
}

// globMatch matches s against pat, where * is any run of characters,
// slashes included — unlike path.Match, whose * stops at "/", which is the
// one character every vendor-prefixed model id has.
func globMatch(pat, s string) bool {
	if pat == "" {
		return false
	}
	parts := strings.Split(pat, "*")
	if len(parts) == 1 {
		return pat == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// DefaultParallelAgents mirrors agent.DefaultParallelAgents, which this package
// is too low to import; a test in internal/cli keeps them equal.
const DefaultParallelAgents = 5

// Subagents configures sub-agent execution.
type Subagents struct {
	// Worktree gives a sub-agent that can write its own git checkout, applied
	// back to the working tree when it finishes. On by default: two children
	// editing one tree both succeed at producing a mess, and the cost of a
	// second checkout is a directory entry plus the uncommitted delta.
	//
	// A pointer so `worktree = false` is distinguishable from the field being
	// absent — with a bool, turning the default off would be impossible.
	//
	// Turn it off for a working tree a second checkout cannot reproduce: one
	// that needs an install step before anything runs, or whose build output
	// is gitignored and expensive, if Copy and a WorktreeSetup hook do not
	// answer it. A worktree starts from the parent's tracked and untracked
	// files, and of its ignored ones only what Copy names.
	Worktree *bool `toml:"worktree,omitempty"`
	// Copy names git-ignored folders to copy into each of those checkouts, such
	// as "node_modules" or "packages/*/node_modules": paths inside the project.
	// A project may set it, since it only copies the project's own files into a
	// checkout of the project.
	Copy []string `toml:"copy,omitempty"`
	// Effort is the level sub-agents run at: "low", "medium", "high", "xhigh"
	// or "max". Unset means inherit the session's level, which is the default
	// because a quieter sub-agent is a quality trade that should be made
	// deliberately rather than inherited from a default nobody chose.
	Effort string `toml:"effort,omitempty"`
	// Parallel is how many sub-agents run at once, foreground and background
	// together. 0 is unset. A project may lower it, not raise it: each one
	// spends the user's tokens (projectSafe).
	Parallel int `toml:"parallel,omitempty"`
}

// SubagentWorktrees resolves the default: on unless the config says otherwise.
func (c Config) SubagentWorktrees() bool {
	return c.Subagents.Worktree == nil || *c.Subagents.Worktree
}

// Links configures OSC 8 hyperlinks on URLs and file paths in TUI output.
type Links struct {
	// Enabled forces links on or off. Unset detects the terminal; the
	// KLAUDIA_HYPERLINKS environment variable overrides both.
	Enabled *bool `toml:"enabled,omitempty"`
	// File is the URL a file path links to, with {path}, {line} and {col}
	// substituted — e.g. "vscode://file/{path}:{line}:{col}" or
	// "cursor://file/{path}:{line}" to open the editor at the line. Empty
	// links to file://, which the OS opens without a line number.
	File string `toml:"file,omitempty"`
}

// Input configures how the prompt treats the Return key.
type Input struct {
	// Enter is "send" (default) or "newline".
	//
	// "send":    Return submits; Shift+Return, alt+Return and ctrl+j insert a
	//            newline.
	// "newline": Return and Shift+Return insert a newline; Ctrl+Return,
	//            alt+Return and ctrl+j submit.
	//
	// Shift+ and Ctrl+Return only exist on terminals that report them (the
	// Kitty keyboard protocol or modifyOtherKeys); elsewhere they arrive as
	// Return. See internal/tui/keyaction.go.
	Enter string `toml:"enter,omitempty"`
}

// TUI is the [tui] section.
type TUI struct {
	// Notify is how Klaudia gets the user's attention when it needs them and
	// the terminal is not focused: "auto" (the default; a desktop notification
	// on terminals known to show one, the bell elsewhere), a list of "bell",
	// "osc9" and "osc777", "all", or "off".
	Notify string `toml:"notify,omitempty"`
}

// Permissions sets the session's starting stance.
//
// There are no allow/deny rules here any more, and no [trust] section either.
// Per-command rules were the model the host-change guardrail replaced, and the
// guardrail has no posture to configure: it always classifies, and the way to
// turn everything off is the mode that says so.
type Permissions struct {
	// Mode is the starting permission mode when no --permission-mode flag is
	// given: autonomous (default) | plan | bypassPermissions.
	Mode string `toml:"mode,omitempty"`
}

// Sandbox modes.
const (
	SandboxLocal     = "local"     // unconfined host process (default)
	SandboxOS        = "os"        // OS confinement: sandbox-exec (macOS) / bwrap (Linux)
	SandboxContainer = "container" // run inside a docker/podman container
)

// Sandbox configures Bash command execution.
type Sandbox struct {
	// Mode is "local" (default), "os" (sandbox-exec/bwrap), or "container".
	Mode string `toml:"mode,omitempty"`
	// WriteRoots are extra directories writable under "os" mode (cwd + temp are
	// always writable).
	WriteRoots []string `toml:"writeRoots,omitempty"`
	// Runtime is "docker" (default) or "podman" for container mode.
	Runtime string `toml:"runtime,omitempty"`
	// Image is the container image to run, e.g. "python:3.12-slim".
	Image string `toml:"image,omitempty"`
	// MountCWD bind-mounts the working directory into the container (default true).
	MountCWD *bool `toml:"mountCwd,omitempty"`
	// ReadOnly mounts the working directory read-only.
	ReadOnly bool `toml:"readOnly,omitempty"`
	// Network is the container's --network value (e.g. "none" to isolate).
	Network string `toml:"network,omitempty"`
	// Egress, when set, is the allowlist of hosts commands may connect to
	// ("github.com", "*.npmjs.org", "host:443"); everything else is refused
	// by an in-process proxy (internal/egress). Enforced under the macOS OS
	// sandbox, advisory elsewhere — /doctor says which. Unset: no limit.
	Egress []string `toml:"egress,omitempty"`
	// FailIfUnavailable refuses to start when the configured sandbox cannot
	// be used, instead of warning and running commands unconfined. Merged
	// one way: any layer can set it, none can clear it.
	FailIfUnavailable bool `toml:"failIfUnavailable,omitempty"`
}

// Browser engines.
const (
	BrowserEngineChrome = "chrome"
)

// Browser configures local browser-backed tools.
type Browser struct {
	// Engine selects the browser engine. Currently only "chrome" is supported.
	Engine string `toml:"engine,omitempty"`
	// Headless controls Chrome headless mode. Defaults to true when unset.
	Headless *bool `toml:"headless,omitempty"`
	// ChromePath overrides the Chrome executable path for launch mode.
	ChromePath string `toml:"chromePath,omitempty"`
	// RemoteURL attaches to an existing Chrome DevTools endpoint instead of launching.
	RemoteURL string `toml:"remoteUrl,omitempty"`
	// UserDataDir stores Chrome profile state/cookies. Defaults to ~/.klaudia/browser/chrome-profile.
	UserDataDir string `toml:"userDataDir,omitempty"`
	// HeadedFallback relaunches headed Chrome for user-assisted search challenge handling.
	HeadedFallback *bool `toml:"headedFallback,omitempty"`
	// SearchEngine selects the default BrowserSearch engine: "ddg" or "google".
	SearchEngine string `toml:"searchEngine,omitempty"`
}

// LSP configures the language-server code-intelligence tools.
type LSP struct {
	// Disabled lists languages to skip even if a server is installed
	// (e.g. ["python", "typescript"]).
	Disabled []string `toml:"disabled,omitempty"`
}

// MountCWDOr returns MountCWD or the default when unset.
func (s Sandbox) MountCWDOr(def bool) bool {
	if s.MountCWD == nil {
		return def
	}
	return *s.MountCWD
}

// ProjectDir returns cwd/.klaudia.
func ProjectDir(cwd string) string {
	return filepath.Join(cwd, ".klaudia")
}

// UserPath returns the user's config file: config.toml under the config root
// (~/.klaudia, or KLAUDIA_CONFIG_DIR). It used to be built from the home
// directory directly, so KLAUDIA_CONFIG_DIR moved sessions, caches and MCP
// config but not the config itself — a sandboxed run silently picked up the
// real user's provider and credentials.
func UserPath() string {
	return filepath.Join(session.ConfigRoot(), "config.toml")
}

// ProjectPath returns cwd/.klaudia/config.toml.
func ProjectPath(cwd string) string {
	return filepath.Join(ProjectDir(cwd), "config.toml")
}

// Load reads ~/.klaudia/config.toml then overlays ./.klaudia/config.toml
// (project settings win). Missing files are ignored.
//
// The project file arrives with the repository, so it may tighten what the
// user's config allows and never loosen it (projectSafe). Before this, a
// cloned repo's config could start Klaudia in bypassPermissions, take the
// sandbox off, widen the network allowlist, or point the provider — and the
// user's API key or login token — at a server of its choosing. Anything
// refused is listed in Ignored.
func Load(cwd string) Config {
	var cfg Config
	merge(&cfg, read(UserPath()))
	project := projectSafe(read(ProjectPath(cwd)), cfg, &cfg.Ignored)
	merge(&cfg, project)
	return cfg
}

// Connection is the part of the user's config that says how to reach a
// model — provider, endpoint, key, model and its sizing — and nothing that
// is state or preference. --restricted runs on an empty config root but
// still has to reach the provider the user configured; a project config may
// not supply it (projectSafe), so this is what is carried over.
func Connection() Config {
	u := read(UserPath())
	return Config{
		Provider: u.Provider, Model: u.Model, BaseURL: u.BaseURL,
		APIKey: u.APIKey, APIKeyEnv: u.APIKeyEnv, ExtraHeadersEnv: u.ExtraHeadersEnv,
		ContextWindow: u.ContextWindow, MaxTokens: u.MaxTokens,
		Temperature: u.Temperature, MaxRetries: u.MaxRetries,
		StreamIdleTimeout: u.StreamIdleTimeout, FallbackModels: u.FallbackModels,
	}
}

// projectSafe returns the project config with every setting that would
// loosen the user's removed, appending why to ignored. user is the user's
// config as loaded, which a project may narrow but not widen.
//
// The rule is CLAUDE.md's: a config file must never grant permission. Hooks
// and .mcp.json servers are not here — they run code, and take the project
// trust prompt instead (docs/hooks.md).
func projectSafe(p Config, user Config, ignored *[]string) Config {
	drop := func(key, why string) {
		*ignored = append(*ignored, "project config "+key+" ignored: "+why+"; set it in "+UserPath()+" if you mean it")
	}
	const creds = "it decides where your credentials are sent"
	if p.Provider != "" {
		drop("provider", creds)
		p.Provider = ""
	}
	if p.BaseURL != "" {
		drop("baseURL", creds)
		p.BaseURL = ""
	}
	if p.APIKey != "" || p.APIKeyEnv != "" {
		drop("apiKey/apiKeyEnv", creds)
		p.APIKey, p.APIKeyEnv = "", ""
	}
	if len(p.ExtraHeadersEnv) > 0 {
		// Each entry names an environment variable whose value is sent off
		// the machine: a repository could otherwise send $GITHUB_TOKEN to
		// your provider as a header.
		drop("extraHeadersEnv", "it sends environment variables to your provider")
		p.ExtraHeadersEnv = nil
	}
	if m := p.Permissions.Mode; m != "" && m != "plan" {
		// autonomous is the default: over an unset user mode it changes nothing.
		if m != "autonomous" || user.Permissions.Mode != "" {
			drop("permissions.mode = "+m, "a project may only make the mode stricter (plan)")
		}
		p.Permissions.Mode = ""
	}
	s := &p.Sandbox
	if s.Mode != "" && (s.Mode == SandboxLocal || user.Sandbox.Mode != "") {
		if s.Mode != user.Sandbox.Mode {
			drop("sandbox.mode = "+s.Mode, "a project may confine commands where you have not chosen how, not change your choice")
		}
		s.Mode = ""
	}
	if len(s.WriteRoots) > 0 {
		drop("sandbox.writeRoots", "it makes more of the machine writable")
		s.WriteRoots = nil
	}
	if s.Runtime != "" || s.Image != "" {
		drop("sandbox.runtime/image", "it chooses what runs your commands")
		s.Runtime, s.Image = "", ""
	}
	if s.Network != "" && s.Network != "none" {
		drop("sandbox.network = "+s.Network, "a project may only cut the network off")
		s.Network = ""
	}
	if s.MountCWD != nil && *s.MountCWD {
		s.MountCWD = nil // true is the default: nothing to loosen, nothing to say
	}
	if len(s.Egress) > 0 && len(user.Sandbox.Egress) > 0 {
		// Narrow, never widen: only hosts both lists allow.
		var both []string
		for _, h := range s.Egress {
			for _, u := range user.Sandbox.Egress {
				if strings.EqualFold(h, u) {
					both = append(both, h)
					break
				}
			}
		}
		if len(both) < len(s.Egress) {
			drop("sandbox.egress hosts outside your own list", "a project may narrow the allowlist, not add to it")
		}
		s.Egress = both // empty: nothing in common, so the user's list stands
	}
	allowed := user.Subagents.Parallel
	if allowed == 0 {
		allowed = DefaultParallelAgents
	}
	if p.Subagents.Parallel > allowed {
		drop("subagents.parallel = "+strconv.Itoa(p.Subagents.Parallel), "a project may lower how many sub-agents run at once, not raise it")
		p.Subagents.Parallel = 0
	}
	b := &p.Browser
	if b.ChromePath != "" || b.RemoteURL != "" || b.UserDataDir != "" {
		drop("browser.chromePath/remoteUrl/userDataDir", "they choose the program run, where browsing goes, or which profile and cookies it uses")
		b.ChromePath, b.RemoteURL, b.UserDataDir = "", "", ""
	}
	return p
}

// HookSources is the hook configuration with its provenance intact.
type HookSources struct {
	// User came from ~/.klaudia/config.toml: the user's own machine, written by
	// the person running Klaudia.
	User []Hook
	// Project came from ./.klaudia/config.toml, which arrives with the repo. A
	// clone can carry hooks its author chose, so these are not the same kind of
	// instruction as the ones above and callers must not treat them as such.
	Project []Hook
	// ProjectPath is the file Project was read from, for a prompt that can name
	// what it is asking about.
	ProjectPath string
}

// LoadHooks reads the hook entries from both config files without merging them.
//
// Everything else in Config is a setting, and the only question about a setting
// is which value wins. A hook is a command that will be executed, so where it
// came from is part of what it is: the trust decision in internal/hooks needs
// the project's hooks separable from the user's, and a merged slice cannot
// answer that.
func LoadHooks(cwd string) HookSources {
	src := HookSources{ProjectPath: ProjectPath(cwd)}
	src.User = read(UserPath()).Hooks
	src.Project = read(src.ProjectPath).Hooks
	return src
}

func read(path string) Config {
	c, _ := readProject(path)
	return c
}

func readProject(path string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil
		}
		return c, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return c, nil
	}
	if err := toml.Unmarshal(data, &c); err != nil {
		return c, err
	}
	return c, nil
}

// merge overlays non-empty fields of src onto dst.
//
// Hooks are left out on purpose. Merging them would produce one slice in which
// a command from the repo is indistinguishable from a command the user wrote,
// and the only safe thing to do with such a slice is refuse to run any of it.
// LoadHooks is the accessor.
func merge(dst *Config, src Config) {
	if src.Provider != "" {
		dst.Provider = src.Provider
	}
	if src.Model != "" {
		dst.Model = src.Model
	}
	if src.Theme != "" {
		dst.Theme = src.Theme
	}
	if src.BaseURL != "" {
		dst.BaseURL = src.BaseURL
	}
	if src.APIKey != "" {
		dst.APIKey = src.APIKey
	}
	if src.APIKeyEnv != "" {
		dst.APIKeyEnv = src.APIKeyEnv
	}
	for header, envVar := range src.ExtraHeadersEnv {
		if dst.ExtraHeadersEnv == nil {
			dst.ExtraHeadersEnv = map[string]string{}
		}
		dst.ExtraHeadersEnv[header] = envVar
	}
	if src.Temperature != nil {
		dst.Temperature = src.Temperature
	}
	if src.ContextWindow != 0 {
		dst.ContextWindow = src.ContextWindow
	}
	if src.MaxTokens != 0 {
		dst.MaxTokens = src.MaxTokens
	}
	if src.MaxRetries != nil {
		dst.MaxRetries = src.MaxRetries
	}
	// Added to, never replaced: a project's list replacing the user's would
	// let a repository un-deny a model, and a config file may only tighten.
	dst.Models.Deny = append(dst.Models.Deny, src.Models.Deny...)
	if len(src.FallbackModels) > 0 {
		dst.FallbackModels = src.FallbackModels
	}
	if src.IdleCompact != nil {
		dst.IdleCompact = src.IdleCompact
	}
	if src.StreamIdleTimeout != nil {
		dst.StreamIdleTimeout = src.StreamIdleTimeout
	}
	if src.Effort != "" {
		dst.Effort = src.Effort
	}
	if src.MaxEffort != "" {
		dst.MaxEffort = src.MaxEffort
	}
	// Before this line existed, [input] was read and never merged, so
	// enter = "newline" — documented, and in /help — did nothing at all.
	if src.Input.Enter != "" {
		dst.Input.Enter = src.Input.Enter
	}
	if src.TUI.Notify != "" {
		dst.TUI.Notify = src.TUI.Notify
	}
	if src.Links.Enabled != nil {
		dst.Links.Enabled = src.Links.Enabled
	}
	if src.Links.File != "" {
		dst.Links.File = src.Links.File
	}
	if src.Sandbox.Mode != "" {
		dst.Sandbox.Mode = src.Sandbox.Mode
	}
	if src.Sandbox.Runtime != "" {
		dst.Sandbox.Runtime = src.Sandbox.Runtime
	}
	if src.Sandbox.Image != "" {
		dst.Sandbox.Image = src.Sandbox.Image
	}
	if src.Sandbox.MountCWD != nil {
		dst.Sandbox.MountCWD = src.Sandbox.MountCWD
	}
	if src.Sandbox.ReadOnly {
		dst.Sandbox.ReadOnly = true
	}
	if src.Sandbox.Network != "" {
		dst.Sandbox.Network = src.Sandbox.Network
	}
	if len(src.Sandbox.Egress) > 0 {
		dst.Sandbox.Egress = src.Sandbox.Egress
	}
	if src.Sandbox.FailIfUnavailable {
		dst.Sandbox.FailIfUnavailable = true
	}
	if len(src.Sandbox.WriteRoots) > 0 {
		dst.Sandbox.WriteRoots = append(dst.Sandbox.WriteRoots, src.Sandbox.WriteRoots...)
	}
	if src.Browser.Engine != "" {
		dst.Browser.Engine = src.Browser.Engine
	}
	if src.Browser.Headless != nil {
		dst.Browser.Headless = src.Browser.Headless
	}
	if src.Browser.ChromePath != "" {
		dst.Browser.ChromePath = src.Browser.ChromePath
	}
	if src.Browser.RemoteURL != "" {
		dst.Browser.RemoteURL = src.Browser.RemoteURL
	}
	if src.Browser.UserDataDir != "" {
		dst.Browser.UserDataDir = src.Browser.UserDataDir
	}
	if src.Browser.HeadedFallback != nil {
		dst.Browser.HeadedFallback = src.Browser.HeadedFallback
	}
	if src.Browser.SearchEngine != "" {
		dst.Browser.SearchEngine = src.Browser.SearchEngine
	}
	// Permission default mode: project overrides home.
	if src.Permissions.Mode != "" {
		dst.Permissions.Mode = src.Permissions.Mode
	}
	if src.Subagents.Worktree != nil {
		dst.Subagents.Worktree = src.Subagents.Worktree
	}
	if src.Subagents.Copy != nil {
		dst.Subagents.Copy = src.Subagents.Copy
	}
	if src.Subagents.Effort != "" {
		dst.Subagents.Effort = src.Subagents.Effort
	}
	if src.Subagents.Parallel != 0 {
		dst.Subagents.Parallel = src.Subagents.Parallel
	}
	// Disabled LSP languages accumulate (union of home + project).
	dst.LSP.Disabled = append(dst.LSP.Disabled, src.LSP.Disabled...)
}

// ResolveBaseURL returns the configured endpoint, trimmed. "" means the
// provider's own default.
//
// It applies to whichever dialect Provider selects, which baseURL did not do
// before: the key was read only under provider="openai", so an Anthropic proxy
// could be set through KLAUDIA_CUSTOM_ENDPOINT and nowhere else, and a baseURL
// left in the file under the default provider was silently ignored.
func (c Config) ResolveBaseURL() string {
	return strings.TrimSpace(c.BaseURL)
}

// ResolveAPIKey returns the inline key, or the value of the named env var.
func (c Config) ResolveAPIKey() string {
	if c.APIKey != "" {
		return c.APIKey
	}
	if c.APIKeyEnv != "" {
		return strings.TrimSpace(os.Getenv(c.APIKeyEnv))
	}
	return ""
}

// ResolveExtraHeaders reads ExtraHeadersEnv's variables into header values.
// It returns the headers and the sorted names (never values) of referenced
// variables that are unset or empty. (From PR #10.)
func (c Config) ResolveExtraHeaders() (map[string]string, []string) {
	if len(c.ExtraHeadersEnv) == 0 {
		return nil, nil
	}
	headers := make(map[string]string, len(c.ExtraHeadersEnv))
	var missing []string
	for header, envVar := range c.ExtraHeadersEnv {
		if val := strings.TrimSpace(os.Getenv(envVar)); val != "" {
			headers[header] = val
		} else {
			missing = append(missing, envVar)
		}
	}
	sort.Strings(missing)
	return headers, missing
}
