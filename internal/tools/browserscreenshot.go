package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/greenthread-ai/klaudia/internal/browser"
	"github.com/greenthread-ai/klaudia/pkg/imagefit"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/schema"
)

type BrowserScreenshotInput struct {
	URL      string `json:"url,omitempty" jsonschema:"description=Optional HTTP or HTTPS URL to navigate to first; omit to capture the page the browser is already on"`
	FullPage bool   `json:"full_page,omitempty" jsonschema:"description=Capture the whole scrollable page as one image instead of just the visible viewport"`
	Width    int    `json:"width,omitempty" jsonschema:"description=Lay the page out at this width in CSS pixels for the capture (e.g. 390 for a phone or 768 for a tablet); defaults to 1280, a desktop layout"`
}

// BrowserScreenshot shows the model what a page looks like, which neither
// BrowserSnapshot's markdown nor its HTML can: layout, spacing, colour, and
// what a responsive design does at a given width. It was written after a
// session hand-rolled a Playwright script through Bash to get the same thing.
//
// A full-page capture is one image, as the user asked for, so a long page is
// scaled with everything else to imagefit.MaxSide on its longest side: a
// 1280x6000 page arrives as roughly 430x2000, which shows the layout but not
// small text. The result says when that happened, so the model can capture the
// viewport instead when it needs to read something.
//
// The width defaults to defaultScreenshotWidth rather than the browser's own,
// because headless Chrome's window is about 756 px wide: airwallex.com's
// login page, captured at that width, had already collapsed its two-column
// layout to one column, which was the very layout the capture was taken to show.
type BrowserScreenshot struct {
	schema *schema.Schema
	engine *browser.Engine
}

// defaultScreenshotWidth is a common desktop width, above the usual 1024 and
// 1200 px breakpoints where split and multi-column layouts appear.
const defaultScreenshotWidth = 1280

func NewBrowserScreenshot(engine *browser.Engine) (*BrowserScreenshot, error) {
	s, err := schema.For[BrowserScreenshotInput]()
	if err != nil {
		return nil, fmt.Errorf("browserscreenshot: build schema: %w", err)
	}
	return &BrowserScreenshot{schema: s, engine: engine}, nil
}

func (b *BrowserScreenshot) Name() string { return "BrowserScreenshot" }

func (b *BrowserScreenshot) Description(context.Context) (string, error) {
	return "Take a PNG screenshot of a page in the shared headless Chrome browser and see it. " +
		"Pass url to navigate first, or omit it to capture the current page (after BrowserNavigate). " +
		"full_page=true captures the whole scrollable page as one image; a long page is scaled down to fit, so small text may not be legible — capture the viewport to read it. " +
		"width lays the page out at that many CSS pixels (default 1280; e.g. 390 phone, 768 tablet) to check a responsive design.", nil
}

func (b *BrowserScreenshot) InputSchema() json.RawMessage { return b.schema.Raw }

func (b *BrowserScreenshot) ValidateInput(raw json.RawMessage) error {
	if err := b.schema.Validate(raw); err != nil {
		return err
	}
	var in BrowserScreenshotInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	if in.Width != 0 && (in.Width < browser.MinScreenshotWidth || in.Width > browser.MaxScreenshotWidth) {
		return fmt.Errorf("width must be between %d and %d CSS pixels", browser.MinScreenshotWidth, browser.MaxScreenshotWidth)
	}
	if strings.TrimSpace(in.URL) != "" {
		return validateHTTPURL(in.URL)
	}
	return nil
}

func (b *BrowserScreenshot) PermissionRequest(raw json.RawMessage) permission.PermissionRequest {
	var in BrowserScreenshotInput
	_ = json.Unmarshal(raw, &in)
	return permission.PermissionRequest{Specifier: in.URL}
}

func (b *BrowserScreenshot) CheckPermissions(pctx permission.Context, _ permission.PermissionRequest) permission.Decision {
	return networkClassDecision(pctx)
}

func (b *BrowserScreenshot) Execute(_ context.Context, tctx Context, raw json.RawMessage) ([]Result, error) {
	var in BrowserScreenshotInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if b.engine == nil {
		return []Result{{Content: "Error: browser engine is not configured", IsError: true}}, nil
	}
	if u := strings.TrimSpace(in.URL); u != "" {
		if err := b.engine.Navigate(u); err != nil {
			return []Result{{Content: fmt.Sprintf("Error: %v", err), IsError: true}}, nil
		}
	}
	width := in.Width
	if width == 0 {
		width = defaultScreenshotWidth
	}
	shot, err := b.engine.Screenshot(browser.ScreenshotOptions{FullPage: in.FullPage, Width: width})
	if err != nil {
		return []Result{{Content: fmt.Sprintf("Error: %v", err), IsError: true}}, nil
	}

	data, mediaType := shot.PNG, "image/png"
	var notes []string
	if shot.PageHeight > shot.Height {
		notes = append(notes, fmt.Sprintf("the page is %dpx tall; the capture stops at %dpx", shot.PageHeight, shot.Height))
	}
	// The same fit Read applies, for the same reason: an image kept at full
	// size makes every request 400 once the conversation holds more than 20
	// (see package imagefit).
	if f, err := imagefit.Fit(data, mediaType, imagefit.MaxSide); err == nil && f.Changed {
		data, mediaType = f.Data, f.MediaType
		notes = append(notes, fmt.Sprintf("scaled from %dx%d to %dx%d, so small text may not be legible", f.From.X, f.From.Y, f.To.X, f.To.Y))
	}
	if len(data) > maxImageBytes {
		return []Result{{Content: fmt.Sprintf("Error: the screenshot is %d bytes, over the %d-byte limit for an image; capture the viewport instead of the full page", len(data), maxImageBytes), IsError: true}}, nil
	}

	// A screenshot shows a page but issues no refs; the latch opens anyway so
	// the next step can take a BrowserSnapshot and act on what it saw.
	latchBrowserActions(tctx)

	kind := "viewport"
	if in.FullPage {
		kind = "full page"
	}
	desc := fmt.Sprintf("[screenshot: %s — %q, %s, %dx%d CSS px", shot.URL, shot.Title, kind, shot.Width, shot.Height)
	if len(notes) > 0 {
		desc += "; " + strings.Join(notes, "; ")
	}
	desc += "]"
	return []Result{{
		Content: desc,
		Images:  []ResultImage{{MediaType: mediaType, Base64: base64.StdEncoding.EncodeToString(data)}},
	}}, nil
}
