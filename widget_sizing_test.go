package webview

import (
	"image"
	"image/color"
	"path/filepath"
	"testing"

	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/widgets/basic"

	"github.com/internetisalie/gowaku-webview/internal/proto"
)

// measured hands c a measurement of a page contentHeight tall, as the helper's sizing channel does.
func measured(c *Controller, contentHeight, clientHeight int) {
	c.handleEvent(proto.HelperMessage{ContentSize: &proto.ContentSizeEvent{
		ContentHeight: uint32(contentHeight), ScrollHeight: uint32(contentHeight), ClientHeight: uint32(clientHeight), Width: 400,
	}})
}

// TestSetMaxHeightTakesTheLatestMeasurement uncaps and caps a measured view: its height follows at
// once, and the view is told each new height.
func TestSetMaxHeightTakesTheLatestMeasurement(t *testing.T) {
	c := NewController(WithContentSizing(250))
	var told []int
	c.setOnContentSize(func(_ ContentMetrics, h int) { told = append(told, h) })
	measured(c, 1000, 250)
	if h := c.EffectiveHeight(); h != 250 {
		t.Fatalf("capped at 250: height %d", h)
	}
	for _, step := range []struct{ max, want int }{{0, 1000}, {300, 300}, {300, 300}, {2000, 1000}} {
		if err := c.SetMaxHeight(step.max); err != nil {
			t.Fatal(err)
		}
		if h, m := c.EffectiveHeight(), c.MaxHeight(); h != step.want || m != step.max {
			t.Fatalf("SetMaxHeight(%d): height %d, cap %d; want %d, %d", step.max, h, m, step.want, step.max)
		}
	}
	if want := []int{250, 1000, 300, 1000}; len(told) != len(want) || told[0] != want[0] || told[1] != want[1] || told[2] != want[2] || told[3] != want[3] {
		t.Fatalf("heights told %v, want %v", told, want)
	}
}

// TestWebViewTakesFramesAndHeightsInTheTester hands a WebView's controller a frame and a
// measurement under gowakutest, which runs a State's posted work and no gowaku.Post: the view
// paints the frame at the measured height and reports it.
func TestWebViewTakesFramesAndHeightsInTheTester(t *testing.T) {
	c := NewController(WithHelperPath(filepath.Join(t.TempDir(), "no-helper")), WithContentSizing(0))
	defer c.Close()
	var heights []int
	view := WebView{Controller: c, Sizing: ContentHeight, Label: "page", OnContentHeight: func(h int) { heights = append(heights, h) }}
	root := basic.Align{Alignment: layout.AlignTopLeft, Child: basic.SizedBox{Width: 300, Child: view}}
	tt := gowakutest.New(t, root, gowakutest.Options{Width: 400, Height: 400})
	red := color.RGBA{0xd0, 0x20, 0x20, 0xff}
	frame := image.NewRGBA(image.Rect(0, 0, 300, 180))
	for i := 0; i < len(frame.Pix); i += 4 {
		frame.Pix[i], frame.Pix[i+1], frame.Pix[i+2], frame.Pix[i+3] = red.R, red.G, red.B, red.A
	}
	c.handleFrame(frame, 300, 180, 1)
	measured(c, 180, 180)
	tt.Settle()
	n, ok := tt.Find("page")
	if !ok {
		t.Fatalf("no page:\n%s", tt.Dump())
	}
	if n.Rect.H != 180 {
		t.Fatalf("the view is %v tall, want the measured 180", n.Rect.H)
	}
	if len(heights) != 1 || heights[0] != 180 {
		t.Fatalf("heights reported %v, want [180]", heights)
	}
	shot, painted := tt.Screenshot(), 0
	b := shot.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := shot.At(x, y).RGBA()
			if r>>8 > 0xc0 && g>>8 < 0x40 && bl>>8 < 0x40 {
				painted++
			}
		}
	}
	if painted < 300*180/2 {
		t.Fatalf("the frame painted %d pixels, want most of %d", painted, 300*180)
	}
}
