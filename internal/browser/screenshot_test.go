package browser

import (
	"bytes"
	"context"
	"image/png"
	"testing"

	"github.com/chromedp/chromedp"
)

// A page taller than any viewport whose layout changes at 600px, so a capture
// can be checked for both the full height and the width it was laid out at:
// the marker is blue at desktop width and red below the breakpoint.
const tallResponsivePage = `<!doctype html><html><head><title>Tall</title>
<meta name="viewport" content="width=device-width">
<style>
  html, body { margin: 0; }
  #marker { height: 50px; background: rgb(0, 0, 255); }
  @media (max-width: 600px) { #marker { background: rgb(255, 0, 0); } }
  #filler { height: 3000px; }
</style></head>
<body><div id="marker"></div><div id="filler"></div></body></html>`

func TestLiveScreenshotFullPageAndWidth(t *testing.T) {
	e, url := chromeEngine(t, tallResponsivePage)
	if err := e.Navigate(url); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	view, err := e.Screenshot(ScreenshotOptions{})
	if err != nil {
		t.Fatalf("viewport screenshot: %v", err)
	}
	if view.Height >= 3050 {
		t.Errorf("viewport capture is %dpx tall; it should be the viewport, not the page", view.Height)
	}
	if view.PageHeight != view.Height {
		t.Errorf("viewport capture reports page height %d, want its own height %d", view.PageHeight, view.Height)
	}
	checkPNG(t, view)

	full, err := e.Screenshot(ScreenshotOptions{FullPage: true})
	if err != nil {
		t.Fatalf("full-page screenshot: %v", err)
	}
	if full.Height < 3050 {
		t.Errorf("full-page capture is %dpx tall, want the whole 3050px document", full.Height)
	}
	checkPNG(t, full)
	if got := markerRed(t, full.PNG); got {
		t.Errorf("desktop-width capture shows the narrow-layout marker")
	}

	narrow, err := e.Screenshot(ScreenshotOptions{FullPage: true, Width: 390})
	if err != nil {
		t.Fatalf("narrow screenshot: %v", err)
	}
	if narrow.Width != 390 {
		t.Errorf("narrow capture is %dpx wide, want 390", narrow.Width)
	}
	checkPNG(t, narrow)
	if got := markerRed(t, narrow.PNG); !got {
		t.Errorf("390px capture did not lay the page out below its 600px breakpoint")
	}

	// The override must not outlive the capture: the shared browser is the
	// one every later fetch and snapshot lays pages out in.
	var inner int
	if err := e.RunWithTimeout(defaultActionTimeout, func(ctx context.Context) error {
		var err error
		inner, err = chromedp.Run(ctx, chromedp.Evaluate[int](`window.innerWidth`))
		return err
	}); err != nil {
		t.Fatalf("read width: %v", err)
	}
	if inner == 390 {
		t.Errorf("window is still 390px wide after the capture; the width override was not cleared")
	}

	if _, err := e.Screenshot(ScreenshotOptions{Width: 10}); err == nil {
		t.Errorf("a 10px width was accepted")
	}
}

func checkPNG(t *testing.T, c *Capture) {
	t.Helper()
	cfg, err := png.DecodeConfig(bytes.NewReader(c.PNG))
	if err != nil {
		t.Fatalf("capture is not a PNG: %v", err)
	}
	if cfg.Width != c.Width || cfg.Height != c.Height {
		t.Errorf("image is %dx%d, capture says %dx%d", cfg.Width, cfg.Height, c.Width, c.Height)
	}
}

// markerRed reports whether the top band of the capture is the narrow layout's
// red rather than the desktop layout's blue.
func markerRed(t *testing.T, data []byte) bool {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	r, _, b, _ := img.At(10, 10).RGBA()
	return r > b
}
