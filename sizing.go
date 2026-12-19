package webview

import "time"

// SizingMode controls how a WebView determines its height.
type SizingMode int

const (
	// Viewport sizes the WebView to the bounds provided by its parent layout (default).
	Viewport SizingMode = iota
	// ContentHeight sizes the WebView to the document's intrinsic height, capped at MaxHeight.
	ContentHeight
)

// ContentMetrics reports the document's measured height and vertical scroll state.
type ContentMetrics struct {
	ContentHeight int
	ScrollHeight  int
	ClientHeight  int
	ScrollTop     int
	Width         int
}

// ClampContentHeight clamps an intrinsic content height to [minHeight, maxHeight].
// A zero or negative maxHeight means uncapped.
func ClampContentHeight(contentHeight, minHeight, maxHeight int) int {
	if minHeight <= 0 {
		minHeight = 1
	}
	h := contentHeight
	if h < minHeight {
		h = minHeight
	}
	if maxHeight > 0 && h > maxHeight {
		h = maxHeight
	}
	return h
}

// CanConsumeVerticalScroll reports whether a capped ContentHeight view should consume
// a vertical wheel delta (positive = scroll up toward top, negative = scroll down toward bottom)
// instead of letting the outer native scroll container scroll past the view.
func CanConsumeVerticalScroll(m ContentMetrics, deltaY float32) bool {
	if deltaY == 0 {
		return false
	}
	// No internal vertical overflow: never trap outer scrolling.
	if m.ScrollHeight <= m.ClientHeight+1 {
		return false
	}
	if deltaY > 0 {
		// Scrolling up: consume only if not already at top.
		return m.ScrollTop > 0
	}
	// Scrolling down: consume only if not already at bottom.
	return m.ScrollTop+m.ClientHeight < m.ScrollHeight-1
}

// AdjustReadingPosition adjusts an outer scroll container's vertical offset when an
// inline widget changes height, preserving the user's reading position when the
// changed widget sits above the current scroll offset.
func AdjustReadingPosition(scrollOffset, itemTop, oldHeight, newHeight float32) float32 {
	if itemTop+oldHeight <= scrollOffset+0.5 {
		next := scrollOffset + (newHeight - oldHeight)
		if next < 0 {
			return 0
		}
		return next
	}
	return scrollOffset
}

// IsOffscreen reports whether a widget occupying [itemTop, itemTop+itemHeight] lies
// completely outside [viewportTop-margin, viewportTop+viewportHeight+margin].
func IsOffscreen(itemTop, itemHeight, viewportTop, viewportHeight, margin float32) bool {
	if itemHeight <= 0 || viewportHeight <= 0 {
		return false
	}
	return itemTop+itemHeight < viewportTop-margin || itemTop > viewportTop+viewportHeight+margin
}

// resizeLoopGuard prevents feedback loops from viewport-relative CSS (e.g. min-height: calc(100vh + 20px))
// and A<->B 1px oscillation without blocking legitimate width-change or DOM-mutation resizes.
type resizeLoopGuard struct {
	lastWidth   int
	lastHeight  int
	prevHeight  int
	lastAt      time.Time
	rapidGrowth int
}

func (g *resizeLoopGuard) Allow(width, targetHeight int, now time.Time) bool {
	if targetHeight <= 0 {
		return false
	}
	if width != g.lastWidth {
		g.lastWidth = width
		g.prevHeight = g.lastHeight
		g.lastHeight = targetHeight
		g.lastAt = now
		g.rapidGrowth = 0
		return true
	}
	if targetHeight == g.lastHeight {
		return false
	}
	dt := now.Sub(g.lastAt)
	// Suppress immediate A -> B -> A oscillation at the same width.
	if dt < 200*time.Millisecond && targetHeight == g.prevHeight {
		return false
	}
	// Break runaway monotonic growth loops (e.g. calc(100vh + 40px)) at a fixed width.
	if dt < 250*time.Millisecond && targetHeight > g.lastHeight {
		g.rapidGrowth++
		if g.rapidGrowth > 4 {
			return false
		}
	} else if dt >= 500*time.Millisecond {
		g.rapidGrowth = 0
	}
	g.prevHeight = g.lastHeight
	g.lastHeight = targetHeight
	g.lastAt = now
	return true
}

func (g *resizeLoopGuard) Reset() {
	*g = resizeLoopGuard{}
}
