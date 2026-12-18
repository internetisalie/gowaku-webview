package webview

import (
	"context"
	"image"
	"math"
	"time"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/core"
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

	OnError func(error)
	OnEvent func(Event)
}

func (w WebView) CreateState() core.State {
	return &webViewState{}
}

type webViewState struct {
	core.StateBase

	ctrl     *Controller
	owned    bool
	img      *paint.Image
	started  bool
	width    int
	height   int
	held     bool
	scale    float32
}

func (s *webViewState) InitState() {
	w := s.Widget().(WebView)
	if w.Controller != nil {
		s.ctrl = w.Controller
	} else {
		s.ctrl = NewController()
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
			s.img = paint.NewImage(f)
		}
	} else if w.HTML != "" {
		_ = s.ctrl.LoadHTML(w.HTML, w.BaseURL)
	} else if w.URL != "" {
		_ = s.ctrl.LoadURL(w.URL)
	}

	s.ctrl.OnFrame(func(im *image.RGBA) {
		pimg := paint.NewImage(im)
		gowaku.Post(func() {
			if s.Mounted() {
				s.SetState(func() {
					s.img = pimg
				})
			}
		})
	})
	if w.OnEvent != nil {
		onEvent := w.OnEvent
		s.ctrl.OnEvent(func(ev Event) {
			gowaku.Post(func() {
				if s.Mounted() {
					onEvent(ev)
				}
			})
		})
	}
}

func (s *webViewState) Dispose() {
	if s.ctrl != nil {
		s.ctrl.OnFrame(nil)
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
				gowaku.Post(func() {
					if s.Mounted() {
						onErr(err)
					}
				})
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

	return basic.LayoutBuilder{
		Content: func(_ core.BuildContext, c layout.Constraints) core.Widget {
			w := int(math.Round(float64(c.MaxW)))
			h := int(math.Round(float64(c.MaxH)))
			if !math.IsInf(float64(c.MaxW), 0) && !math.IsInf(float64(c.MaxH), 0) && w > 0 && h > 0 {
				s.ensureSize(w, h, scale)
			} else {
				if w <= 0 || math.IsInf(float64(c.MaxW), 0) {
					w = 640
				}
				if h <= 0 || math.IsInf(float64(c.MaxH), 0) {
					h = 480
				}
				s.ensureSize(w, h, scale)
			}

			pic := basic.Image{
				Source: s.img,
				Width:  float32(w),
				Height: float32(h),
				Label:  label,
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
							_ = s.ctrl.SendMouse(proto.MouseMove, proto.MouseButtonLeft, x, y, 16, 0) // EVENTFLAG_LEFT_MOUSE_BUTTON = 1<<4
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
							e.Handled = true
							_ = s.ctrl.SendWheel(x, y, int(e.Scroll.X*48), int(e.Scroll.Y*48), 0)
						}
					}
				},
			}

			return focusTarget{
				ctrl:  s.ctrl,
				child: listener,
			}
		},
	}
}

type focusTarget struct {
	ctrl  *Controller
	child core.Widget
}

type focusRender struct {
	layout.RenderFocus
	ctrl *Controller
}

func (r *focusRender) HandleText(t string) {
	if r.ctrl != nil && t != "" {
		_ = r.ctrl.SendText(t)
	}
}

func (f focusTarget) Key() core.Key            { return nil }
func (f focusTarget) ChildWidget() core.Widget { return f.child }
func (f focusTarget) CreateRenderObject() core.RenderObject {
	return &focusRender{
		ctrl: f.ctrl,
		RenderFocus: layout.RenderFocus{
			Enabled: true,
			OnFocusChange: func(on bool) {
				if f.ctrl != nil {
					_ = f.ctrl.SendFocus(on)
				}
			},
		},
	}
}
func (f focusTarget) UpdateRenderObject(ro core.RenderObject) {
	if fr, ok := ro.(*focusRender); ok {
		fr.ctrl = f.ctrl
	}
}
