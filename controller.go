package webview

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/internetisalie/gowaku-webview/internal/ipc"
	"github.com/internetisalie/gowaku-webview/internal/proto"
	wvruntime "github.com/internetisalie/gowaku-webview/runtime"
)

// ErrIncompatibleHelper indicates the native helper binary uses a different IPC protocol version.
var ErrIncompatibleHelper = ipc.ErrIncompatibleHelper

// TransportMode selects how rendered frames travel from helper to host.
type TransportMode = proto.TransportMode

const (
	TransportPipeFull  = proto.TransportPipeFull
	TransportPipeDirty = proto.TransportPipeDirty
	TransportSHMDirty  = proto.TransportSHMDirty
)

// CursorType identifies the cursor shape requested by the page.
type CursorType = proto.CursorType

const (
	CursorPointer    = proto.CursorPointer
	CursorHand       = proto.CursorHand
	CursorIBeam      = proto.CursorIBeam
	CursorCross      = proto.CursorCross
	CursorMove       = proto.CursorMove
	CursorEWResize   = proto.CursorEWResize
	CursorNSResize   = proto.CursorNSResize
	CursorNotAllowed = proto.CursorNotAllowed
	CursorWait       = proto.CursorWait
)

// Stats reports transport throughput and frame coalescing counters.
type Stats = ipc.Stats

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
	EventCursor
	EventCrashed
	EventContentSize
)

// Event is emitted by a Controller when the browser reports state changes.
type Event struct {
	Kind        EventKind
	Title       string
	URL         string
	Loading     LoadingState
	LoadError   LoadError
	Cursor      CursorType
	ContentSize ContentMetrics
	FatalCode   int
	FatalMsg    string
	CrashErr    error
}

// Option configures a Controller.
type Option func(*controllerConfig)

type controllerConfig struct {
	helperPath    string
	runtimeMgr    *wvruntime.Manager
	cacheDir      string
	scale         float32
	transport     TransportMode
	policy        Policy
	resources     ResourceProvider
	contentSizing bool
	maxHeight     int
	minHeight     int
	messagingOn   bool
	messagingCfg  MessagingConfig
	stderr        io.Writer
}

// WithHelperPath sets an explicit path to the native gowaku-webview-helper binary.
func WithHelperPath(path string) Option {
	return func(c *controllerConfig) { c.helperPath = path }
}

// WithRuntimeManager configures automatic helper discovery via a runtime.Manager
// (dev path -> application bundle -> versioned runtime cache).
func WithRuntimeManager(m *wvruntime.Manager) Option {
	return func(c *controllerConfig) { c.runtimeMgr = m }
}

// WithCacheDir sets the CEF cache directory for this session. Empty uses an ephemeral temp directory.
func WithCacheDir(dir string) Option {
	return func(c *controllerConfig) { c.cacheDir = dir }
}

// WithScale sets the initial device scale factor (default 1.0).
func WithScale(scale float32) Option {
	return func(c *controllerConfig) { c.scale = scale }
}

// WithTransport selects the frame delivery transport (PipeFull, PipeDirty, or SHMDirty).
func WithTransport(mode TransportMode) Option {
	return func(c *controllerConfig) { c.transport = mode }
}

// WithPolicy sets the browser execution and network isolation policy.
func WithPolicy(p Policy) Option {
	return func(c *controllerConfig) { c.policy = p }
}

// WithResources attaches a scoped Go ResourceProvider served on an isolated ephemeral origin.
func WithResources(p ResourceProvider) Option {
	return func(c *controllerConfig) { c.resources = p }
}

// WithContentSizing enables intrinsic content-height measurement over the dedicated internal
// sizing channel, capping the viewport height at maxHeight (0 = uncapped).
func WithContentSizing(maxHeight int) Option {
	return func(c *controllerConfig) {
		c.contentSizing = true
		c.maxHeight = maxHeight
	}
}

// WithMinHeight sets the minimum logical height in pixels when content sizing is enabled.
func WithMinHeight(minHeight int) Option {
	return func(c *controllerConfig) { c.minHeight = minHeight }
}

// WithMessaging opts in to structured asynchronous JS <-> Go messaging for the authorized origin.
// Independent of internal content-sizing messages; disabled by default.
func WithMessaging(cfg MessagingConfig) Option {
	return func(c *controllerConfig) {
		c.messagingOn = true
		c.messagingCfg = cfg
	}
}

// WithStderr redirects helper stderr diagnostics.
func WithStderr(w io.Writer) Option {
	return func(c *controllerConfig) { c.stderr = w }
}

// Controller manages one independent WebView browser session.
type Controller struct {
	cfg    controllerConfig
	origin string

	mu             sync.Mutex
	session        *ipc.Session
	closed         bool
	crashed        bool
	hidden         bool
	width          uint32
	height         uint32
	scale          float32
	lastURL        string
	lastHTML       string
	lastBase       string
	hasContent     bool
	title          string
	url            string
	cursor         CursorType
	loading        LoadingState
	contentMetrics ContentMetrics
	effectiveH     int
	loopGuard      resizeLoopGuard
	msgOrigin      string
	msgMaxBytes    int
	authDocGen     uint32
	authLocked     bool
	msgNavCtx      context.Context
	msgNavCancel   context.CancelFunc
	msgHandlers    map[string]MessageHandler
	msgQueue       []msgDelivery
	msgDraining    bool
	frame          *image.RGBA
	frameScale     float32
	onFrame        func(*image.RGBA)
	onEvent        func(Event)
	onContentSize  func(ContentMetrics, int)
}

// NewController creates a new independent WebView controller.
func NewController(opts ...Option) *Controller {
	cfg := controllerConfig{scale: 1.0}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	var origin string
	if cfg.resources != nil {
		origin = newEphemeralOrigin()
	}
	msgOrigin := cfg.messagingCfg.Origin
	if msgOrigin == "" {
		msgOrigin = origin
	}
	msgMax := cfg.messagingCfg.MaxBytes
	if msgMax <= 0 {
		msgMax = DefaultMaxMessageBytes
	}
	return &Controller{
		cfg:         cfg,
		origin:      origin,
		scale:       cfg.scale,
		msgOrigin:   msgOrigin,
		msgMaxBytes: msgMax,
		msgHandlers: map[string]MessageHandler{},
	}
}

// Origin returns the isolated ephemeral origin assigned to this controller's ResourceProvider,
// or empty string if no ResourceProvider was configured.
func (c *Controller) Origin() string { return c.origin }

// LoadResource loads a relative path from this controller's ResourceProvider on its ephemeral origin.
func (c *Controller) LoadResource(relPath string) error {
	if c.origin == "" {
		return c.LoadURL(relPath)
	}
	return c.LoadURL(c.origin + "/" + strings.TrimPrefix(relPath, "/"))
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
	c.crashed = false
	helperPath := c.cfg.helperPath
	mgr := c.cfg.runtimeMgr
	if helperPath == "" && mgr != nil {
		p, _, err := mgr.Resolve()
		if err != nil {
			c.mu.Unlock()
			return err
		}
		helperPath = p
	}
	cfg := ipc.Config{
		HelperPath:       helperPath,
		Width:            c.width,
		Height:           c.height,
		Scale:            c.scale,
		CacheDir:         c.cfg.cacheDir,
		TransportMode:    c.cfg.transport,
		AppOrigin:        c.origin,
		AllowScripts:     c.cfg.policy.AllowScripts,
		AllowExternalNet: c.cfg.policy.AllowExternalNet,
		AllowLocalFiles:  c.cfg.policy.AllowLocalFiles,
		AllowPopups:      c.cfg.policy.AllowPopups,
		AllowDownloads:   c.cfg.policy.AllowDownloads,
		AllowedOrigins:   strings.Join(c.cfg.policy.AllowedOrigins, "\n"),
		ContentSizing:    c.cfg.contentSizing,
		AllowMessaging:   c.cfg.messagingOn && c.msgOrigin != "",
		MaxMessageBytes:  uint32(c.msgMaxBytes),
		MessagingOrigin:  c.msgOrigin,
		Stderr:           c.cfg.stderr,
		OnFrame:          c.handleFrame,
		OnEvent:          c.handleEvent,
		OnCrash:          c.handleCrash,
		OnResource:       c.handleResource,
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
	hasContent := c.hasContent
	pURL := c.lastURL
	pHTML := c.lastHTML
	pBase := c.lastBase
	hidden := c.hidden
	c.mu.Unlock()

	if hidden {
		_ = sess.SetHidden(true)
	}
	if hasContent {
		if pHTML != "" {
			_, _ = sess.LoadHTML(pHTML, pBase)
		} else if pURL != "" {
			_, _ = sess.LoadURL(pURL)
		}
	}
	return nil
}

// Recover restarts the helper process after an unexpected crash using the last size, scale, and URL/HTML.
func (c *Controller) Recover(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	old := c.session
	c.session = nil
	c.crashed = false
	w, h, sc := int(c.width), int(c.height), c.scale
	c.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return c.Start(ctx, w, h, sc)
}

func (c *Controller) handleResource(ctx context.Context, method, rawURL string) (int, string, []byte, error) {
	if c.cfg.resources == nil || c.origin == "" {
		return 404, "text/plain", []byte("not found"), nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return 400, "text/plain", []byte("bad request"), nil
	}
	reqOrigin := u.Scheme + "://" + u.Host
	if reqOrigin != c.origin {
		return 403, "text/plain", []byte("forbidden origin"), nil
	}
	res, err := c.cfg.resources.Fetch(ctx, u.Path)
	if err != nil {
		return 500, "text/plain", nil, err
	}
	if res == nil {
		return 404, "text/plain", []byte("not found"), nil
	}
	return res.StatusCode, res.MIMEType, res.Body, nil
}

func (c *Controller) handleFrame(img *image.RGBA, w, h int, scale float32) {
	c.mu.Lock()
	c.frame = img
	c.frameScale = scale
	fn := c.onFrame
	c.mu.Unlock()
	if fn != nil {
		fn(img)
	}
}

func (c *Controller) handleCrash(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.session = nil
	c.crashed = true
	fn := c.onEvent
	c.mu.Unlock()
	if fn != nil {
		fn(Event{Kind: EventCrashed, CrashErr: err})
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
		if c.cfg.messagingOn && msg.Navigated.URL != "about:blank" {
			if c.msgNavCancel != nil {
				c.msgNavCancel()
				c.msgNavCancel = nil
				c.msgNavCtx = nil
			}
			navOrigin := normalizeOrigin(msg.Navigated.URL)
			if !c.authLocked && c.msgOrigin != "" && navOrigin == c.msgOrigin && msg.Navigated.NavGen != 0 {
				c.authDocGen = msg.Navigated.NavGen
				c.authLocked = true
				c.msgNavCtx, c.msgNavCancel = context.WithCancel(context.Background())
			} else {
				// Any subsequent navigation in the same view invalidates the previous document's authorization.
				c.authDocGen = 0
			}
		}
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
	case msg.Cursor != nil:
		c.cursor = msg.Cursor.Cursor
		ev = Event{Kind: EventCursor, Cursor: msg.Cursor.Cursor}
	case msg.ContentSize != nil:
		m := ContentMetrics{
			ContentHeight: int(msg.ContentSize.ContentHeight),
			ScrollHeight:  int(msg.ContentSize.ScrollHeight),
			ClientHeight:  int(msg.ContentSize.ClientHeight),
			ScrollTop:     int(msg.ContentSize.ScrollTop),
			Width:         int(msg.ContentSize.Width),
		}
		c.contentMetrics = m
		ev = Event{Kind: EventContentSize, ContentSize: m}
		if c.cfg.contentSizing {
			targetH := ClampContentHeight(m.ContentHeight, c.cfg.minHeight, c.cfg.maxHeight)
			effChanged := targetH != c.effectiveH
			if effChanged && c.loopGuard.Allow(int(c.width), targetH, time.Now()) {
				c.effectiveH = targetH
				w := int(c.width)
				sc := c.scale
				sess := c.session
				onCS := c.onContentSize
				fn := c.onEvent
				c.mu.Unlock()
				if sess != nil && w > 0 && targetH > 0 {
					c.mu.Lock()
					c.height = uint32(targetH)
					c.mu.Unlock()
					_, _ = sess.Resize(uint32(w), uint32(targetH), sc)
				}
				if onCS != nil {
					onCS(m, targetH)
				}
				if fn != nil {
					fn(ev)
				}
				return
			}
			onCS := c.onContentSize
			effH := c.effectiveH
			fn := c.onEvent
			c.mu.Unlock()
			if onCS != nil {
				onCS(m, effH)
			}
			if fn != nil {
				fn(ev)
			}
			return
		}
	case msg.AppMessage != nil:
		am := msg.AppMessage
		if c.cfg.messagingOn &&
			c.msgOrigin != "" &&
			c.authDocGen != 0 &&
			am.NavGen == c.authDocGen &&
			am.Origin == c.msgOrigin &&
			len(am.Payload) <= c.msgMaxBytes {
			handler := c.msgHandlers[am.Channel]
			navCtx := c.msgNavCtx
			if handler != nil && navCtx != nil {
				c.enqueueMessage(msgDelivery{
					ctx:     navCtx,
					handler: handler,
					msg: Message{
						Channel: am.Channel,
						Origin:  am.Origin,
						DocGen:  am.NavGen,
						Payload: append(json.RawMessage(nil), am.Payload...),
					},
				})
			}
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		return
	}
	fn := c.onEvent
	c.mu.Unlock()
	if ev.Kind != 0 && fn != nil {
		fn(ev)
	}
}

func (c *Controller) OnFrame(fn func(*image.RGBA)) {
	c.mu.Lock()
	c.onFrame = fn
	c.mu.Unlock()
}

func (c *Controller) OnEvent(fn func(Event)) {
	c.mu.Lock()
	c.onEvent = fn
	c.mu.Unlock()
}

func (c *Controller) LoadURL(url string) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	c.lastURL = url
	c.lastHTML = ""
	c.lastBase = ""
	c.hasContent = true
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	_, err := sess.LoadURL(url)
	return err
}

func (c *Controller) LoadHTML(html, baseURL string) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	c.lastHTML = html
	c.lastBase = baseURL
	c.lastURL = ""
	c.hasContent = true
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	_, err := sess.LoadHTML(html, baseURL)
	return err
}

func (c *Controller) Back() error    { return c.navigate(proto.NavigateBack) }
func (c *Controller) Forward() error { return c.navigate(proto.NavigateForward) }
func (c *Controller) Reload() error  { return c.navigate(proto.NavigateReload) }
func (c *Controller) Stop() error    { return c.navigate(proto.NavigateStop) }

func (c *Controller) navigate(a proto.NavigateAction) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.Navigate(a)
}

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

// SetHidden pauses (hidden=true) or resumes (hidden=false) browser painting and timers.
func (c *Controller) SetHidden(hidden bool) error {
	c.mu.Lock()
	c.hidden = hidden
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SetHidden(hidden)
}

func (c *Controller) Copy() error      { return c.clipboard(proto.ClipboardCopy) }
func (c *Controller) Cut() error       { return c.clipboard(proto.ClipboardCut) }
func (c *Controller) Paste() error     { return c.clipboard(proto.ClipboardPaste) }
func (c *Controller) SelectAll() error { return c.clipboard(proto.ClipboardSelectAll) }

func (c *Controller) clipboard(a proto.ClipboardAction) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendClipboard(a)
}

func (c *Controller) IMESetComposition(text string) error {
	return c.ime(proto.IMESetComposition, text)
}
func (c *Controller) IMECommit(text string) error { return c.ime(proto.IMECommit, text) }
func (c *Controller) IMECancel() error            { return c.ime(proto.IMECancel, "") }

func (c *Controller) ime(k proto.IMEKind, text string) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendIME(k, text)
}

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

func (c *Controller) SendText(text string) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendText(text)
}

func (c *Controller) SendKey(kind proto.KeyKind, keyCode int, modifiers uint32) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendKey(proto.KeyEvent{
		Kind:      kind,
		KeyCode:   int32(keyCode),
		Modifiers: modifiers,
	})
}

func (c *Controller) SendFocus(focused bool) error {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.SendFocus(focused)
}

func (c *Controller) Title() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.title
}

func (c *Controller) URL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.url
}

func (c *Controller) Cursor() CursorType {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cursor
}

func (c *Controller) Loading() LoadingState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loading
}

func (c *Controller) Frame() *image.RGBA {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.frame
}

func (c *Controller) FrameScale() float32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frameScale <= 0 {
		return 1.0
	}
	return c.frameScale
}

func (c *Controller) Stats() Stats {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return Stats{}
	}
	return sess.Stats()
}

func (c *Controller) PID() int {
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	if sess == nil {
		return 0
	}
	return sess.PID()
}

func (c *Controller) Started() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session != nil
}

func (c *Controller) Crashed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.crashed
}

// ContentSizing reports whether intrinsic content-height measurement is enabled.
func (c *Controller) ContentSizing() bool {
	return c.cfg.contentSizing
}

// ContentMetrics returns the latest measured document height and scroll state.
func (c *Controller) ContentMetrics() ContentMetrics {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.contentMetrics
}

// EffectiveHeight returns the current clamped logical height for ContentHeight mode,
// or the viewport height if no measurement has arrived yet.
func (c *Controller) EffectiveHeight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.effectiveH > 0 {
		return c.effectiveH
	}
	return int(c.height)
}

// MaxHeight returns the cap of content sizing, 0 for none.
func (c *Controller) MaxHeight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.maxHeight
}

// SetMaxHeight changes the cap of content sizing, 0 for none. The viewport takes the height of
// the latest measurement under the new cap at once, as when a view is expanded, without waiting
// for the page to report again. It does nothing without content sizing.
func (c *Controller) SetMaxHeight(maxHeight int) error {
	maxHeight = max(maxHeight, 0)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ipc.ErrSessionClosed
	}
	if !c.cfg.contentSizing || c.cfg.maxHeight == maxHeight {
		c.mu.Unlock()
		return nil
	}
	c.cfg.maxHeight = maxHeight
	m := c.contentMetrics
	if m.ContentHeight <= 0 {
		c.mu.Unlock()
		return nil
	}
	targetH := ClampContentHeight(m.ContentHeight, c.cfg.minHeight, maxHeight)
	if targetH == c.effectiveH {
		c.mu.Unlock()
		return nil
	}
	// A new cap is not a resize loop: the guard starts again from it.
	c.loopGuard.Reset()
	c.loopGuard.Allow(int(c.width), targetH, time.Now())
	c.effectiveH = targetH
	c.height = uint32(targetH)
	w, sc, sess, onCS := int(c.width), c.scale, c.session, c.onContentSize
	c.mu.Unlock()
	var err error
	if sess != nil && w > 0 {
		_, err = sess.Resize(uint32(w), uint32(targetH), sc)
	}
	if onCS != nil {
		onCS(m, targetH)
	}
	return err
}

// CanConsumeScroll reports whether a capped ContentHeight view should consume a
// vertical wheel delta instead of passing it to the outer native scroll container.
func (c *Controller) CanConsumeScroll(deltaY float32) bool {
	c.mu.Lock()
	m := c.contentMetrics
	cs := c.cfg.contentSizing
	c.mu.Unlock()
	if !cs {
		return true
	}
	return CanConsumeVerticalScroll(m, deltaY)
}

func (c *Controller) setOnContentSize(fn func(ContentMetrics, int)) {
	c.mu.Lock()
	c.onContentSize = fn
	c.mu.Unlock()
}

// msgDelivery is one incoming message waiting for its handler.
type msgDelivery struct {
	ctx     context.Context
	handler MessageHandler
	msg     Message
}

// enqueueMessage queues d for delivery and starts the drain goroutine when none is running.
// The caller holds c.mu. The queue is unbounded, so the control reader never waits on a handler.
func (c *Controller) enqueueMessage(d msgDelivery) {
	c.msgQueue = append(c.msgQueue, d)
	if !c.msgDraining {
		c.msgDraining = true
		go c.drainMessages()
	}
}

// drainMessages calls handlers one at a time in arrival order, and exits when the queue is empty.
func (c *Controller) drainMessages() {
	for {
		c.mu.Lock()
		if len(c.msgQueue) == 0 {
			c.msgQueue = nil
			c.msgDraining = false
			c.mu.Unlock()
			return
		}
		d := c.msgQueue[0]
		c.msgQueue[0] = msgDelivery{}
		c.msgQueue = c.msgQueue[1:]
		c.mu.Unlock()
		d.handler(d.ctx, d.msg)
	}
}

// HandleMessage registers an explicit asynchronous handler for incoming messages on channel.
// Messages reach their handlers in the order the page posted them, one handler call at a time,
// on a goroutine other than the caller's. A handler that blocks holds back the messages after it
// until it returns or its context is canceled. Passing nil removes the handler.
func (c *Controller) HandleMessage(channel string, fn MessageHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fn == nil {
		delete(c.msgHandlers, channel)
		return
	}
	c.msgHandlers[channel] = fn
}

// AuthorizeNextDocument allows the next navigated document matching the configured messaging
// origin to bind messaging authorization (canceling any in-flight handlers from prior documents).
func (c *Controller) AuthorizeNextDocument() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.msgNavCancel != nil {
		c.msgNavCancel()
		c.msgNavCancel = nil
		c.msgNavCtx = nil
	}
	c.authDocGen = 0
	c.authLocked = false
}

// PostMessage sends a structured JSON message from Go to the currently authorized document.
func (c *Controller) PostMessage(channel string, data any) error {
	if err := validateChannel(channel); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("webview: marshal message: %w", err)
	}
	c.mu.Lock()
	enabled := c.cfg.messagingOn
	maxBytes := c.msgMaxBytes
	authGen := c.authDocGen
	authOrigin := c.msgOrigin
	sess := c.session
	c.mu.Unlock()

	if !enabled || authOrigin == "" {
		return ErrMessagingDisabled
	}
	if len(raw) > maxBytes {
		return fmt.Errorf("%w: %d > %d", ErrMessageTooLarge, len(raw), maxBytes)
	}
	if authGen == 0 || sess == nil {
		return ErrUnauthorizedMessage
	}
	return sess.SendAppMessage(authGen, authOrigin, channel, raw)
}

func (c *Controller) Size() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return int(c.width), int(c.height)
}

func (c *Controller) Close() error {
	c.mu.Lock()
	c.closed = true
	sess := c.session
	c.session = nil
	cancel := c.msgNavCancel
	c.msgNavCancel = nil
	c.msgNavCtx = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if sess == nil {
		return nil
	}
	return sess.Close()
}
