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

// Config configures a single helper session.
type Config struct {
	HelperPath string
	HelperArgs []string
	HelperEnv  []string
	Width      uint32
	Height     uint32
	Scale      float32
	CacheDir   string
	Stderr     io.Writer
	OnFrame    func(img *image.RGBA, width, height int, scale float32)
	OnEvent    func(msg proto.HelperMessage)
}

// Session owns one native helper process and its two IPC pipes.
type Session struct {
	cmd       *exec.Cmd
	ctrlIn    io.WriteCloser
	ctrlOut   io.ReadCloser
	frameOut  *os.File
	tempCache string

	writeMu sync.Mutex
	sizeGen atomic.Uint32
	navGen  atomic.Uint32
	closed  atomic.Bool

	onFrame func(img *image.RGBA, width, height int, scale float32)
	onEvent func(msg proto.HelperMessage)

	cefVersion string
	done       chan struct{}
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

	cacheDir := cfg.CacheDir
	var tempCache string
	if cacheDir == "" {
		dir, mkErr := os.MkdirTemp("", "gowaku-webview-cache-")
		if mkErr != nil {
			return nil, fmt.Errorf("create temp cache dir: %w", mkErr)
		}
		cacheDir = dir
		tempCache = dir
	}

	frameR, frameW, err := os.Pipe()
	if err != nil {
		if tempCache != "" {
			_ = os.RemoveAll(tempCache)
		}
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
		if tempCache != "" {
			_ = os.RemoveAll(tempCache)
		}
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	ctrlOut, err := cmd.StdoutPipe()
	if err != nil {
		_ = ctrlIn.Close()
		_ = frameR.Close()
		_ = frameW.Close()
		if tempCache != "" {
			_ = os.RemoveAll(tempCache)
		}
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = ctrlIn.Close()
		_ = ctrlOut.Close()
		_ = frameR.Close()
		_ = frameW.Close()
		if tempCache != "" {
			_ = os.RemoveAll(tempCache)
		}
		return nil, fmt.Errorf("start helper %q: %w", helperPath, err)
	}
	// Parent closes its copy of the child's write end so EOF arrives if child exits.
	_ = frameW.Close()

	s := &Session{
		cmd:       cmd,
		ctrlIn:    ctrlIn,
		ctrlOut:   ctrlOut,
		frameOut:  frameR,
		tempCache: tempCache,
		onFrame:   cfg.OnFrame,
		onEvent:   cfg.OnEvent,
		done:      make(chan struct{}),
	}
	s.sizeGen.Store(1)

	ctrlReader := bufio.NewReaderSize(ctrlOut, 64*1024)
	if err := s.handshake(ctx, ctrlReader, width, height, scale, cacheDir); err != nil {
		_ = s.killAndWait()
		return nil, err
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.readControlLoop(ctrlReader)
	}()
	go func() {
		defer wg.Done()
		s.readFrameLoop()
	}()
	go func() {
		wg.Wait()
		close(s.done)
	}()

	return s, nil
}

func (s *Session) handshake(ctx context.Context, r io.Reader, width, height uint32, scale float32, cacheDir string) error {
	// Read Hello with context deadline enforcement.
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

	// Send Init.
	initMsg := proto.HostMessage{
		Init: &proto.Init{
			ProtocolVersion: proto.ProtocolVersion,
			SizeGen:         1,
			Width:           width,
			Height:          height,
			Scale:           scale,
			CacheDir:        cacheDir,
		},
	}
	if err := s.send(&initMsg); err != nil {
		return fmt.Errorf("send init: %w", err)
	}

	// Wait for Ready (or Fatal), tolerating early lifecycle events emitted during browser creation.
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

// CEFVersion returns the CEF version reported by the helper during handshake.
func (s *Session) CEFVersion() string { return s.cefVersion }

// PID returns the helper process ID.
func (s *Session) PID() int {
	if s.cmd != nil && s.cmd.Process != nil {
		return s.cmd.Process.Pid
	}
	return 0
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

func (s *Session) LoadURL(url string) (uint32, error) {
	gen := s.navGen.Add(1)
	return gen, s.send(&proto.HostMessage{LoadURL: &proto.LoadURL{NavGen: gen, URL: url}})
}

func (s *Session) LoadHTML(html, baseURL string) (uint32, error) {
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
		if s.onEvent != nil {
			s.onEvent(msg)
		}
		if msg.Closed != nil {
			return
		}
	}
}

func (s *Session) readFrameLoop() {
	r := bufio.NewReaderSize(s.frameOut, 256*1024)
	for {
		f, err := proto.ReadFrame(r)
		if err != nil {
			return
		}
		// Discard stale frames after resize, navigation, or disposal.
		if s.closed.Load() {
			return
		}
		if f.SizeGen < s.sizeGen.Load() || f.NavGen < s.navGen.Load() {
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
		// Send Close before marking closed so the helper shuts down CEF cleanly.
		payload := proto.MarshalHost(nil, &proto.HostMessage{Close: &proto.Close{}})
		s.writeMu.Lock()
		_ = proto.WriteControl(s.ctrlIn, payload)
		s.closed.Store(true)
		_ = s.ctrlIn.Close()
		s.writeMu.Unlock()

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- s.cmd.Wait()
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
		if s.tempCache != "" {
			_ = os.RemoveAll(s.tempCache)
		}
	})
	return s.closeErr
}

func (s *Session) killAndWait() error {
	s.closed.Store(true)
	_ = s.ctrlIn.Close()
	_ = s.ctrlOut.Close()
	_ = s.frameOut.Close()
	s.killProcessGroup()
	err := s.cmd.Wait()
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
	// Kill entire process group (helper + CEF renderer/GPU/utility children).
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	time.Sleep(100 * time.Millisecond)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
