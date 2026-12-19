package webview

import (
	"testing"

	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/interact"

	"github.com/internetisalie/gowaku-webview/internal/proto"
)

// pageKeys records the keys the focus target sends to the page.
type pageKeys struct{ down []int }

func (p *pageKeys) SendKey(kind proto.KeyKind, keyCode int, _ uint32) error {
	if kind == proto.KeyDown {
		p.down = append(p.down, keyCode)
	}
	return nil
}
func (*pageKeys) SendText(string) error          { return nil }
func (*pageKeys) SendFocus(bool) error           { return nil }
func (*pageKeys) IMESetComposition(string) error { return nil }
func (*pageKeys) IMECancel() error               { return nil }
func (*pageKeys) Copy() error                    { return nil }
func (*pageKeys) Cut() error                     { return nil }
func (*pageKeys) Paste() error                   { return nil }
func (*pageKeys) SelectAll() error               { return nil }

// TestPassKeysReachAncestors presses into the page's focus target, which takes the keyboard. A
// passed key reaches the Focus above it and not the page; any other key reaches the page alone.
func TestPassKeysReachAncestors(t *testing.T) {
	page := &pageKeys{}
	var above []input.KeyCode
	root := interact.Focus{
		Enabled: true,
		OnKey: func(e *core.KeyEvent) bool {
			above = append(above, e.Key)
			return true
		},
		Child: basic.Center{Child: focusTarget{
			ctrl: page,
			pass: []input.KeyCode{input.KeyEscape},
			child: interact.GestureDetector{OnTapDown: func() {}, Child: basic.SizedBox{
				Width: 200, Height: 100, Child: basic.Image{Label: "page", Width: 200, Height: 100},
			}},
		}},
	}
	tt := gowakutest.New(t, root, gowakutest.Options{})
	tt.Tap("page")

	tt.Key(input.KeyEscape, 0)
	if len(above) != 1 || above[0] != input.KeyEscape || len(page.down) != 0 {
		t.Fatalf("Escape: above %v, page %v; want it above only", above, page.down)
	}
	tt.Key(input.KeyEnter, 0)
	if len(above) != 1 || len(page.down) != 1 || page.down[0] != 0x0D {
		t.Fatalf("Enter: above %v, page %v; want it on the page only", above, page.down)
	}
}
