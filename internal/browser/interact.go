package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	cdpdom "github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// Interaction: the page's actionable elements, each under a ref the model can
// click or type into.
//
// This is the part of a browser an agent needs to get past a login form, and
// for a long time Klaudia did not have it. Navigate, snapshot and screenshot
// could look at a page but not act on it, so a session asked to review a web
// app behind a sign-in searched ToolSearch for "browser click type fill form",
// found nothing, and went to write a Playwright script through Bash. The
// design is llmlens's (a separate CDP harness built for exactly this): the
// accessibility tree, not the DOM, says what is on the page, because it already
// knows which nodes are controls and what a person would call them, and a
// click is a real mouse event at the element's centre rather than a scripted
// el.click(), so the page's own handlers see what a user's click would produce.

// Element is one actionable thing on the page.
type Element struct {
	Ref      string `json:"ref"`
	Role     string `json:"role"`
	Name     string `json:"name,omitempty"`
	Value    string `json:"value,omitempty"`
	Href     string `json:"href,omitempty"`
	Password bool   `json:"password,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	Checked  string `json:"checked,omitempty"`
	// Frame is set for an element inside a same-origin iframe.
	Frame string `json:"frame,omitempty"`

	backend cdp.BackendNodeID
}

// interactiveRoles are the accessibility roles surfaced as elements. Headings,
// images and text are not: they are for reading, which the markdown does
// better, and every one listed costs tokens in each snapshot.
var interactiveRoles = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true,
	"combobox": true, "listbox": true, "checkbox": true, "radio": true,
	"menuitem": true, "menuitemcheckbox": true, "menuitemradio": true,
	"tab": true, "switch": true, "slider": true, "spinbutton": true,
	"option": true, "treeitem": true,
}

const (
	// MaxElements caps one snapshot's element list. A news front page has
	// several hundred links, and the list is in every navigate and click result;
	// past this the result says how many were left out.
	MaxElements = 250
	// maxElementName trims an element's accessible name. A link wrapping a
	// whole card has the card's text as its name.
	maxElementName = 100
	// settleAfterAction bounds the wait for the page to react to a click or a
	// submit: long enough for a form post and the page it leads to, and a
	// click that changes nothing returns as soon as two polls agree.
	settleAfterAction = 10 * time.Second
)

// ErrStaleRef is returned for a ref that no longer names an element on the
// page: the page navigated or re-rendered since the snapshot that issued it.
var ErrStaleRef = errors.New("element ref is stale: the page changed since it was listed; take a new BrowserSnapshot and use the refs it returns")

// refTable is the ref → node map from the last element listing, and the
// browser it came from. Backend node ids mean nothing in another browser, and
// the engine replaces its browser on a headed escalation or after Chrome dies.
type refTable struct {
	browser *Browser
	nodes   map[string]Element
}

// Elements lists the page's actionable elements and makes their refs current,
// replacing the refs any earlier listing issued. It returns the elements kept
// and how many were left out past MaxElements.
func (e *Engine) Elements() ([]Element, int, error) {
	var (
		els     []Element
		omitted int
	)
	b, err := e.EnsureBrowser()
	if err != nil {
		return nil, 0, err
	}
	err = e.RunWithTimeout(defaultActionTimeout, func(ctx context.Context) error {
		return chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			var err error
			els, omitted, err = listElements(ctx, t)
			return err
		}))
	})
	if err != nil {
		return nil, 0, err
	}
	table := refTable{browser: b, nodes: make(map[string]Element, len(els))}
	for _, el := range els {
		table.nodes[el.Ref] = el
	}
	e.refMu.Lock()
	e.refs = table
	e.refMu.Unlock()
	return els, omitted, nil
}

// forgetRefs drops the current refs. Navigate calls it: a ref from the page
// being left must not resolve against the next one.
func (e *Engine) forgetRefs() {
	e.refMu.Lock()
	e.refs = refTable{}
	e.refMu.Unlock()
}

// lookupRef resolves a ref issued by the last listing against browser b.
func (e *Engine) lookupRef(b *Browser, ref string) (Element, error) {
	e.refMu.Lock()
	defer e.refMu.Unlock()
	if e.refs.nodes == nil {
		return Element{}, fmt.Errorf("no element refs are current; take a BrowserSnapshot first and use the refs it returns")
	}
	el, ok := e.refs.nodes[strings.TrimSpace(ref)]
	if !ok {
		return Element{}, fmt.Errorf("unknown ref %q; refs come from the latest BrowserSnapshot, BrowserNavigate, BrowserClick or BrowserType result", ref)
	}
	if e.refs.browser != b {
		return Element{}, ErrStaleRef
	}
	return el, nil
}

func listElements(ctx context.Context, t *chromedp.Target) ([]Element, int, error) {
	tree, err := cdp.Call(ctx, t, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return nil, 0, fmt.Errorf("frame tree: %w", err)
	}
	var frames []cdp.FrameID
	var walk func(*page.FrameTree)
	walk = func(ft *page.FrameTree) {
		if ft == nil || ft.Frame == nil {
			return
		}
		frames = append(frames, ft.Frame.ID)
		for _, c := range ft.ChildFrames {
			walk(c)
		}
	}
	walk(tree.FrameTree)

	var (
		els     []Element
		omitted int
	)
	for i, fid := range frames {
		params := accessibility.GetFullAXTreeParams{}
		frame := ""
		if i > 0 {
			params.FrameID, frame = fid, string(fid)
		}
		res, err := cdp.Call(ctx, t, accessibility.GetFullAXTree, params)
		if err != nil {
			if i == 0 {
				return nil, 0, fmt.Errorf("accessibility tree: %w", err)
			}
			continue // a cross-origin frame refuses; the rest are still worth listing
		}
		for _, n := range res.Nodes {
			if n.Ignored || n.BackendDOMNodeID == 0 {
				continue
			}
			role := axString(n.Role)
			if !interactiveRoles[role] {
				continue
			}
			if len(els) >= MaxElements {
				omitted++
				continue
			}
			el := Element{
				Ref:      fmt.Sprintf("e%d", len(els)+1),
				Role:     role,
				Name:     clip(strings.Join(strings.Fields(axString(n.Name)), " "), maxElementName),
				Value:    clip(axString(n.Value), maxElementName),
				Disabled: axString(axProperty(n, "disabled")) == "true",
				Checked:  axString(axProperty(n, "checked")),
				Frame:    frame,
				backend:  n.BackendDOMNodeID,
			}
			if el.Checked == "false" {
				el.Checked = ""
			}
			els = append(els, el)
		}
	}
	hydrate(ctx, t, els)
	return els, omitted, nil
}

// hydrate adds what the accessibility tree leaves out: a link's href, so
// following one needs no click, and whether a textbox is a password field,
// whose value is then never reported. Best-effort per element.
func hydrate(ctx context.Context, t *chromedp.Target, els []Element) {
	for i := range els {
		el := &els[i]
		if el.Role != "link" && el.Role != "textbox" {
			continue
		}
		res, err := cdp.Call(ctx, t, cdpdom.DescribeNode, cdpdom.DescribeNodeParams{BackendNodeID: el.backend})
		if err != nil || res.Node == nil {
			continue
		}
		attrs := res.Node.Attributes
		for j := 0; j+1 < len(attrs); j += 2 {
			switch {
			case el.Role == "link" && attrs[j] == "href":
				el.Href = attrs[j+1]
			case el.Role == "textbox" && attrs[j] == "type" && strings.EqualFold(attrs[j+1], "password"):
				el.Password = true
			}
		}
		if el.Password {
			el.Value = ""
		}
	}
}

// Click clicks the element ref names with a real mouse event at its centre,
// then waits for the page to settle, in case the click navigated or submitted.
func (e *Engine) Click(ref string) error {
	b, err := e.EnsureBrowser()
	if err != nil {
		return err
	}
	el, err := e.lookupRef(b, ref)
	if err != nil {
		return err
	}
	err = e.RunWithTimeout(defaultActionTimeout, func(ctx context.Context) error {
		return chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			return staleIfGone(clickNode(ctx, t, el.backend))
		}))
	})
	if err != nil {
		return err
	}
	return e.settle()
}

// ensureConnected fails with ErrStaleRef unless the node is still in the
// document. Without it a ref from a page the browser has since left resolved
// against the old, detached node and "clicked" it: no error, and nothing
// happened, which on a real site reads as the click having worked.
func ensureConnected(ctx context.Context, t *chromedp.Target, id cdp.BackendNodeID) error {
	state, err := callOn(ctx, t, id, `function() { return this.isConnected ? 'ok' : 'detached'; }`)
	if err != nil {
		return staleIfGone(err)
	}
	if state != "ok" {
		return ErrStaleRef
	}
	return nil
}

func clickNode(ctx context.Context, t *chromedp.Target, id cdp.BackendNodeID) error {
	if err := ensureConnected(ctx, t, id); err != nil {
		return err
	}
	_, _ = cdp.Call(ctx, t, cdpdom.ScrollIntoViewIfNeeded, cdpdom.ScrollIntoViewIfNeededParams{BackendNodeID: id})
	box, err := cdp.Call(ctx, t, cdpdom.GetBoxModel, cdpdom.GetBoxModelParams{BackendNodeID: id})
	if err != nil || box.Model == nil || len(box.Model.Content) < 8 {
		// No box: display:contents, or an element laid out to zero size that
		// the page still treats as a control. A scripted click is better than
		// none, and a node that is truly gone fails here with the real error.
		if _, jerr := callOn(ctx, t, id, `function() { this.click(); }`); jerr != nil {
			if err != nil {
				return err
			}
			return jerr
		}
		return nil
	}
	x, y := quadCenter(box.Model.Content)
	for _, ev := range []input.DispatchMouseEventParams{
		{Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y},
		{Type: input.DispatchMouseEventTypeMousePressed, X: x, Y: y, Button: input.MouseButtonLeft, Buttons: 1, ClickCount: 1},
		{Type: input.DispatchMouseEventTypeMouseReleased, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1},
	} {
		if _, err := cdp.Call(ctx, t, input.DispatchMouseEvent, ev); err != nil {
			return err
		}
	}
	return nil
}

// TypeOptions is one BrowserType call.
type TypeOptions struct {
	Text string
	// Append keeps what the field already holds; by default it is replaced,
	// which is what filling a form wants and what a prefilled field needs.
	Append bool
	// Submit presses Enter afterwards.
	Submit bool
}

// Type enters text into the element ref names. A <select> is set to the option
// whose label or value is the text, since a native dropdown cannot be typed
// into or clicked open in a headless browser.
func (e *Engine) Type(ref string, opts TypeOptions) error {
	b, err := e.EnsureBrowser()
	if err != nil {
		return err
	}
	el, err := e.lookupRef(b, ref)
	if err != nil {
		return err
	}
	err = e.RunWithTimeout(defaultActionTimeout, func(ctx context.Context) error {
		return chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			return staleIfGone(typeNode(ctx, t, el.backend, opts))
		}))
	})
	if err != nil {
		return err
	}
	if opts.Submit {
		return e.settle()
	}
	return nil
}

func typeNode(ctx context.Context, t *chromedp.Target, id cdp.BackendNodeID, opts TypeOptions) error {
	if err := ensureConnected(ctx, t, id); err != nil {
		return err
	}
	desc, err := cdp.Call(ctx, t, cdpdom.DescribeNode, cdpdom.DescribeNodeParams{BackendNodeID: id})
	if err != nil {
		return err
	}
	if desc.Node != nil && strings.EqualFold(desc.Node.NodeName, "select") {
		msg, err := callOn(ctx, t, id, selectOptionJS, opts.Text)
		if err != nil {
			return err
		}
		if msg != "" {
			return errors.New(msg)
		}
		if opts.Submit {
			return pressEnter(ctx, t)
		}
		return nil
	}

	_, _ = cdp.Call(ctx, t, cdpdom.ScrollIntoViewIfNeeded, cdpdom.ScrollIntoViewIfNeededParams{BackendNodeID: id})
	if _, err := cdp.Call(ctx, t, cdpdom.Focus, cdpdom.FocusParams{BackendNodeID: id}); err != nil {
		return fmt.Errorf("focus: %w", err)
	}
	if !opts.Append {
		// Select what is there so the insert replaces it. Selecting rather than
		// assigning .value matters on React and similar pages: they track the
		// value themselves and ignore an assignment, but see the input event
		// the insert fires.
		if _, err := callOn(ctx, t, id, selectContentsJS); err != nil {
			return err
		}
		if opts.Text == "" {
			if err := pressKey(ctx, t, "Backspace", "Backspace", 8, ""); err != nil {
				return err
			}
		}
	}
	if opts.Text != "" {
		if _, err := cdp.Call(ctx, t, input.InsertText, input.InsertTextParams{Text: opts.Text}); err != nil {
			return err
		}
	}
	if opts.Submit {
		return pressEnter(ctx, t)
	}
	return nil
}

const selectContentsJS = `function() {
  if (typeof this.select === 'function') { this.select(); return ''; }
  if (this.isContentEditable) {
    const r = document.createRange(); r.selectNodeContents(this);
    const s = window.getSelection(); s.removeAllRanges(); s.addRange(r);
  }
  return '';
}`

const selectOptionJS = `function(text) {
  const want = String(text).trim();
  const opts = Array.from(this.options);
  const o = opts.find(o => o.label.trim() === want || o.value === want) ||
            opts.find(o => o.label.trim().toLowerCase() === want.toLowerCase());
  if (!o) return 'no option ' + JSON.stringify(want) + '; the options are: ' + opts.map(o => JSON.stringify(o.label.trim())).join(', ');
  this.value = o.value;
  this.dispatchEvent(new Event('input', {bubbles: true}));
  this.dispatchEvent(new Event('change', {bubbles: true}));
  return '';
}`

func pressEnter(ctx context.Context, t *chromedp.Target) error {
	return pressKey(ctx, t, "Enter", "Enter", 13, "\r")
}

func pressKey(ctx context.Context, t *chromedp.Target, key, code string, vk int64, text string) error {
	down := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyDown, Key: key, Code: code, WindowsVirtualKeyCode: vk, NativeVirtualKeyCode: vk, Text: text}
	if text == "" {
		down.Type = input.DispatchKeyEventTypeRawKeyDown
	}
	if _, err := cdp.Call(ctx, t, input.DispatchKeyEvent, down); err != nil {
		return err
	}
	_, err := cdp.Call(ctx, t, input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Key: key, Code: code, WindowsVirtualKeyCode: vk, NativeVirtualKeyCode: vk})
	return err
}

// callOn runs fn with the node as this and returns its string result.
func callOn(ctx context.Context, t *chromedp.Target, id cdp.BackendNodeID, fn string, args ...string) (string, error) {
	obj, err := cdp.Call(ctx, t, cdpdom.ResolveNode, cdpdom.ResolveNodeParams{BackendNodeID: id})
	if err != nil {
		return "", err
	}
	if obj.Object == nil {
		return "", fmt.Errorf("node has no script object")
	}
	defer func() {
		_, _ = cdp.Call(context.WithoutCancel(ctx), t, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: obj.Object.ObjectID})
	}()
	var callArgs []*runtime.CallArgument
	for _, a := range args {
		v, _ := json.Marshal(a)
		callArgs = append(callArgs, &runtime.CallArgument{Value: v})
	}
	res, err := cdp.Call(ctx, t, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: fn,
		ObjectID:            obj.Object.ObjectID,
		Arguments:           callArgs,
		ReturnByValue:       ptr(true),
		UserGesture:         ptr(true),
	})
	if err != nil {
		return "", err
	}
	if res.ExceptionDetails != nil {
		d := res.ExceptionDetails
		if d.Exception != nil && d.Exception.Description != "" {
			return "", fmt.Errorf("script error: %s", d.Exception.Description)
		}
		return "", fmt.Errorf("script error: %s", d.Text)
	}
	var s string
	if res.Result != nil && len(res.Result.Value) > 0 {
		_ = json.Unmarshal(res.Result.Value, &s)
	}
	return s, nil
}

// settle waits, bounded, for the page to finish reacting to an action.
func (e *Engine) settle() error {
	return e.RunWithTimeout(settleAfterAction+2*time.Second, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, settleAfterAction)
		defer cancel()
		if err := waitStable(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return nil
	})
}

// staleIfGone turns CDP's "the node is gone" errors into ErrStaleRef, which
// tells the model what to do about it.
func staleIfGone(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, s := range []string{"No node with given id", "Could not find node", "Node is detached", "Node was not found", "Cannot find context with specified id"} {
		if strings.Contains(msg, s) {
			return ErrStaleRef
		}
	}
	return err
}

func quadCenter(q cdpdom.Quad) (float64, float64) {
	var x, y float64
	for i := 0; i < 8; i += 2 {
		x += q[i]
		y += q[i+1]
	}
	return x / 4, y / 4
}

func axString(v *accessibility.Value) string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(v.Value, &s); err == nil {
		return s
	}
	return string(v.Value)
}

func axProperty(n *accessibility.Node, name string) *accessibility.Value {
	for _, p := range n.Properties {
		if string(p.Name) == name {
			return p.Value
		}
	}
	return nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
