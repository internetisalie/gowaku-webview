package webview

import (
	"context"
	"image"
	"math"
	"slices"
	"time"

	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/interact"

	"github.com/internetisalie/gowaku-webview/internal/proto"
)

// WebView is a Gowaku widget that renders an offscreen CEF browser viewport.
type WebView struct {
	core.StatefulBase

	Controller *Controller
	URL        string
	HTML       string
	BaseURL    string
	Label      string
	Scale      float32
	Sizing     SizingMode
	// MaxHeight caps a ContentHeight view, 0 for none. With Sizing ContentHeight it is also the
	// cap of the Controller's content sizing, a given Controller's included, and a new value
	// takes effect at the next build.
	MaxHeight int
	MinHeight int
	Offscreen bool

	// PassKeys are the keys the WebView does not forward to the page while it has the keyboard. It
	// leaves them unhandled, so they reach the focus targets above it, as Escape reaches a dialog.
	PassKeys []input.KeyCode

	OnError         func(error)
	OnEvent         func(Event)
	OnContentHeight func(height int)
}

func (w WebView) CreateState() core.State {
	return &webViewState{}
}

type webViewState struct {
	core.StateBase

	ctrl          *Controller
	owned         bool
	img           *paint.Image
	imgLogW       float32
	imgLogH       float32
	started       bool
	width         int
	height        int
	held          bool
	scale         float32
	offscreen     bool
	contentHeight int
	post          func(func())
}

func (s *webViewState) InitState() {
	w := s.Widget().(WebView)
	if w.Controller != nil {
		s.ctrl = w.Controller
	} else {
		var opts []Option
		if w.Sizing == ContentHeight {
			opts = append(opts, WithContentSizing(w.MaxHeight))
			if w.MinHeight > 0 {
				opts = append(opts, WithMinHeight(w.MinHeight))
			}
		}
		s.ctrl = NewController(opts...)
		s.owned = true
	}
	s.scale = w.Scale
	if s.scale <= 0 {
		s.scale = 1.0
	}
	if s.ctrl.Started() {
		s.started = true
		s.width, s.height = s.ctrl.Size()
		if f := s.ctrl.Frame(); f != nil {
			sc := s.ctrl.FrameScale()
			s.img = paint.NewImage(f)
			s.imgLogW = float32(f.Rect.Dx()) / sc
			s.imgLogH = float32(f.Rect.Dy()) / sc
		}
	} else if w.HTML != "" {
		_ = s.ctrl.LoadHTML(w.HTML, w.BaseURL)
	} else if w.URL != "" {
		_ = s.ctrl.LoadURL(w.URL)
	}

	// Frames, events and heights reach the UI goroutine through the State's Poster, which drops
	// them once the WebView has left the tree and delivers them under gowakutest as well.
	s.post = s.Poster()
	s.ctrl.OnFrame(func(im *image.RGBA) {
		pimg := paint.NewImage(im)
		sc := s.ctrl.FrameScale()
		lw := float32(im.Rect.Dx()) / sc
		lh := float32(im.Rect.Dy()) / sc
		s.post(func() {
			s.SetState(func() {
				s.img = pimg
				s.imgLogW = lw
				s.imgLogH = lh
			})
		})
	})
	if w.OnEvent != nil {
		onEvent := w.OnEvent
		s.ctrl.OnEvent(func(ev Event) {
			s.post(func() { onEvent(ev) })
		})
	}
	s.ctrl.setOnContentSize(func(_ ContentMetrics, effH int) {
		if effH <= 0 {
			return
		}
		s.post(func() {
			if s.contentHeight != effH {
				s.SetState(func() {
					s.contentHeight = effH
				})
				if onCH := s.Widget().(WebView).OnContentHeight; onCH != nil {
					onCH(effH)
				}
			}
		})
	})
}

func (s *webViewState) Dispose() {
	if s.ctrl != nil {
		s.ctrl.OnFrame(nil)
		s.ctrl.setOnContentSize(nil)
		if s.owned {
			_ = s.ctrl.Close()
		}
	}
	s.StateBase.Dispose()
}

func (s *webViewState) ensureSize(w, h int, scale float32) {
	if w <= 0 || h <= 0 {
		return
	}
	if scale <= 0 {
		scale = 1.0
	}
	if !s.started {
		s.started = true
		s.width = w
		s.height = h
		s.scale = scale
		ctrl := s.ctrl
		onErr := s.Widget().(WebView).OnError
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := ctrl.Start(ctx, w, h, scale); err != nil && onErr != nil {
				s.post(func() { onErr(err) })
			}
		}()
		return
	}
	if s.width != w || s.height != h || s.scale != scale {
		s.width = w
		s.height = h
		s.scale = scale
		_ = s.ctrl.Resize(w, h, scale)
	}
}

func (s *webViewState) Build(ctx core.BuildContext) core.Widget {
	wv := s.Widget().(WebView)
	label := wv.Label
	if label == "" {
		label = "WebView"
	}
	scale := wv.Scale
	if scale <= 0 {
		scale = basic.MediaQueryOf(ctx).Scale
	}
	if scale <= 0 {
		scale = 1.0
	}
	if wv.Offscreen != s.offscreen {
		s.offscreen = wv.Offscreen
		_ = s.ctrl.SetHidden(wv.Offscreen)
	}
	if wv.Sizing == ContentHeight {
		// A content-sized view takes its MaxHeight to its controller, so a new cap resizes the
		// browser viewport rather than clipping it.
		_ = s.ctrl.SetMaxHeight(wv.MaxHeight)
	}

	return basic.LayoutBuilder{
		Content: func(_ core.BuildContext, c layout.Constraints) core.Widget {
			w := int(math.Round(float64(c.MaxW)))
			if w <= 0 || math.IsInf(float64(c.MaxW), 0) {
				w = 640
			}
			var h int
			if wv.Sizing == ContentHeight || s.ctrl.ContentSizing() {
				h = s.contentHeight
				if h <= 0 {
					h = s.ctrl.EffectiveHeight()
				}
				if h <= 0 {
					if wv.MinHeight > 0 {
						h = wv.MinHeight
					} else {
						h = 120
					}
				}
				if wv.MaxHeight > 0 && h > wv.MaxHeight {
					h = wv.MaxHeight
				}
				s.ensureSize(w, h, scale)
			} else {
				h = int(math.Round(float64(c.MaxH)))
				if h <= 0 || math.IsInf(float64(c.MaxH), 0) {
					h = 480
				}
				s.ensureSize(w, h, scale)
			}

			// Render the image at its own logical dimensions inside a clipped box so
			// live resize never stretches or distorts the previous frame.
			imgW, imgH := s.imgLogW, s.imgLogH
			if imgW <= 0 || imgH <= 0 {
				imgW, imgH = float32(w), float32(h)
			}
			pic := basic.SizedBox{
				Width:  float32(w),
				Height: float32(h),
				Child: basic.ClipRect{
					Child: basic.Align{
						Alignment: layout.AlignTopLeft,
						Child: basic.Image{
							Source: s.img,
							Width:  imgW,
							Height: imgH,
							Label:  label,
						},
					},
				},
			}

			listener := interact.Listener{
				Child: pic,
				OnPointer: func(e *core.PointerEvent) {
					x := int(math.Round(float64(e.Pos.X)))
					y := int(math.Round(float64(e.Pos.Y)))
					switch e.Kind {
					case core.PointerDown:
						s.held = true
						e.Handled = true
						_ = s.ctrl.SendMouse(proto.MouseDown, proto.MouseButtonLeft, x, y, 0, 1)
					case core.PointerMove:
						if s.held {
							e.Handled = true
							_ = s.ctrl.SendMouse(proto.MouseMove, proto.MouseButtonLeft, x, y, 16, 0)
						} else {
							_ = s.ctrl.SendMouse(proto.MouseMove, proto.MouseButtonLeft, x, y, 0, 0)
						}
					case core.PointerUp, core.PointerCancel:
						if s.held {
							s.held = false
							e.Handled = true
							_ = s.ctrl.SendMouse(proto.MouseUp, proto.MouseButtonLeft, x, y, 0, 1)
						}
					case core.PointerScroll:
						if e.Scroll.X != 0 || e.Scroll.Y != 0 {
							if wv.Sizing == ContentHeight || s.ctrl.ContentSizing() {
								if e.Scroll.X != 0 || s.ctrl.CanConsumeScroll(e.Scroll.Y) {
									e.Handled = true
									_ = s.ctrl.SendWheel(x, y, int(e.Scroll.X*48), int(e.Scroll.Y*48), 0)
								}
							} else {
								e.Handled = true
								_ = s.ctrl.SendWheel(x, y, int(e.Scroll.X*48), int(e.Scroll.Y*48), 0)
							}
						}
					}
				},
			}

			return focusTarget{
				ctrl:  s.ctrl,
				pass:  wv.PassKeys,
				child: listener,
			}
		},
	}
}

// pageInput is what the WebView's focus sends to the page: a *Controller.
type pageInput interface {
	SendKey(kind proto.KeyKind, keyCode int, modifiers uint32) error
	SendText(text string) error
	SendFocus(focused bool) error
	IMESetComposition(text string) error
	IMECancel() error
	Copy() error
	Cut() error
	Paste() error
	SelectAll() error
}

type focusTarget struct {
	ctrl  pageInput
	pass  []input.KeyCode
	child core.Widget
}

type focusRender struct {
	layout.RenderFocus
	ctrl pageInput
	pass []input.KeyCode
}

func (r *focusRender) HandleText(t string) {
	if r.ctrl != nil && t != "" {
		_ = r.ctrl.SendText(t)
	}
}

func (r *focusRender) HandleComposition(c *input.Composition) {
	if r.ctrl == nil {
		return
	}
	if c == nil || c.Text == "" {
		_ = r.ctrl.IMECancel()
		return
	}
	_ = r.ctrl.IMESetComposition(c.Text)
}

func (f focusTarget) Key() core.Key            { return nil }
func (f focusTarget) ChildWidget() core.Widget { return f.child }
func (f focusTarget) CreateRenderObject() core.RenderObject {
	fr := &focusRender{ctrl: f.ctrl, pass: f.pass}
	fr.RenderFocus = layout.RenderFocus{
		Enabled: true,
		OnFocusChange: func(on bool) {
			if fr.ctrl != nil {
				_ = fr.ctrl.SendFocus(on)
			}
		},
		OnKey: func(e *core.KeyEvent) bool {
			return handleFocusKey(fr.ctrl, fr.pass, e)
		},
	}
	return fr
}
func (f focusTarget) UpdateRenderObject(ro core.RenderObject) {
	if fr, ok := ro.(*focusRender); ok {
		fr.ctrl, fr.pass = f.ctrl, f.pass
	}
}

func handleFocusKey(ctrl pageInput, pass []input.KeyCode, e *core.KeyEvent) bool {
	if ctrl == nil || e == nil || slices.Contains(pass, e.Key) {
		return false
	}
	// Let Tab traverse native Gowaku focus unless Ctrl/Alt is held.
	if e.Key == input.KeyTab {
		return false
	}
	// Handle standard clipboard & selection shortcuts (Ctrl on Linux/Win, Command on macOS).
	if e.Modifiers&input.ModControl != 0 {
		switch e.Key {
		case input.KeyC:
			_ = ctrl.Copy()
			return true
		case input.KeyX:
			_ = ctrl.Cut()
			return true
		case input.KeyV:
			_ = ctrl.Paste()
			return true
		case input.KeyA:
			_ = ctrl.SelectAll()
			return true
		}
	}
	vk := mapVirtualKey(e.Key)
	if vk == 0 {
		return false
	}
	var cefMods uint32
	if e.Modifiers&input.ModShift != 0 {
		cefMods |= 1 << 1
	}
	if e.Modifiers&input.ModControl != 0 {
		cefMods |= 1 << 2
	}
	if e.Modifiers&input.ModAlt != 0 {
		cefMods |= 1 << 3
	}
	_ = ctrl.SendKey(proto.KeyDown, vk, cefMods)
	_ = ctrl.SendKey(proto.KeyUp, vk, cefMods)
	return true
}

func mapVirtualKey(k input.KeyCode) int {
	switch k {
	case input.KeyBackspace:
		return 0x08
	case input.KeyEnter:
		return 0x0D
	case input.KeyEscape:
		return 0x1B
	case input.KeyLeft:
		return 0x25
	case input.KeyUp:
		return 0x26
	case input.KeyRight:
		return 0x27
	case input.KeyDown:
		return 0x28
	case input.KeyHome:
		return 0x24
	case input.KeyEnd:
		return 0x23
	case input.KeyPageUp:
		return 0x21
	case input.KeyPageDown:
		return 0x22
	case input.KeyDelete:
		return 0x2E
	default:
		return 0
	}
}
