package ipc

import (
	"context"
	"errors"
	"image"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/internetisalie/gowaku-webview/internal/proto"
)

// TestHelperProcess is invoked as a subprocess by unit tests to act as a mock helper.
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("GOWAKU_TEST_HELPER_MODE")
	if mode == "" {
		return
	}
	frameOut := os.NewFile(3, "frames")
	defer frameOut.Close()

	sendCtrl := func(msg proto.HelperMessage) {
		b := proto.MarshalHelper(nil, &msg)
		if err := proto.WriteControl(os.Stdout, b); err != nil {
			os.Exit(1)
		}
	}

	switch mode {
	case "bad-version":
		sendCtrl(proto.HelperMessage{Hello: &proto.Hello{ProtocolVersion: 99, CEFVersion: "mock"}})
		os.Exit(0)

	case "normal":
		sendCtrl(proto.HelperMessage{Hello: &proto.Hello{ProtocolVersion: proto.ProtocolVersion, CEFVersion: "mock-158"}})
		raw, err := proto.ReadControl(os.Stdin)
		if err != nil {
			os.Exit(2)
		}
		var initMsg proto.HostMessage
		if err := proto.UnmarshalHost(raw, &initMsg); err != nil || initMsg.Init == nil {
			os.Exit(3)
		}
		sendCtrl(proto.HelperMessage{Ready: &proto.Ready{}})

		curSizeGen := initMsg.Init.SizeGen
		curNavGen := uint32(0)
		curW := initMsg.Init.Width
		curH := initMsg.Init.Height
		curScale := initMsg.Init.Scale

		emitFrame := func(sg, ng, w, h uint32, scale float32, blue byte) {
			px := make([]byte, w*h*4)
			for i := 0; i < len(px); i += 4 {
				px[i] = blue
				px[i+1] = 10
				px[i+2] = 20
				px[i+3] = 255
			}
			_ = proto.WriteFrame(frameOut, sg, ng, w, h, scale, px)
		}

		for {
			raw, err := proto.ReadControl(os.Stdin)
			if err != nil {
				os.Exit(0)
			}
			var m proto.HostMessage
			if err := proto.UnmarshalHost(raw, &m); err != nil {
				os.Exit(4)
			}
			switch {
			case m.LoadURL != nil:
				// Emit one stale frame (previous nav_gen) and one fresh frame.
				emitFrame(curSizeGen, curNavGen, curW, curH, curScale, 1)
				curNavGen = m.LoadURL.NavGen
				sendCtrl(proto.HelperMessage{Navigated: &proto.NavigatedEvent{NavGen: curNavGen, URL: m.LoadURL.URL}})
				sendCtrl(proto.HelperMessage{Title: &proto.TitleEvent{Title: "Title:" + m.LoadURL.URL}})
				emitFrame(curSizeGen, curNavGen, curW, curH, curScale, 200)
			case m.Resize != nil:
				// Emit one stale frame (previous size_gen) and one fresh frame.
				emitFrame(curSizeGen, curNavGen, curW, curH, curScale, 2)
				curSizeGen = m.Resize.SizeGen
				curW = m.Resize.Width
				curH = m.Resize.Height
				curScale = m.Resize.Scale
				emitFrame(curSizeGen, curNavGen, curW, curH, curScale, 250)
			case m.Close != nil:
				sendCtrl(proto.HelperMessage{Closed: &proto.ClosedEvent{}})
				os.Exit(0)
			}
		}
	}
}

func TestRejectsIncompatibleHelperVersion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := Start(ctx, Config{
		HelperPath: os.Args[0],
		HelperArgs: []string{"-test.run=^TestHelperProcess$"},
		HelperEnv:  []string{"GOWAKU_TEST_HELPER_MODE=bad-version"},
	})
	if !errors.Is(err, ErrIncompatibleHelper) {
		t.Fatalf("expected ErrIncompatibleHelper, got %v", err)
	}
}

func TestStaleFrameRejectionAndIndependentSessions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu1 sync.Mutex
	var frames1 []*image.RGBA
	frameCh1 := make(chan *image.RGBA, 16)
	titleCh1 := make(chan string, 8)

	s1, err := Start(ctx, Config{
		HelperPath: os.Args[0],
		HelperArgs: []string{"-test.run=^TestHelperProcess$"},
		HelperEnv:  []string{"GOWAKU_TEST_HELPER_MODE=normal"},
		Width:      4,
		Height:     4,
		Scale:      1.0,
		OnFrame: func(img *image.RGBA, w, h int, scale float32) {
			mu1.Lock()
			frames1 = append(frames1, img)
			mu1.Unlock()
			frameCh1 <- img
		},
		OnEvent: func(msg proto.HelperMessage) {
			if msg.Title != nil {
				titleCh1 <- msg.Title.Title
			}
		},
	})
	if err != nil {
		t.Fatalf("Start s1: %v", err)
	}
	defer s1.Close()

	frameCh2 := make(chan *image.RGBA, 16)
	s2, err := Start(ctx, Config{
		HelperPath: os.Args[0],
		HelperArgs: []string{"-test.run=^TestHelperProcess$"},
		HelperEnv:  []string{"GOWAKU_TEST_HELPER_MODE=normal"},
		Width:      6,
		Height:     6,
		Scale:      2.0,
		OnFrame: func(img *image.RGBA, w, h int, scale float32) {
			frameCh2 <- img
		},
	})
	if err != nil {
		t.Fatalf("Start s2: %v", err)
	}
	defer s2.Close()

	if _, err := s1.LoadURL("https://one.example/"); err != nil {
		t.Fatalf("s1 LoadURL: %v", err)
	}
	select {
	case title := <-titleCh1:
		if title != "Title:https://one.example/" {
			t.Fatalf("unexpected title %q", title)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for s1 title")
	}
	select {
	case img := <-frameCh1:
		// BGRA blue=200 -> RGBA B channel (index 2) must be 200; stale blue=1 must have been dropped.
		if img.Pix[2] != 200 {
			t.Fatalf("received stale frame: B=%d want 200", img.Pix[2])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for s1 frame")
	}

	if _, err := s1.Resize(8, 8, 1.5); err != nil {
		t.Fatalf("s1 Resize: %v", err)
	}
	select {
	case img := <-frameCh1:
		if img.Rect.Dx() != 8 || img.Pix[2] != 250 {
			t.Fatalf("received stale resize frame: rect=%v B=%d", img.Rect, img.Pix[2])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for s1 resize frame")
	}

	// Close s1 and verify s2 still works independently.
	if err := s1.Close(); err != nil {
		t.Fatalf("s1 Close: %v", err)
	}
	if _, err := s2.LoadURL("https://two.example/"); err != nil {
		t.Fatalf("s2 LoadURL after s1 close: %v", err)
	}
	select {
	case img := <-frameCh2:
		if img.Rect.Dx() != 6 || img.Pix[2] != 200 {
			t.Fatalf("unexpected s2 frame: rect=%v B=%d", img.Rect, img.Pix[2])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for s2 frame")
	}
}
