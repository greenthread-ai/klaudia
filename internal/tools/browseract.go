package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/greenthread-ai/klaudia/internal/browser"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/schema"
)

// BrowserClick and BrowserType act on the shared browser's page: the half of
// browser use that BrowserNavigate, BrowserSnapshot and BrowserScreenshot
// cannot do. Without them a page behind a login was out of reach, and a model
// asked to review one wrote its own Playwright script through Bash. Elements
// are addressed by the refs a page view lists (see pageView), never by CSS
// selector: a selector is a guess about markup the model has not seen, a ref
// is a name for something it has.

// pageView is what every browser tool that leaves the model on a page returns:
// where it is, and what on it can be acted on.
type pageView struct {
	URL             string            `json:"url"`
	Title           string            `json:"title"`
	Elements        []browser.Element `json:"elements"`
	ElementsOmitted int               `json:"elements_omitted,omitempty"`
	Markdown        string            `json:"markdown,omitempty"`
	HTML            string            `json:"html,omitempty"`
	Note            string            `json:"note,omitempty"`
}

// currentPage snapshots the page and lists its elements, issuing fresh refs.
func currentPage(engine *browser.Engine, includeHTML, includeMarkdown bool) (string, error) {
	snap, err := engine.Snapshot(includeHTML, includeMarkdown)
	if err != nil {
		return "", err
	}
	view := pageView{URL: snap.URL, Title: snap.Title, HTML: snap.HTML, Markdown: snap.Markdown}
	els, omitted, err := engine.Elements()
	if err != nil {
		// The page is still worth reporting; say why it cannot be acted on.
		view.Note = fmt.Sprintf("could not list the page's elements: %v", err)
	}
	view.Elements, view.ElementsOmitted = els, omitted
	if view.Elements == nil {
		view.Elements = []browser.Element{}
	}
	if omitted > 0 {
		view.Note = fmt.Sprintf("%d more elements were left out past the first %d; BrowserScreenshot or include_markdown can show the rest of the page", omitted, browser.MaxElements)
	}
	out, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// browserActions are the tools latched open by a page being loaded.
var browserActions = []string{"BrowserClick", "BrowserType"}

// latchBrowserActions reveals BrowserClick and BrowserType once the browser is
// on a page (see DeferredBuiltins). Revealing a tool that is not deferred —
// in a frontend or sub-agent that loads everything — is a no-op.
func latchBrowserActions(tctx Context) {
	if tctx.Reveal != nil {
		tctx.Reveal(browserActions...)
	}
}

func pageResult(engine *browser.Engine, includeHTML, includeMarkdown bool) []Result {
	out, err := currentPage(engine, includeHTML, includeMarkdown)
	if err != nil {
		return []Result{{Content: fmt.Sprintf("Error: %v", err), IsError: true}}
	}
	return []Result{{Content: out}}
}

// --- BrowserClick --------------------------------------------------------

type BrowserClickInput struct {
	Ref     string `json:"ref" jsonschema:"description=The element's ref (e.g. e12) from the latest BrowserSnapshot / BrowserNavigate / BrowserClick / BrowserType result"`
	Element string `json:"element,omitempty" jsonschema:"description=What the element is, in a few words (e.g. Sign in button), shown to the user"`
}

type BrowserClick struct {
	schema *schema.Schema
	engine *browser.Engine
}

func NewBrowserClick(engine *browser.Engine) (*BrowserClick, error) {
	s, err := schema.For[BrowserClickInput]()
	if err != nil {
		return nil, fmt.Errorf("browserclick: build schema: %w", err)
	}
	return &BrowserClick{schema: s, engine: engine}, nil
}

func (b *BrowserClick) Name() string { return "BrowserClick" }

func (b *BrowserClick) Description(context.Context) (string, error) {
	return "Click an element on the shared browser's current page — a button, link, tab, checkbox or menu item — " +
		"by its ref from the latest page result (BrowserNavigate, BrowserSnapshot, BrowserClick or BrowserType each list the page's elements with refs). " +
		"Waits for the page to settle and returns the page after the click with fresh refs; refs from before are no longer valid. " +
		"Clicking acts on the real site: it can submit forms or change data.", nil
}

func (b *BrowserClick) InputSchema() json.RawMessage { return b.schema.Raw }

func (b *BrowserClick) ValidateInput(raw json.RawMessage) error {
	if err := b.schema.Validate(raw); err != nil {
		return err
	}
	var in BrowserClickInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Ref) == "" {
		return fmt.Errorf("ref is required")
	}
	return nil
}

func (b *BrowserClick) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}

func (b *BrowserClick) CheckPermissions(pctx permission.Context, _ permission.PermissionRequest) permission.Decision {
	return networkClassDecision(pctx)
}

func (b *BrowserClick) Execute(_ context.Context, _ Context, raw json.RawMessage) ([]Result, error) {
	var in BrowserClickInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if b.engine == nil {
		return []Result{{Content: "Error: browser engine is not configured", IsError: true}}, nil
	}
	if err := b.engine.Click(in.Ref); err != nil {
		return []Result{{Content: fmt.Sprintf("Error: %v", err), IsError: true}}, nil
	}
	return pageResult(b.engine, false, false), nil
}

// --- BrowserType ---------------------------------------------------------

type BrowserTypeInput struct {
	Ref     string `json:"ref" jsonschema:"description=The ref (e.g. e4) of a textbox, searchbox, combobox or select from the latest page result"`
	Text    string `json:"text" jsonschema:"description=The text to enter. For a select, the label or value of the option to choose"`
	Element string `json:"element,omitempty" jsonschema:"description=What the field is, in a few words (e.g. Email field), shown to the user"`
	Submit  bool   `json:"submit,omitempty" jsonschema:"description=Press Enter afterwards, e.g. to submit a login or search form"`
	Append  bool   `json:"append,omitempty" jsonschema:"description=Add to what the field already holds instead of replacing it"`
}

type BrowserType struct {
	schema *schema.Schema
	engine *browser.Engine
}

func NewBrowserType(engine *browser.Engine) (*BrowserType, error) {
	s, err := schema.For[BrowserTypeInput]()
	if err != nil {
		return nil, fmt.Errorf("browsertype: build schema: %w", err)
	}
	return &BrowserType{schema: s, engine: engine}, nil
}

func (b *BrowserType) Name() string { return "BrowserType" }

func (b *BrowserType) Description(context.Context) (string, error) {
	return "Fill in a field on the shared browser's current page — type into a textbox or choose an option in a select — " +
		"by its ref from the latest page result. Replaces what the field holds unless append=true; submit=true presses Enter " +
		"(e.g. to log in or search). Returns the page afterwards with fresh refs. Use it with BrowserClick to log in to a site, fill forms and work through a web app.", nil
}

func (b *BrowserType) InputSchema() json.RawMessage { return b.schema.Raw }

func (b *BrowserType) ValidateInput(raw json.RawMessage) error {
	if err := b.schema.Validate(raw); err != nil {
		return err
	}
	var in BrowserTypeInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Ref) == "" {
		return fmt.Errorf("ref is required")
	}
	return nil
}

func (b *BrowserType) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}

func (b *BrowserType) CheckPermissions(pctx permission.Context, _ permission.PermissionRequest) permission.Decision {
	return networkClassDecision(pctx)
}

func (b *BrowserType) Execute(_ context.Context, _ Context, raw json.RawMessage) ([]Result, error) {
	var in BrowserTypeInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if b.engine == nil {
		return []Result{{Content: "Error: browser engine is not configured", IsError: true}}, nil
	}
	if err := b.engine.Type(in.Ref, browser.TypeOptions{Text: in.Text, Append: in.Append, Submit: in.Submit}); err != nil {
		return []Result{{Content: fmt.Sprintf("Error: %v", err), IsError: true}}, nil
	}
	return pageResult(b.engine, false, false), nil
}
