//go:build integration

package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	webview "github.com/internetisalie/gowaku-webview"
	"github.com/internetisalie/gowaku-webview/internal/proto"
)

func waitContentMetrics(t *testing.T, ch <-chan webview.ContentMetrics, desc string, pred func(webview.ContentMetrics) bool) webview.ContentMetrics {
	t.Helper()
	deadline := time.After(10 * time.Second)
	var last webview.ContentMetrics
	for {
		select {
		case m := <-ch:
			last = m
			if pred(m) {
				return m
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s (last=%+v)", desc, last)
		}
	}
}

// TestPhase6ContentSizingRemeasureAndLoopGuard verifies:
//   - Intrinsic height reported over dedicated internal channel (not document.title).
//   - Remeasurement after width changes, script DOM expansion, and delayed image loads.
//   - Resize feedback loop prevention on viewport-relative CSS (min-height: calc(100vh + 40px)).
func TestPhase6ContentSizingRemeasureAndLoopGuard(t *testing.T) {
	helperPath := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helperPath == "" {
		t.Skip("GOWAKU_WEBVIEW_HELPER not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	ctrl := webview.NewController(
		webview.WithHelperPath(helperPath),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
		webview.WithContentSizing(0), // uncapped
	)
	defer ctrl.Close()

	metricsCh := make(chan webview.ContentMetrics, 64)
	ctrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventContentSize {
			select {
			case metricsCh <- ev.ContentSize:
			default:
			}
		}
	})

	if err := ctrl.Start(ctx, 480, 100, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// 1x1 PNG scaled via CSS width/height to 100x160 when loaded asynchronously.
	const tinyPNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	html := fmt.Sprintf(`<!doctype html><html><head><title>InlineWidget</title><style>
body { margin: 8px; font: 16px/24px sans-serif; }
#extra { display: none; height: 220px; background: #264653; }
</style></head><body>
<button id="btn" style="display:block;width:160px;height:36px;" onclick="document.getElementById('extra').style.display='block'; setTimeout(window.addDelayedImg, 80);">Expand</button>
<p id="text">Lorem ipsum dolor sit amet, consectetur adipiscing elit. Sed do eiusmod tempor incididunt ut labore et dolore magna aliqua. Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat.</p>
<div id="extra">Expanded block</div>
<div id="imgslot"></div>
<script>
window.addDelayedImg = function() {
  var img = document.createElement('img');
  img.style.display = 'block';
  img.style.width = '100px';
  img.style.height = '160px';
  img.src = %q;
  document.getElementById('imgslot').appendChild(img);
};
</script>
</body></html>`, tinyPNG)

	if err := ctrl.LoadHTML(html, ""); err != nil {
		t.Fatalf("LoadHTML: %v", err)
	}

	// 1. Initial intrinsic height at width=480.
	m1 := waitContentMetrics(t, metricsCh, "initial content height", func(m webview.ContentMetrics) bool {
		return m.ContentHeight >= 80 && m.Width == 480
	})
	t.Logf("initial at width=480: %+v", m1)

	// 2. Narrow width to 200 -> wrapped text increases intrinsic height.
	if err := ctrl.Resize(200, ctrl.EffectiveHeight(), 1.0); err != nil {
		t.Fatalf("Resize narrow: %v", err)
	}
	m2 := waitContentMetrics(t, metricsCh, "reflowed height at width=200", func(m webview.ContentMetrics) bool {
		return m.Width == 200 && m.ContentHeight > m1.ContentHeight+40
	})
	t.Logf("narrowed to width=200: %+v", m2)

	// 3. Widen back to 480 -> intrinsic height shrinks back near m1.
	if err := ctrl.Resize(480, ctrl.EffectiveHeight(), 1.0); err != nil {
		t.Fatalf("Resize wide: %v", err)
	}
	m3 := waitContentMetrics(t, metricsCh, "reflowed back at width=480", func(m webview.ContentMetrics) bool {
		return m.Width == 480 && m.ContentHeight < m2.ContentHeight-30
	})
	t.Logf("widened back to width=480: %+v", m3)

	// 4. Trigger DOM mutation + delayed image load by clicking #btn at (40, 24).
	_ = ctrl.SendMouse(proto.MouseDown, proto.MouseButtonLeft, 40, 24, 0, 1)
	_ = ctrl.SendMouse(proto.MouseUp, proto.MouseButtonLeft, 40, 24, 0, 1)

	m4 := waitContentMetrics(t, metricsCh, "expanded height after script mutation + delayed image", func(m webview.ContentMetrics) bool {
		return m.ContentHeight >= m3.ContentHeight+340
	})
	t.Logf("expanded via DOM mutation + delayed image: %+v", m4)

	// 5. Verify hostile viewport-relative CSS (min-height: calc(100vh + 40px)) does NOT loop infinitely.
	loopHTML := `<!doctype html><html><head><title>LoopTest</title><style>
body { margin: 0; min-height: calc(100vh + 40px); }
</style></head><body><p>Viewport-relative loop trap</p></body></html>`
	if err := ctrl.LoadHTML(loopHTML, ""); err != nil {
		t.Fatalf("LoadHTML loopHTML: %v", err)
	}
	// Let it settle for 800ms and verify height stops growing.
	time.Sleep(800 * time.Millisecond)
	hAfterSettle := ctrl.EffectiveHeight()
	time.Sleep(400 * time.Millisecond)
	hLater := ctrl.EffectiveHeight()
	if hLater != hAfterSettle {
		t.Fatalf("resize loop did not stabilize: %d -> %d", hAfterSettle, hLater)
	}
	t.Logf("resize loop guard stabilized viewport-relative CSS at height=%d", hLater)
}

// TestPhase6CollapsedMarginsFitTheView sizes a page whose first and last children's margins are wider
// than the body's and collapse through it: the uncapped view is the page's whole height, and the
// page cannot scroll inside it.
func TestPhase6CollapsedMarginsFitTheView(t *testing.T) {
	helperPath := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helperPath == "" {
		t.Skip("GOWAKU_WEBVIEW_HELPER not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ctrl := webview.NewController(webview.WithHelperPath(helperPath), webview.WithContentSizing(0))
	defer ctrl.Close()
	ch := make(chan webview.ContentMetrics, 64)
	ctrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventContentSize {
			select {
			case ch <- ev.ContentSize:
			default:
			}
		}
	})
	if err := ctrl.Start(ctx, 400, 100, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}
	page := `<!doctype html><html><body style="margin:8px"><p style="margin:40px 0">First</p>` +
		`<div style="height:300px;background:#2a9d8f"></div><p style="margin:40px 0">Last</p></body></html>`
	if err := ctrl.LoadHTML(page, ""); err != nil {
		t.Fatalf("LoadHTML: %v", err)
	}
	m := waitContentMetrics(t, ch, "the page at its whole height", func(m webview.ContentMetrics) bool {
		return m.ContentHeight > 300 && m.ClientHeight == m.ContentHeight
	})
	if m.ScrollHeight > m.ClientHeight || ctrl.CanConsumeScroll(-1) || ctrl.CanConsumeScroll(1) {
		t.Fatalf("the page scrolls inside its view: %+v", m)
	}
	t.Logf("collapsed margins: %+v", m)
}

// TestPhase6CappedScrollCoordinationAndOffscreen verifies:
//   - Uncapped widget never traps outer scrolling.
//   - Capped widget scrolls internally and hands off to outer scrolling at top & bottom boundaries.
//   - Offscreen suspension pauses frame production cleanly.
//   - Reading-position adjustment preserves surrounding content position when an inline widget expands.
func TestPhase6CappedScrollCoordinationAndOffscreen(t *testing.T) {
	helperPath := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helperPath == "" {
		t.Skip("GOWAKU_WEBVIEW_HELPER not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Widget 1: short uncapped widget (120px tall, cap 300px).
	shortCtrl := webview.NewController(
		webview.WithHelperPath(helperPath),
		webview.WithContentSizing(300),
	)
	defer shortCtrl.Close()
	shortCh := make(chan webview.ContentMetrics, 32)
	shortCtrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventContentSize {
			select {
			case shortCh <- ev.ContentSize:
			default:
			}
		}
	})
	if err := shortCtrl.Start(ctx, 400, 100, 1.0); err != nil {
		t.Fatalf("short Start: %v", err)
	}
	if err := shortCtrl.LoadHTML(`<!doctype html><html><body style="margin:0"><div style="height:120px;background:#2a9d8f">Short</div></body></html>`, ""); err != nil {
		t.Fatalf("short LoadHTML: %v", err)
	}
	sm := waitContentMetrics(t, shortCh, "short widget metrics", func(m webview.ContentMetrics) bool {
		return m.ContentHeight >= 115 && m.ContentHeight <= 130 && m.ClientHeight >= 115
	})
	if shortCtrl.CanConsumeScroll(-1) || shortCtrl.CanConsumeScroll(1) {
		t.Fatalf("uncapped short widget must not trap vertical scroll: %+v", sm)
	}

	// Widget 2: tall capped widget (1000px content, capped at 250px).
	tallCtrl := webview.NewController(
		webview.WithHelperPath(helperPath),
		webview.WithContentSizing(250),
	)
	defer tallCtrl.Close()
	tallCh := make(chan webview.ContentMetrics, 64)
	tallCtrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventContentSize {
			select {
			case tallCh <- ev.ContentSize:
			default:
			}
		}
	})
	if err := tallCtrl.Start(ctx, 400, 100, 1.0); err != nil {
		t.Fatalf("tall Start: %v", err)
	}
	if err := tallCtrl.LoadHTML(`<!doctype html><html><body style="margin:0"><div style="height:1000px;background:linear-gradient(#e76f51,#264653)">Tall capped content</div></body></html>`, ""); err != nil {
		t.Fatalf("tall LoadHTML: %v", err)
	}
	tm := waitContentMetrics(t, tallCh, "tall capped widget metrics", func(m webview.ContentMetrics) bool {
		return m.ContentHeight >= 990 && m.ClientHeight == 250
	})
	if tallCtrl.EffectiveHeight() != 250 {
		t.Fatalf("expected capped EffectiveHeight=250, got %d", tallCtrl.EffectiveHeight())
	}
	// At top: upward scroll passes to outer, downward scroll is consumed internally.
	if tallCtrl.CanConsumeScroll(1) {
		t.Fatalf("capped widget at top must pass scroll-up to outer: %+v", tm)
	}
	if !tallCtrl.CanConsumeScroll(-1) {
		t.Fatalf("capped widget at top must consume scroll-down: %+v", tm)
	}

	// Scroll down inside the capped widget until it reaches the bottom.
	for i := 0; i < 12; i++ {
		_ = tallCtrl.SendWheel(200, 125, 0, -200, 0)
		time.Sleep(40 * time.Millisecond)
	}
	tmBottom := waitContentMetrics(t, tallCh, "tall widget scrolled to bottom", func(m webview.ContentMetrics) bool {
		return m.ScrollTop+m.ClientHeight >= m.ScrollHeight-2
	})
	if tallCtrl.CanConsumeScroll(-1) {
		t.Fatalf("capped widget at bottom must pass scroll-down to outer: %+v", tmBottom)
	}
	if !tallCtrl.CanConsumeScroll(1) {
		t.Fatalf("capped widget at bottom must still consume scroll-up: %+v", tmBottom)
	}
	t.Logf("capped scroll handoff verified: top=%+v -> bottom=%+v", tm, tmBottom)

	// Offscreen suspension: SetHidden(true) pauses frame production.
	if err := tallCtrl.SetHidden(true); err != nil {
		t.Fatalf("SetHidden(true): %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	before := tallCtrl.Stats().FramesReceived
	time.Sleep(300 * time.Millisecond)
	after := tallCtrl.Stats().FramesReceived
	if after != before {
		t.Fatalf("expected 0 frames while offscreen-hidden, got %d", after-before)
	}
	if err := tallCtrl.SetHidden(false); err != nil {
		t.Fatalf("SetHidden(false): %v", err)
	}

	// Verify reading-position preservation when shortCtrl above viewport grows from 120 -> 300.
	outerScroll := webview.AdjustReadingPosition(400, 50, 120, 300)
	if outerScroll != 580 {
		t.Fatalf("expected adjusted reading position 580, got %v", outerScroll)
	}
}
