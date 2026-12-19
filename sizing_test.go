package webview

import (
	"testing"
	"time"
)

func TestClampContentHeight(t *testing.T) {
	if got := ClampContentHeight(0, 16, 400); got != 16 {
		t.Fatalf("expected 16, got %d", got)
	}
	if got := ClampContentHeight(250, 16, 400); got != 250 {
		t.Fatalf("expected 250, got %d", got)
	}
	if got := ClampContentHeight(900, 16, 400); got != 400 {
		t.Fatalf("expected 400, got %d", got)
	}
	if got := ClampContentHeight(900, 16, 0); got != 900 {
		t.Fatalf("expected uncapped 900, got %d", got)
	}
}

func TestCanConsumeVerticalScroll(t *testing.T) {
	// Uncapped / no overflow never traps outer scroll.
	uncapped := ContentMetrics{ContentHeight: 150, ScrollHeight: 150, ClientHeight: 150, ScrollTop: 0}
	if CanConsumeVerticalScroll(uncapped, -1) || CanConsumeVerticalScroll(uncapped, 1) {
		t.Fatalf("uncapped view must never consume vertical scroll")
	}

	// Capped at top: passes scroll up (+1), consumes scroll down (-1).
	atTop := ContentMetrics{ContentHeight: 1000, ScrollHeight: 1000, ClientHeight: 300, ScrollTop: 0}
	if CanConsumeVerticalScroll(atTop, 1) {
		t.Fatalf("capped view at top must pass scroll-up to outer container")
	}
	if !CanConsumeVerticalScroll(atTop, -1) {
		t.Fatalf("capped view at top must consume scroll-down")
	}

	// Capped in middle: consumes both directions.
	mid := ContentMetrics{ContentHeight: 1000, ScrollHeight: 1000, ClientHeight: 300, ScrollTop: 200}
	if !CanConsumeVerticalScroll(mid, 1) || !CanConsumeVerticalScroll(mid, -1) {
		t.Fatalf("capped view in middle must consume both scroll directions")
	}

	// Capped at bottom: consumes scroll up (+1), passes scroll down (-1).
	atBottom := ContentMetrics{ContentHeight: 1000, ScrollHeight: 1000, ClientHeight: 300, ScrollTop: 700}
	if !CanConsumeVerticalScroll(atBottom, 1) {
		t.Fatalf("capped view at bottom must consume scroll-up")
	}
	if CanConsumeVerticalScroll(atBottom, -1) {
		t.Fatalf("capped view at bottom must pass scroll-down to outer container")
	}
}

func TestAdjustReadingPosition(t *testing.T) {
	// Widget above viewport expands by +120px -> scroll offset shifts +120px to keep reading stable.
	if got := AdjustReadingPosition(500, 100, 200, 320); got != 620 {
		t.Fatalf("expected 620, got %v", got)
	}
	// Widget below viewport expands -> scroll offset stays 500.
	if got := AdjustReadingPosition(500, 600, 200, 320); got != 500 {
		t.Fatalf("expected 500, got %v", got)
	}
}

func TestIsOffscreen(t *testing.T) {
	if !IsOffscreen(0, 100, 500, 400, 50) {
		t.Fatalf("item far above viewport should be offscreen")
	}
	if IsOffscreen(460, 100, 500, 400, 50) {
		t.Fatalf("item overlapping viewport should be onscreen")
	}
	if !IsOffscreen(1000, 100, 500, 400, 50) {
		t.Fatalf("item far below viewport should be offscreen")
	}
}

func TestResizeLoopGuard(t *testing.T) {
	var g resizeLoopGuard
	t0 := time.Now()

	if !g.Allow(400, 200, t0) {
		t.Fatal("initial resize must be allowed")
	}
	if !g.Allow(400, 210, t0.Add(20*time.Millisecond)) {
		t.Fatal("first growth must be allowed")
	}
	// Immediate A->B->A oscillation at same width must be blocked.
	if g.Allow(400, 200, t0.Add(40*time.Millisecond)) {
		t.Fatal("immediate oscillation back to 200 must be blocked")
	}

	// Runaway monotonic growth loop (e.g. min-height: calc(100vh + 40px)) must trip breaker.
	g.Reset()
	allowed := 0
	for i := 0; i < 12; i++ {
		if g.Allow(400, 200+i*40, t0.Add(time.Duration(i)*30*time.Millisecond)) {
			allowed++
		}
	}
	if allowed >= 10 {
		t.Fatalf("expected runaway growth loop breaker to trip, allowed=%d", allowed)
	}

	// Width change resets the guard and allows legitimate reflow.
	if !g.Allow(250, 600, t0.Add(400*time.Millisecond)) {
		t.Fatal("width change must reset loop guard and allow reflow")
	}
}
