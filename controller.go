package webview

import (
	"context"
	"image"
	"io"
	"sync"

	"github.com/internetisalie/gowaku-webview/internal/ipc"
	"github.com/internetisalie/gowaku-webview/internal/proto"
)

// ErrIncompatibleHelper indicates the native helper binary uses a different IPC protocol version.
var ErrIncompatibleHelper = ipc.ErrIncompatibleHelper

// LoadingState reports navigation loading and history availability.
type LoadingState struct {
	Loading      bool
	CanGoBack    bool
	CanGoForward bool
}

// LoadError reports a failed page load.
type LoadError struct {
	Code      int
	Text      string
	FailedURL string
}

// EventKind identifies a browser lifecycle or navigation event.
type EventKind int

const (
	EventTitle EventKind = iota + 1
	EventLoading
	EventNavigated
	EventLoadError
	EventClosed
	EventFatal
)

// Event is emitted by a Controller when the browser reports state changes.
type Event struct {
	Kind      EventKind
	Title     string
	URL       string
	Loading   LoadingState
	LoadError LoadError
	FatalCode int
	FatalMsg  string
}

// Option configures a Controller.
type Option func(*controllerConfig)

type controllerConfig struct {
	helperPath string
	cacheDir   string
	scale      float32
	stderr     io.Writer
}

// WithHelperPath sets an explicit path to the native gowaku-webview-helper binary.
func WithHelperPath(path string) Option {
	return func(c *controllerConfig) { c.helperPath = path }
}

// WithCacheDir sets the CEF cache directory for this session. Empty uses an ephemeral temp directory.
func WithCacheDir(dir string) Option {
	return func(c *controllerConfig) { c.cacheDir = dir }
}

// WithScale sets the initial device scale factor (default 1.0).
func WithScale(scale float32) Option {
	return func(c *controllerConfig) { c.scale = scale }
}

// WithStderr redirects helper stderr diagnostics.
func WithStderr(w io.Writer) Option {
	return func(c *controllerConfig) { c.stderr = w }
}

// Controller manages one independent WebView browser session.
type Controller struct {
	cfg controllerConfig

	mu           sync.Mutex
	session      *ipc.Session
	closed       bool
	width        uint32
	height       uint32
	scale        float32
	pendingURL   string
	pendingHTML  string
	pendingBase  string
	hasPending   bool
	title        string
	url          string
	loading      LoadingState
	frame        *image.RGBA
	onFrame      func(*image.RGBA)
	onEvent      func(Event)
}

// NewController creates a new independent WebView controller.
func NewController(opts ...Option) *Controller {
	cfg := controllerConfig{scale: 1.0}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &Controller{
		cfg:   cfg,
		scale: cfg.scale,
	}
}

// Start launches the underlying helper session if not already started.
func (c *Controller) Start(ctx context.Context, width, height int, scale float32) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	if c.session != nil {
		c.mu.Unlock()
		return nil
	}
	if width <= 0 {
		width = 640
	}
	if height <= 0 {
		height = 480
	}
	if scale <= 0 {
		scale = c.scale
	}
	if scale <= 0 {
		scale = 1.0
	}
	c.width = uint32(width)
	c.height = uint32(height)
	c.scale = scale
	cfg := ipc.Config{
		HelperPath: c.cfg.helperPath,
		Width:      c.width,
		Height:     c.height,
		Scale:      c.scale,
		CacheDir:   c.cfg.cacheDir,
		Stderr:     c.cfg.stderr,
		OnFrame:    c.handleFrame,
		OnEvent:    c.handleEvent,
	}
	c.mu.Unlock()

	sess, err := ipc.Start(ctx, cfg)
	if err != nil {
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = sess.Close()
		return ipc.ErrSessionClosed
	}
	c.session = sess
	hasPending := c.hasPending
	pURL := c.pendingURL
	pHTML := c.pendingHTML
	pBase := c.pendingBase
	c.hasPending = false
	c.mu.Unlock()

	if hasPending {
		if pHTML != "" {
			_, _ = sess.LoadHTML(pHTML, pBase)
		} else if pURL != "" {
			_, _ = sess.LoadURL(pURL)
		}
	}
	return nil
}

func (c *Controller) handleFrame(img *image.RGBA, w, h int, scale float32) {
	c.mu.Lock()
	c.frame = img
	fn := c.onFrame
	c.mu.Unlock()
	if fn != nil {
		fn(img)
	}
}

func (c *Controller) handleEvent(msg proto.HelperMessage) {
	var ev Event
	c.mu.Lock()
	switch {
	case msg.Title != nil:
		c.title = msg.Title.Title
		ev = Event{Kind: EventTitle, Title: msg.Title.Title}
	case msg.Loading != nil:
		c.loading = LoadingState{
			Loading:      msg.Loading.Loading,
			CanGoBack:    msg.Loading.CanGoBack,
			CanGoForward: msg.Loading.CanGoForward,
		}
		ev = Event{Kind: EventLoading, Loading: c.loading}
	case msg.Navigated != nil:
		c.url = msg.Navigated.URL
		ev = Event{Kind: EventNavigated, URL: msg.Navigated.URL}
	case msg.LoadError != nil:
		ev = Event{
			Kind: EventLoadError,
			LoadError: LoadError{
				Code:      int(msg.LoadError.ErrorCode),
				Text:      msg.LoadError.ErrorText,
				FailedURL: msg.LoadError.FailedURL,
			},
		}
	case msg.Closed != nil:
		ev = Event{Kind: EventClosed}
	case msg.Fatal != nil:
		ev = Event{Kind: EventFatal, FatalCode: int(msg.Fatal.Code), FatalMsg: msg.Fatal.Message}
	}
	fn := c.onEvent
	c.mu.Unlock()
	if ev.Kind != 0 && fn != nil {
		fn(ev)
	}
}

// OnFrame sets a callback invoked whenever a fresh rendered frame arrives.
func (c *Controller) OnFrame(fn func(*image.RGBA)) {
	c.mu.Lock()
	c.onFrame = fn
	c.mu.Unlock()
}

// OnEvent sets a callback invoked on browser lifecycle and navigation events.
func (c *Controller) OnEvent(fn func(Event)) {
	c.mu.Lock()
	c.onEvent = fn
	c.mu.Unlock()
}

// LoadURL navigates the browser to url.
func (c *Controller) LoadURL(url string) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	sess := c.session
	if sess == nil {
		c.pendingURL = url
		c.pendingHTML = ""
		c.pendingBase = ""
		c.hasPending = true
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	_, err := sess.LoadURL(url)
	return err
}

// LoadHTML loads caller-provided HTML with an optional baseURL.
func (c *Controller) LoadHTML(html, baseURL string) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	sess := c.session
	if sess == nil {
		c.pendingHTML = html
		c.pendingBase = baseURL
		c.pendingURL = ""
		c.hasPending = true
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	_, err := sess.LoadHTML(html, baseURL)
	return err
}

// Back navigates back in session history.
func (c *Controller) Back() error { return c.navigate(proto.NavigateBack) }

// Forward navigates forward in session history.
func (c *Controller) Forward() error { return c.navigate(proto.NavigateForward) }

// Reload reloads the current document.
func (c *Controller) Reload() error { return c.navigate(proto.NavigateReload) }

// Stop stops the current load.
func (c *Controller) Stop() error { return c.navigate(proto.NavigateStop) }

func (c *Controller) navigate(a proto.NavigateAction) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.Navigate(a)
}

// Resize updates the logical viewport dimensions and device scale factor.
func (c *Controller) Resize(width, height int, scale float32) error {
	if width <= 0 || height <= 0 {
		return nil
	}
	if scale <= 0 {
		scale = 1.0
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	w, h := uint32(width), uint32(height)
	if c.width == w && c.height == h && c.scale == scale {
		c.mu.Unlock()
		return nil
	}
	c.width = w
	c.height = h
	c.scale = scale
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	_, err := sess.Resize(w, h, scale)
	return err
}

// SendMouse forwards a logical-coordinate mouse event to the helper.
func (c *Controller) SendMouse(kind proto.MouseKind, button proto.MouseButton, x, y int, modifiers uint32, clicks int) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendMouse(proto.MouseEvent{
		Kind:       kind,
		Button:     button,
		X:          int32(x),
		Y:          int32(y),
		Modifiers:  modifiers,
		ClickCount: int32(clicks),
	})
}

// SendWheel forwards a logical-coordinate wheel event to the helper.
func (c *Controller) SendWheel(x, y, deltaX, deltaY int, modifiers uint32) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendWheel(proto.WheelEvent{
		X:         int32(x),
		Y:         int32(y),
		DeltaX:    int32(deltaX),
		DeltaY:    int32(deltaY),
		Modifiers: modifiers,
	})
}

// SendText forwards committed UTF-8 text to the helper.
func (c *Controller) SendText(text string) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendText(text)
}

// SendFocus updates browser focus state.
func (c *Controller) SendFocus(focused bool) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendFocus(focused)
}

// Title returns the latest document title.
func (c *Controller) Title() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.title
}

// URL returns the latest navigated URL.
func (c *Controller) URL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.url
}

// Loading returns the latest loading and history state.
func (c *Controller) Loading() LoadingState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loading
}

// Frame returns the most recent rendered RGBA frame, if any.
func (c *Controller) Frame() *image.RGBA {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.frame
}

// PID returns the helper process ID, or 0 if not running.
func (c *Controller) PID() int {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return 0
	}
	return sess.PID()
}

// Started reports whether the controller's helper session has been started.
func (c *Controller) Started() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session != nil
}

// Size returns the controller's last configured logical width and height.
func (c *Controller) Size() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return int(c.width), int(c.height)
}

// Close shuts down the helper session and terminates its browser processes.
func (c *Controller) Close() error {
	c.mu.Lock()
	c.closed = true
	sess := c.session
	c.session = nil
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.Close()
}
