package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/greenthread-ai/klaudia/internal/native/search"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/schema"
)

// GlobInput is the Glob tool's input.
type GlobInput struct {
	Pattern string `json:"pattern" jsonschema:"description=The glob pattern to match files against (e.g. **/*.go)"`
	Path    string `json:"path,omitempty" jsonschema:"description=The directory to search in (defaults to the current working directory)"`
}

// Glob finds files matching a glob pattern, sorted by modification time.
type Glob struct {
	schema *schema.Schema
}

// NewGlob constructs the Glob tool.
func NewGlob() (*Glob, error) {
	s, err := schema.For[GlobInput]()
	if err != nil {
		return nil, fmt.Errorf("glob: build schema: %w", err)
	}
	return &Glob{schema: s}, nil
}

func (g *Glob) Name() string { return "Glob" }

// ConcurrencySafe: a pure directory walk with no shared state.
func (g *Glob) ConcurrencySafe() bool { return true }

func (g *Glob) Description(context.Context) (string, error) {
	return "Fast file pattern matching. Supports glob patterns like \"**/*.js\" or \"src/**/*.ts\". " +
		"Returns matching file paths sorted by modification time (newest first). " +
		"Skips files ignored by .gitignore/.ignore and hidden (dot) files unless the pattern " +
		"or path names them (e.g. \".github/**/*.yml\", \"dist/*.js\", \".env*\").", nil
}

func (g *Glob) InputSchema() json.RawMessage { return g.schema.Raw }

func (g *Glob) ValidateInput(raw json.RawMessage) error { return g.schema.Validate(raw) }

// PermissionRequest: Glob is read-only.
func (g *Glob) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}

func (g *Glob) CheckPermissions(pctx permission.Context, _ permission.PermissionRequest) permission.Decision {
	return allowAlways(pctx)
}

func (g *Glob) Execute(ctx context.Context, tctx Context, raw json.RawMessage) ([]Result, error) {
	var in GlobInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	root := in.Path
	if root == "" {
		root = tctx.WorkingDir
	} else {
		root = resolvePath(tctx, root)
	}
	pattern := in.Pattern
	if filepath.IsAbs(pattern) {
		// Patterns match relative to the root, so an absolute one matched
		// nothing and read as "no such files".
		var base string
		base, pattern = doublestar.SplitPattern(filepath.ToSlash(pattern))
		root = filepath.FromSlash(base)
	}
	if _, err := os.Stat(root); err != nil {
		return []Result{{Content: fmt.Sprintf("Error: cannot search %s: %v", root, err), IsError: true}}, nil
	}
	files, err := search.Glob(search.GlobOptions{Root: root, Pattern: pattern, Ctx: ctx})
	if err != nil {
		return []Result{{Content: fmt.Sprintf("Error: %v", err), IsError: true}}, nil
	}
	if len(files) == 0 {
		return []Result{{Content: "No files found"}}, nil
	}
	return []Result{{Content: strings.Join(files, "\n")}}, nil
}
