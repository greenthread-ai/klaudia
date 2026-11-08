package browser

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// ScreenshotOptions is one capture of the page the shared browser is on.
type ScreenshotOptions struct {
	// FullPage captures the whole scrollable document in one image rather
	// than the visible viewport: the page's content size is measured and the
	// capture is clipped to it with captureBeyondViewport, which is what
	// DevTools' "Capture full size screenshot" does.
	FullPage bool
	// Width, if non-zero, lays the page out at this many CSS pixels wide for
	// the capture — the way to see a responsive layout at phone or tablet
	// width. The override is cleared afterwards, so the shared browser goes
	// back to the width every other tool expects.
	Width int
}

// Capture is a screenshot plus what it is of.
type Capture struct {
	URL   string
	Title string
	PNG   []byte
	// Width and Height are the captured area in CSS pixels (the device scale
	// factor is 1, so also the image's pixels).
	Width, Height int
	// PageHeight is the document's full height; it exceeds Height when a
	// full-page capture was cut at maxCaptureHeight.
	PageHeight int
}

const (
	// maxCaptureHeight is where a full-page capture is cut. Chrome composites
	// the capture as one surface, and past 16384 px it comes back blank or
	// truncated rather than failing, so a longer page is cut here and said to
	// be.
	maxCaptureHeight = 16384
	// MaxScreenshotWidth bounds the width override: wider than any desktop
	// layout breakpoint, and narrow enough that a full-page capture is not a
	// huge surface for no benefit.
	MaxScreenshotWidth = 3840
	// MinScreenshotWidth is narrower than any phone a layout targets.
	MinScreenshotWidth = 240
	// defaultViewportHeight stands in when the browser reports no viewport
	// height to keep while the width is overridden.
	defaultViewportHeight = 900
	// reflowSettle is how long a width change is given to lay out before the
	// capture. Changing the viewport fires resize and media-query listeners
	// whose re-render has no completion signal; this is a guess at "long
	// enough", not a measurement.
	reflowSettle = 300 * time.Millisecond
)

// Screenshot captures the current page as a PNG.
func (e *Engine) Screenshot(opts ScreenshotOptions) (*Capture, error) {
	if opts.Width != 0 && (opts.Width < MinScreenshotWidth || opts.Width > MaxScreenshotWidth) {
		return nil, fmt.Errorf("width must be between %d and %d", MinScreenshotWidth, MaxScreenshotWidth)
	}
	var out Capture
	err := e.RunWithTimeout(defaultNavigateTimeout, func(ctx context.Context) error {
		var err error
		if out.URL, err = chromedp.Run(ctx, chromedp.Location()); err != nil {
			return err
		}
		if out.Title, err = chromedp.Run(ctx, chromedp.Title()); err != nil {
			return err
		}
		return chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			return capture(ctx, t, opts, &out)
		}))
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func capture(ctx context.Context, t *chromedp.Target, opts ScreenshotOptions, out *Capture) error {
	metrics, err := cdp.Call(ctx, t, page.GetLayoutMetrics, cdp.Empty{})
	if err != nil {
		return err
	}
	if opts.Width != 0 {
		height := int64(defaultViewportHeight)
		if v := metrics.CSSLayoutViewport; v != nil && v.ClientHeight > 0 {
			height = v.ClientHeight
		}
		if _, err := cdp.Call(ctx, t, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width: int64(opts.Width), Height: height, DeviceScaleFactor: 1,
		}); err != nil {
			return fmt.Errorf("set width: %w", err)
		}
		// Cleared on a context of its own: the capture's may be the thing that
		// ran out, and a browser left at phone width would lay out every later
		// fetch and snapshot that way.
		defer func() {
			clearCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = cdp.Call(clearCtx, t, emulation.ClearDeviceMetricsOverride, cdp.Empty{})
		}()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(reflowSettle):
		}
		if metrics, err = cdp.Call(ctx, t, page.GetLayoutMetrics, cdp.Empty{}); err != nil {
			return err
		}
	}

	view := metrics.CSSLayoutViewport
	if view == nil {
		return fmt.Errorf("browser reported no viewport")
	}
	w, h := float64(view.ClientWidth), float64(view.ClientHeight)
	clip := page.Viewport{X: float64(view.PageX), Y: float64(view.PageY), Scale: 1}
	out.PageHeight = int(h)
	if opts.FullPage {
		clip.X, clip.Y = 0, 0
		if c := metrics.CSSContentSize; c != nil {
			w, h = math.Max(w, c.Width), math.Max(h, c.Height)
		}
		out.PageHeight = int(math.Ceil(h))
		h = math.Min(h, maxCaptureHeight)
	}
	clip.Width, clip.Height = math.Ceil(w), math.Ceil(h)

	res, err := cdp.Call(ctx, t, page.CaptureScreenshot, page.CaptureScreenshotParams{
		Format:                page.CaptureScreenshotFormatPng,
		CaptureBeyondViewport: ptr(opts.FullPage),
		FromSurface:           ptr(true),
		Clip:                  &clip,
	})
	if err != nil {
		return fmt.Errorf("capture: %w", err)
	}
	out.PNG = res.Data
	out.Width, out.Height = int(clip.Width), int(clip.Height)
	return nil
}

func ptr[T any](v T) *T { return &v }
