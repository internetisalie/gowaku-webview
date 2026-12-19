package ipc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/internetisalie/gowaku-webview/internal/proto"
)

var (
	// ErrIncompatibleHelper is returned when the helper's protocol version does not match the host.
	ErrIncompatibleHelper = errors.New("incompatible webview helper protocol version")
	// ErrSessionClosed is returned when a command is sent to a closed session.
	ErrSessionClosed = errors.New("webview session closed")
)

// DefaultSHMSize is 32 MiB (two 16 MiB double-buffered slots, up to 2560x1600 BGRA).
const DefaultSHMSize uint32 = 32 * 1024 * 1024

// Stats reports transport throughput and frame coalescing counters.
type Stats struct {
	FramesReceived uint64
	FramesDropped  uint64
	PipeBytes      uint64
}

// Config configures a single helper session.
type Config struct {
	HelperPath       string
	HelperArgs       []string
	HelperEnv        []string
	Width            uint32
	Height           uint32
	Scale            float32
	CacheDir         string
	TransportMode    proto.TransportMode
	SHMSize          uint32
	AppOrigin        string
	AllowScripts     bool
	AllowExternalNet bool
	AllowLocalFiles  bool
	AllowPopups      bool
	AllowDownloads   bool
	AllowedOrigins   string
	ContentSizing    bool
	AllowMessaging   bool
	MaxMessageBytes  uint32
	MessagingOrigin  string
	Stderr           io.Writer
	OnFrame          func(img *image.RGBA, width, height int, scale float32)
	OnEvent          func(msg proto.HelperMessage)
	OnCrash          func(err error)
	OnResource       func(ctx context.Context, method, rawURL string) (status int, mimeType string, body []byte, err error)
}

// Session owns one native helper process, its two IPC pipes, and optional SHM region.
type Session struct {
	cmd       *exec.Cmd
	ctrlIn    io.WriteCloser
	ctrlOut   io.ReadCloser
	frameOut  *os.File
	tempCache string
	shm       *shmRegion

	writeMu sync.Mutex
	sizeGen atomic.Uint32
	navGen  atomic.Uint32
	closed  atomic.Bool
	closing atomic.Bool // true when Close() was requested by host

	framesReceived atomic.Uint64
	framesDropped  atomic.Uint64
	pipeBytes      atomic.Uint64

	// Bounded 1-slot frame coalescing buffer so slow UI never blocks CEF on_paint.
	frameMu      sync.Mutex
	pendingFrame *proto.Frame
	frameNotify  chan struct{}

	onFrame    func(img *image.RGBA, width, height int, scale float32)
	onEvent    func(msg proto.HelperMessage)
	onCrash    func(err error)
	onResource func(ctx context.Context, method, rawURL string) (int, string, []byte, error)

	reqMu     sync.Mutex
	navCtx    context.Context
	navCancel context.CancelFunc
	inFlight  map[uint64]context.CancelFunc

	cefVersion string
	done       chan struct{}
	waitOnce   sync.Once
	waitErr    error
	closeOnce  sync.Once
	closeErr   error
}

// ResolveHelperPath locates the native helper binary.
func ResolveHelperPath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if env := os.Getenv("GOWAKU_WEBVIEW_HELPER"); env != "" {
		return env, nil
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates := []string{
			filepath.Join(dir, "gowaku-webview-helper"),
			filepath.Join(dir, "GowakuWebViewHelper.app", "Contents", "MacOS", "GowakuWebViewHelper"),
			filepath.Join(dir, "..", "Frameworks", "GowakuWebViewHelper.app", "Contents", "MacOS", "GowakuWebViewHelper"),
		}
		for _, cand := range candidates {
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return cand, nil
			}
		}
	}
	if p, err := exec.LookPath("gowaku-webview-helper"); err == nil {
		return p, nil
	}
	return "", errors.New("gowaku-webview-helper not found (set HelperPath or GOWAKU_WEBVIEW_HELPER)")
}

// Start spawns a helper process, verifies the protocol handshake, and initializes the browser.
func Start(ctx context.Context, cfg Config) (*Session, error) {
	helperPath, err := ResolveHelperPath(cfg.HelperPath)
	if err != nil {
		return nil, err
	}
	width := cfg.Width
	if width == 0 {
		width = 640
	}
	height := cfg.Height
	if height == 0 {
		height = 480
	}
	scale := cfg.Scale
	if scale <= 0 {
		scale = 1.0
	}

	var shm *shmRegion
	var shmName string
	var shmSize uint32
	if cfg.TransportMode == proto.TransportSHMDirty {
		sz := cfg.SHMSize
		if sz == 0 {
			sz = DefaultSHMSize
		}
		shm, err = createSHM(sz)
		if err != nil {
			return nil, err
		}
		if shm != nil {
			shmName = shm.name
			shmSize = sz
		}
	}

	cacheDir := cfg.CacheDir
	var tempCache string
	if cacheDir == "" {
		dir, mkErr := os.MkdirTemp("", "gowaku-webview-cache-")
		if mkErr != nil {
			shm.Close()
			return nil, fmt.Errorf("create temp cache dir: %w", mkErr)
		}
		cacheDir = dir
		tempCache = dir
	}

	cleanupOnErr := func() {
		shm.Close()
		if tempCache != "" {
			_ = os.RemoveAll(tempCache)
		}
	}

	frameR, frameW, err := os.Pipe()
	if err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("create frame pipe: %w", err)
	}

	cmd := exec.Command(helperPath, cfg.HelperArgs...)
	if len(cfg.HelperEnv) > 0 {
		cmd.Env = append(os.Environ(), cfg.HelperEnv...)
	}
	if cfg.Stderr != nil {
		cmd.Stderr = cfg.Stderr
	} else {
		cmd.Stderr = os.Stderr
	}
	cmd.ExtraFiles = []*os.File{frameW} // fd 3 in child
	configureProcAttr(cmd)

	ctrlIn, err := cmd.StdinPipe()
	if err != nil {
		_ = frameR.Close()
		_ = frameW.Close()
		cleanupOnErr()
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	ctrlOut, err := cmd.StdoutPipe()
	if err != nil {
		_ = ctrlIn.Close()
		_ = frameR.Close()
		_ = frameW.Close()
		cleanupOnErr()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = ctrlIn.Close()
		_ = ctrlOut.Close()
		_ = frameR.Close()
		_ = frameW.Close()
		cleanupOnErr()
		return nil, fmt.Errorf("start helper %q: %w", helperPath, err)
	}
	_ = frameW.Close()

	navCtx, navCancel := context.WithCancel(context.Background())
	s := &Session{
		cmd:         cmd,
		ctrlIn:      ctrlIn,
		ctrlOut:     ctrlOut,
		frameOut:    frameR,
		tempCache:   tempCache,
		shm:         shm,
		frameNotify: make(chan struct{}, 1),
		onFrame:     cfg.OnFrame,
		onEvent:     cfg.OnEvent,
		onCrash:     cfg.OnCrash,
		onResource:  cfg.OnResource,
		navCtx:      navCtx,
		navCancel:   navCancel,
		inFlight:    make(map[uint64]context.CancelFunc),
		done:        make(chan struct{}),
	}
	s.sizeGen.Store(1)

	ctrlReader := bufio.NewReaderSize(ctrlOut, 64*1024)
	if err := s.handshake(ctx, ctrlReader, width, height, scale, cacheDir, cfg, shmName, shmSize); err != nil {
		_ = s.killAndWait()
		return nil, err
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		s.readControlLoop(ctrlReader)
	}()
	go func() {
		defer wg.Done()
		s.readFrameLoop()
	}()
	go func() {
		defer wg.Done()
		s.deliverFrameLoop()
	}()
	go func() {
		wg.Wait()
		close(s.done)
		// If the helper died unexpectedly (without host Close()), surface crash.
		if !s.closing.Load() {
			s.closed.Store(true)
			waitErr := s.waitCmd()
			s.shm.Close()
			if s.tempCache != "" {
				_ = os.RemoveAll(s.tempCache)
			}
			if s.onCrash != nil {
				if waitErr == nil {
					waitErr = errors.New("webview helper exited unexpectedly")
				}
				s.onCrash(waitErr)
			}
		}
	}()

	return s, nil
}

func (s *Session) waitCmd() error {
	s.waitOnce.Do(func() {
		s.waitErr = s.cmd.Wait()
	})
	return s.waitErr
}

func (s *Session) handshake(
	ctx context.Context,
	r io.Reader,
	width, height uint32,
	scale float32,
	cacheDir string,
	cfg Config,
	shmName string,
	shmSize uint32,
) error {
	type readRes struct {
		msg proto.HelperMessage
		err error
	}
	readOne := func() (proto.HelperMessage, error) {
		ch := make(chan readRes, 1)
		go func() {
			raw, err := proto.ReadControl(r)
			if err != nil {
				ch <- readRes{err: err}
				return
			}
			var m proto.HelperMessage
			if err := proto.UnmarshalHelper(raw, &m); err != nil {
				ch <- readRes{err: err}
				return
			}
			ch <- readRes{msg: m}
		}()
		select {
		case <-ctx.Done():
			return proto.HelperMessage{}, ctx.Err()
		case res := <-ch:
			return res.msg, res.err
		}
	}

	helloMsg, err := readOne()
	if err != nil {
		return fmt.Errorf("read helper hello: %w", err)
	}
	if helloMsg.Hello == nil {
		return fmt.Errorf("expected helper hello, got %+v", helloMsg)
	}
	if helloMsg.Hello.ProtocolVersion != proto.ProtocolVersion {
		return fmt.Errorf("%w: helper=%d host=%d", ErrIncompatibleHelper, helloMsg.Hello.ProtocolVersion, proto.ProtocolVersion)
	}
	s.cefVersion = helloMsg.Hello.CEFVersion

	initMsg := proto.HostMessage{
		Init: &proto.Init{
			ProtocolVersion:  proto.ProtocolVersion,
			SizeGen:          1,
			Width:            width,
			Height:           height,
			Scale:            scale,
			CacheDir:         cacheDir,
			TransportMode:    cfg.TransportMode,
			SHMName:          shmName,
			SHMSize:          shmSize,
			AppOrigin:        cfg.AppOrigin,
			AllowScripts:     cfg.AllowScripts,
			AllowExternalNet: cfg.AllowExternalNet,
			AllowLocalFiles:  cfg.AllowLocalFiles,
			AllowPopups:      cfg.AllowPopups,
			AllowDownloads:   cfg.AllowDownloads,
			AllowedOrigins:   cfg.AllowedOrigins,
			ContentSizing:    cfg.ContentSizing,
			AllowMessaging:   cfg.AllowMessaging,
			MaxMessageBytes:  cfg.MaxMessageBytes,
			MessagingOrigin:  cfg.MessagingOrigin,
		},
	}
	if err := s.send(&initMsg); err != nil {
		return fmt.Errorf("send init: %w", err)
	}

	for {
		readyMsg, err := readOne()
		if err != nil {
			return fmt.Errorf("read helper ready: %w", err)
		}
		if readyMsg.Fatal != nil {
			return fmt.Errorf("helper fatal (%d): %s", readyMsg.Fatal.Code, readyMsg.Fatal.Message)
		}
		if readyMsg.Ready != nil {
			return nil
		}
		if s.onEvent != nil {
			s.onEvent(readyMsg)
		}
	}
}

func (s *Session) CEFVersion() string { return s.cefVersion }

func (s *Session) PID() int {
	if s.cmd != nil && s.cmd.Process != nil {
		return s.cmd.Process.Pid
	}
	return 0
}

func (s *Session) Stats() Stats {
	return Stats{
		FramesReceived: s.framesReceived.Load(),
		FramesDropped:  s.framesDropped.Load(),
		PipeBytes:      s.pipeBytes.Load(),
	}
}

func (s *Session) send(msg *proto.HostMessage) error {
	if s.closed.Load() {
		return ErrSessionClosed
	}
	payload := proto.MarshalHost(nil, msg)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return ErrSessionClosed
	}
	return proto.WriteControl(s.ctrlIn, payload)
}

func (s *Session) resetNavContext() {
	s.reqMu.Lock()
	if s.navCancel != nil {
		s.navCancel()
	}
	for id, cancel := range s.inFlight {
		cancel()
		delete(s.inFlight, id)
	}
	s.navCtx, s.navCancel = context.WithCancel(context.Background())
	s.reqMu.Unlock()
}

func (s *Session) handleResourceRequest(req *proto.ResourceRequest) {
	if s.onResource == nil {
		_ = s.send(&proto.HostMessage{
			ResourceResponse: &proto.ResourceResponse{
				RequestID:  req.RequestID,
				StatusCode: 404,
				MIMEType:   "text/plain",
				Body:       []byte("no resource provider"),
			},
		})
		return
	}
	s.reqMu.Lock()
	parent := s.navCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	s.inFlight[req.RequestID] = cancel
	s.reqMu.Unlock()

	go func() {
		defer func() {
			cancel()
			s.reqMu.Lock()
			delete(s.inFlight, req.RequestID)
			s.reqMu.Unlock()
		}()
		status, mimeType, body, err := s.onResource(ctx, req.Method, req.URL)
		if err != nil || ctx.Err() != nil {
			if status == 0 {
				status = 499
			}
			_ = s.send(&proto.HostMessage{
				ResourceResponse: &proto.ResourceResponse{
					RequestID:  req.RequestID,
					StatusCode: int32(status),
					MIMEType:   "text/plain",
				},
			})
			return
		}
		if status == 0 {
			status = 200
		}
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		_ = s.send(&proto.HostMessage{
			ResourceResponse: &proto.ResourceResponse{
				RequestID:  req.RequestID,
				StatusCode: int32(status),
				MIMEType:   mimeType,
				Body:       body,
			},
		})
	}()
}

func (s *Session) handleResourceCancel(reqID uint64) {
	s.reqMu.Lock()
	cancel, ok := s.inFlight[reqID]
	delete(s.inFlight, reqID)
	s.reqMu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
}

func (s *Session) LoadURL(url string) (uint32, error) {
	s.resetNavContext()
	gen := s.navGen.Add(1)
	return gen, s.send(&proto.HostMessage{LoadURL: &proto.LoadURL{NavGen: gen, URL: url}})
}

func (s *Session) LoadHTML(html, baseURL string) (uint32, error) {
	s.resetNavContext()
	gen := s.navGen.Add(1)
	return gen, s.send(&proto.HostMessage{LoadHTML: &proto.LoadHTML{NavGen: gen, HTML: html, BaseURL: baseURL}})
}

func (s *Session) Navigate(action proto.NavigateAction) error {
	return s.send(&proto.HostMessage{Navigate: &proto.Navigate{Action: action}})
}

func (s *Session) Resize(width, height uint32, scale float32) (uint32, error) {
	if width == 0 || height == 0 {
		return s.sizeGen.Load(), nil
	}
	if scale <= 0 {
		scale = 1.0
	}
	gen := s.sizeGen.Add(1)
	return gen, s.send(&proto.HostMessage{Resize: &proto.Resize{SizeGen: gen, Width: width, Height: height, Scale: scale}})
}

func (s *Session) SendMouse(ev proto.MouseEvent) error {
	return s.send(&proto.HostMessage{Mouse: &ev})
}

func (s *Session) SendWheel(ev proto.WheelEvent) error {
	return s.send(&proto.HostMessage{Wheel: &ev})
}

func (s *Session) SendText(text string) error {
	return s.send(&proto.HostMessage{Text: &proto.TextEvent{Text: text}})
}

func (s *Session) SendKey(ev proto.KeyEvent) error {
	return s.send(&proto.HostMessage{Key: &ev})
}

func (s *Session) SendFocus(focused bool) error {
	return s.send(&proto.HostMessage{Focus: &proto.FocusEvent{Focused: focused}})
}

func (s *Session) SetHidden(hidden bool) error {
	return s.send(&proto.HostMessage{SetHidden: &proto.SetHidden{Hidden: hidden}})
}

func (s *Session) SendClipboard(action proto.ClipboardAction) error {
	return s.send(&proto.HostMessage{Clipboard: &proto.ClipboardEvent{Action: action}})
}

func (s *Session) SendIME(kind proto.IMEKind, text string) error {
	return s.send(&proto.HostMessage{IME: &proto.IMEEvent{Kind: kind, Text: text}})
}

func (s *Session) readControlLoop(r io.Reader) {
	for {
		raw, err := proto.ReadControl(r)
		if err != nil {
			return
		}
		var msg proto.HelperMessage
		if err := proto.UnmarshalHelper(raw, &msg); err != nil {
			return
		}
		if s.closed.Load() {
			return
		}
		if msg.ResourceRequest != nil {
			s.handleResourceRequest(msg.ResourceRequest)
			continue
		}
		if msg.ResourceCancel != nil {
			s.handleResourceCancel(msg.ResourceCancel.RequestID)
			continue
		}
		if s.onEvent != nil {
			s.onEvent(msg)
		}
		if msg.Closed != nil {
			return
		}
	}
}

func (s *Session) readFrameLoop() {
	defer close(s.frameNotify)
	r := bufio.NewReaderSize(s.frameOut, 256*1024)
	var prev *image.RGBA
	var shmData []byte
	if s.shm != nil {
		shmData = s.shm.data
	}
	for {
		f, err := proto.ReadFrameInto(r, prev, shmData)
		if err != nil {
			return
		}
		s.pipeBytes.Add(uint64(f.PipeBytes))
		if s.closed.Load() {
			return
		}
		prev = f.Image
		if f.SizeGen < s.sizeGen.Load() || f.NavGen < s.navGen.Load() {
			continue
		}
		s.framesReceived.Add(1)
		s.frameMu.Lock()
		if s.pendingFrame != nil {
			s.framesDropped.Add(1)
		}
		s.pendingFrame = f
		s.frameMu.Unlock()
		select {
		case s.frameNotify <- struct{}{}:
		default:
		}
	}
}

func (s *Session) deliverFrameLoop() {
	for range s.frameNotify {
		s.frameMu.Lock()
		f := s.pendingFrame
		s.pendingFrame = nil
		s.frameMu.Unlock()
		if f == nil || s.closed.Load() {
			continue
		}
		if s.onFrame != nil {
			s.onFrame(f.Image, f.Width, f.Height, f.Scale)
		}
	}
}

// Close gracefully shuts down the helper and ensures no subprocesses remain.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.resetNavContext()
		s.closing.Store(true)
		payload := proto.MarshalHost(nil, &proto.HostMessage{Close: &proto.Close{}})
		s.writeMu.Lock()
		_ = proto.WriteControl(s.ctrlIn, payload)
		s.closed.Store(true)
		_ = s.ctrlIn.Close()
		s.writeMu.Unlock()

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- s.waitCmd()
		}()

		select {
		case err := <-waitCh:
			s.closeErr = err
		case <-time.After(5 * time.Second):
			s.killProcessGroup()
			s.closeErr = <-waitCh
		}
		_ = s.ctrlOut.Close()
		_ = s.frameOut.Close()
		<-s.done
		s.shm.Close()
		if s.tempCache != "" {
			_ = os.RemoveAll(s.tempCache)
		}
	})
	return s.closeErr
}

func (s *Session) SendAppMessage(navGen uint32, origin, channel string, payload []byte) error {
	return s.send(&proto.HostMessage{
		AppMessage: &proto.HostAppMessage{
			NavGen:  navGen,
			Origin:  origin,
			Channel: channel,
			Payload: payload,
		},
	})
}

func (s *Session) killAndWait() error {
	s.closing.Store(true)
	s.closed.Store(true)
	_ = s.ctrlIn.Close()
	_ = s.ctrlOut.Close()
	_ = s.frameOut.Close()
	s.killProcessGroup()
	err := s.waitCmd()
	s.shm.Close()
	if s.tempCache != "" {
		_ = os.RemoveAll(s.tempCache)
	}
	return err
}

func (s *Session) killProcessGroup() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	pid := s.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	time.Sleep(100 * time.Millisecond)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
