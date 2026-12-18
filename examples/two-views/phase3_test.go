//go:build (linux && amd64 && integration) || (darwin && arm64 && integration)

package main

import (
	"context"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	webview "github.com/internetisalie/gowaku-webview"
	"github.com/internetisalie/gowaku-webview/internal/proto"
)

func resolveTestHelper(t *testing.T) string {
	t.Helper()
	helper := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helper == "" {
		helper = filepath.Join("..", "..", "bin", "cef-runtime", "gowaku-webview-helper")
	}
	if _, err := os.Stat(helper); err != nil {
		t.Fatalf("helper binary missing at %s: %v", helper, err)
	}
	return helper
}

func waitUntil(t *testing.T, desc string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}

func TestPhase3InputAndLifecycle(t *testing.T) {
	helper := resolveTestHelper(t)
	ctrl := webview.NewController(
		webview.WithHelperPath(helper),
		webview.WithTransport(webview.TransportSHMDirty),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
	)
	defer ctrl.Close()

	var cursorsMu sync.Mutex
	var cursors []webview.CursorType
	ctrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventCursor {
			cursorsMu.Lock()
			cursors = append(cursors, ev.Cursor)
			cursorsMu.Unlock()
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := ctrl.Start(ctx, 640, 480, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}

	html := `<!doctype html><html><head><title>READY</title></head>
<body style="margin:0;padding:0;font-family:sans-serif">
<a id="lnk" href="#go" style="position:fixed;left:10px;top:10px;width:140px;height:40px;display:block;background:#357;color:#fff">Link</a>
<input id="inp" type="text" style="position:fixed;left:10px;top:70px;width:300px;height:40px;font-size:18px" />
<div id="anim" style="position:fixed;left:10px;top:130px;width:100px;height:40px;background:#222"></div>
<script>
const inp = document.getElementById('inp');
let lastComp = '';
inp.addEventListener('compositionupdate', (e) => { lastComp = e.data; document.title = 'VAL:' + inp.value + '|COMP:' + lastComp; });
inp.addEventListener('input', () => { document.title = 'VAL:' + inp.value + '|COMP:' + lastComp; });
let tick = 0;
function loop() {
  tick++;
  document.getElementById('anim').style.background = (tick % 2 === 0) ? '#345' : '#567';
  requestAnimationFrame(loop);
}
requestAnimationFrame(loop);
</script>
</body></html>`
	if err := ctrl.LoadHTML(html, ""); err != nil {
		t.Fatalf("LoadHTML: %v", err)
	}
	waitUntil(t, "page ready", 15*time.Second, func() bool {
		return ctrl.Title() == "READY" && ctrl.Frame() != nil
	})

	// 1. Cursor changes: move over link (HAND) and input (IBEAM).
	_ = ctrl.SendMouse(proto.MouseMove, proto.MouseButtonLeft, 50, 25, 0, 0)
	waitUntil(t, "HAND cursor on link", 5*time.Second, func() bool {
		return ctrl.Cursor() == webview.CursorHand
	})
	_ = ctrl.SendMouse(proto.MouseMove, proto.MouseButtonLeft, 50, 90, 0, 0)
	waitUntil(t, "IBEAM cursor on input", 5*time.Second, func() bool {
		return ctrl.Cursor() == webview.CursorIBeam
	})
	t.Log("cursor transitions verified: HAND -> IBEAM")

	// 2. Focus input, type Unicode + emoji, backspace, and IME composition/commit.
	_ = ctrl.SendFocus(true)
	_ = ctrl.SendMouse(proto.MouseDown, proto.MouseButtonLeft, 50, 90, 0, 1)
	_ = ctrl.SendMouse(proto.MouseUp, proto.MouseButtonLeft, 50, 90, 0, 1)
	time.Sleep(100 * time.Millisecond)

	_ = ctrl.SendText("hi日本語🚀")
	waitUntil(t, "Unicode text entered", 5*time.Second, func() bool {
		return ctrl.Title() == "VAL:hi日本語🚀|COMP:"
	})
	// Backspace removes the emoji (surrogate pair = 1 backspace in Chromium).
	_ = ctrl.SendKey(proto.KeyDown, 0x08, 0)
	_ = ctrl.SendKey(proto.KeyUp, 0x08, 0)
	waitUntil(t, "Backspace deleted emoji", 5*time.Second, func() bool {
		return ctrl.Title() == "VAL:hi日本語|COMP:"
	})

	// IME composition then commit.
	_ = ctrl.IMESetComposition("かな")
	waitUntil(t, "IME compositionupdate", 5*time.Second, func() bool {
		return ctrl.Title() == "VAL:hi日本語かな|COMP:かな"
	})
	_ = ctrl.IMECommit("仮名")
	waitUntil(t, "IME commit", 5*time.Second, func() bool {
		return strings.HasPrefix(ctrl.Title(), "VAL:hi日本語仮名|")
	})
	t.Logf("Unicode + Backspace + IME verified: title=%q", ctrl.Title())

	// 3. Selection + Clipboard (SelectAll + Cut -> empty, then Paste -> restored).
	_ = ctrl.SelectAll()
	time.Sleep(80 * time.Millisecond)
	_ = ctrl.Cut()
	waitUntil(t, "Cut cleared input", 5*time.Second, func() bool {
		return strings.HasPrefix(ctrl.Title(), "VAL:|")
	})
	_ = ctrl.Paste()
	waitUntil(t, "Paste restored input", 5*time.Second, func() bool {
		return strings.HasPrefix(ctrl.Title(), "VAL:hi日本語仮名|")
	})
	t.Log("SelectAll + Cut + Paste verified")

	// 4. Pause hidden view: SetHidden(true) should stop RAF paints; SetHidden(false) resumes.
	_ = ctrl.SetHidden(true)
	time.Sleep(300 * time.Millisecond)
	beforeHidden := ctrl.Stats().FramesReceived
	time.Sleep(400 * time.Millisecond)
	afterHidden := ctrl.Stats().FramesReceived
	if afterHidden-beforeHidden > 2 {
		t.Fatalf("expected hidden view to pause paints, got %d frames while hidden", afterHidden-beforeHidden)
	}
	_ = ctrl.SetHidden(false)
	waitUntil(t, "frames resume after SetHidden(false)", 5*time.Second, func() bool {
		return ctrl.Stats().FramesReceived > afterHidden+2
	})
	t.Logf("SetHidden pause/resume verified (hidden delta=%d, resumed=%d)", afterHidden-beforeHidden, ctrl.Stats().FramesReceived-afterHidden)

	// 5. Rapid resize + pointer stress check (verifies no helper crash/stack smash).
	for i := 0; i < 20; i++ {
		w := 500 + (i%5)*40
		h := 360 + (i%4)*30
		_ = ctrl.Resize(w, h, 1.0)
		_ = ctrl.SendMouse(proto.MouseMove, proto.MouseButtonLeft, 60+i*2, 85, 0, 0)
		time.Sleep(15 * time.Millisecond)
	}
	if ctrl.Crashed() {
		t.Fatal("helper crashed during rapid resize/pointer stress")
	}
}

func TestPhase3CrashRecoveryAndCycles(t *testing.T) {
	helper := resolveTestHelper(t)
	ctrl := webview.NewController(
		webview.WithHelperPath(helper),
		webview.WithTransport(webview.TransportSHMDirty),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
	)
	defer ctrl.Close()

	crashedCh := make(chan error, 1)
	ctrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventCrashed {
			select {
			case crashedCh <- ev.CrashErr:
			default:
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := ctrl.Start(ctx, 480, 320, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}
	_ = ctrl.LoadHTML(`<!doctype html><html><head><title>BEFORE-CRASH</title></head><body><h1>Alive</h1></body></html>`, "")
	waitUntil(t, "initial load before crash", 15*time.Second, func() bool {
		return ctrl.Title() == "BEFORE-CRASH" && ctrl.Frame() != nil
	})
	pid := ctrl.PID()
	if pid <= 0 {
		t.Fatal("expected nonzero helper PID")
	}

	// Force-kill helper process group.
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL helper: %v", err)
	}
	select {
	case err := <-crashedCh:
		t.Logf("crash surfaced cleanly: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for EventCrashed after SIGKILL")
	}
	if !ctrl.Crashed() {
		t.Fatal("expected ctrl.Crashed() == true")
	}

	// Recover cleanly and verify page reloads.
	if err := ctrl.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	newPID := ctrl.PID()
	if newPID <= 0 || newPID == pid {
		t.Fatalf("expected new helper PID, got old=%d new=%d", pid, newPID)
	}
	_ = ctrl.LoadHTML(`<!doctype html><html><head><title>AFTER-RECOVER</title></head><body><h1>Recovered</h1></body></html>`, "")
	waitUntil(t, "page loaded after recovery", 15*time.Second, func() bool {
		return ctrl.Title() == "AFTER-RECOVER" && ctrl.Frame() != nil
	})
	t.Logf("recovery verified: old_pid=%d -> new_pid=%d", pid, newPID)
	_ = ctrl.Close()

	// Repeated open/close cycles (5x) with zero leaked processes.
	for i := 0; i < 5; i++ {
		c := webview.NewController(webview.WithHelperPath(helper), webview.WithTransport(webview.TransportSHMDirty))
		if err := c.Start(ctx, 320, 240, 1.0); err != nil {
			t.Fatalf("cycle %d Start: %v", i, err)
		}
		_ = c.LoadHTML(fmt.Sprintf(`<!doctype html><html><head><title>CYCLE-%d</title></head><body>%d</body></html>`, i, i), "")
		waitUntil(t, fmt.Sprintf("cycle %d load", i), 15*time.Second, func() bool {
			return c.Title() == fmt.Sprintf("CYCLE-%d", i) && c.Frame() != nil
		})
		if err := c.Close(); err != nil {
			t.Logf("cycle %d Close returned: %v", i, err)
		}
	}
	time.Sleep(500 * time.Millisecond)
	if leftover := findHelperProcesses(t); len(leftover) > 0 {
		t.Fatalf("leftover helper processes after 5 open/close cycles: %v", leftover)
	}
	t.Log("5 repeated open/close cycles passed with zero leaked helpers")
}

func TestPhase3Benchmarks(t *testing.T) {
	if os.Getenv("RUN_BENCHMARKS") == "" {
		t.Skip("set RUN_BENCHMARKS=1 to run Phase 3 transport benchmarks")
	}
	helper := resolveTestHelper(t)

	type modeCase struct {
		name string
		mode webview.TransportMode
	}
	modes := []modeCase{
		{"PipeFull", webview.TransportPipeFull},
		{"PipeDirty", webview.TransportPipeDirty},
		{"SHMDirty", webview.TransportSHMDirty},
	}

	type scenario struct {
		name  string
		w, h  int
		scale float32
		html  string
	}
	smallAnimHTML := `<!doctype html><html><head><title>BENCH</title></head>
<body style="margin:0;background:#111;overflow:hidden">
<div id="box" style="position:fixed;left:20px;top:20px;width:80px;height:80px;background:#3a8"></div>
<script>
let i=0;
function f(){ i++; document.getElementById('box').style.background = (i%2)?'#3a8':'#c46'; requestAnimationFrame(f); }
requestAnimationFrame(f);
</script></body></html>`

	fullAnimHTML := `<!doctype html><html><head><title>BENCH</title></head>
<body style="margin:0;overflow:hidden">
<canvas id="c" style="width:100vw;height:100vh;display:block"></canvas>
<script>
const c = document.getElementById('c');
const ctx = c.getContext('2d');
let i = 0;
function f(){
  c.width = innerWidth; c.height = innerHeight;
  ctx.fillStyle = (i%2) ? '#1b2b3b' : '#2b1b3b';
  ctx.fillRect(0, 0, c.width, c.height);
  ctx.fillStyle = '#eee';
  ctx.fillRect((i*17)%c.width, 40, 120, 120);
  i++;
  requestAnimationFrame(f);
}
requestAnimationFrame(f);
</script></body></html>`

	scenarios := []scenario{
		{"1280x720@1x-small-dirty", 1280, 720, 1.0, smallAnimHTML},
		{"1920x1080@1x-small-dirty", 1920, 1080, 1.0, smallAnimHTML},
		{"1920x1080@1x-full-anim", 1920, 1080, 1.0, fullAnimHTML},
		{"1280x720@2x-small-dirty", 1280, 720, 2.0, smallAnimHTML},
	}

	fmt.Println("BENCH_TABLE_START")
	fmt.Printf("%-26s | %-10s | %6s | %9s | %7s | %10s\n", "Scenario", "Transport", "FPS", "Pipe MiB/s", "Dropped", "Click->Paint")
	for _, sc := range scenarios {
		for _, mc := range modes {
			ctrl := webview.NewController(
				webview.WithHelperPath(helper),
				webview.WithTransport(mc.mode),
				webview.WithScale(sc.scale),
				webview.WithPolicy(webview.InteractiveArtifactPolicy()),
			)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := ctrl.Start(ctx, sc.w, sc.h, sc.scale); err != nil {
				cancel()
				t.Fatalf("%s/%s Start: %v", sc.name, mc.name, err)
			}
			_ = ctrl.LoadHTML(sc.html, "")
			waitUntil(t, sc.name+"/"+mc.name+" ready", 15*time.Second, func() bool {
				return ctrl.Title() == "BENCH" && ctrl.Frame() != nil
			})
			// Warmup 300ms then sample 2.0s.
			time.Sleep(300 * time.Millisecond)
			s0 := ctrl.Stats()
			t0 := time.Now()
			time.Sleep(2 * time.Second)
			elapsed := time.Since(t0).Seconds()
			s1 := ctrl.Stats()

			fps := float64(s1.FramesReceived-s0.FramesReceived) / elapsed
			mibPerSec := float64(s1.PipeBytes-s0.PipeBytes) / (1024.0 * 1024.0) / elapsed
			dropped := s1.FramesDropped - s0.FramesDropped

			// Measure click-to-paint latency on a clean click-color-change page.
			var clickLat time.Duration
			var waiting atomic.Bool
			var clickStart time.Time
			latCh := make(chan time.Duration, 1)
			ctrl.OnFrame(func(im *image.RGBA) {
				if waiting.Load() && im != nil && len(im.Pix) >= 4 {
					// Wait for red pixel (R > 200, G < 50) at (10,10).
					off := (10*im.Rect.Dx() + 10) * 4
					if off+3 < len(im.Pix) && im.Pix[off] > 200 && im.Pix[off+1] < 50 {
						if waiting.CompareAndSwap(true, false) {
							latCh <- time.Since(clickStart)
						}
					}
				}
			})
			_ = ctrl.LoadHTML(`<!doctype html><html><head><title>LAT</title></head><body style="margin:0;width:100vw;height:100vh;background:#003" onclick="document.body.style.background='#e00'"></body></html>`, "")
			waitUntil(t, "latency page", 10*time.Second, func() bool { return ctrl.Title() == "LAT" })
			time.Sleep(150 * time.Millisecond)
			clickStart = time.Now()
			waiting.Store(true)
			_ = ctrl.SendMouse(proto.MouseDown, proto.MouseButtonLeft, 50, 50, 0, 1)
			_ = ctrl.SendMouse(proto.MouseUp, proto.MouseButtonLeft, 50, 50, 0, 1)
			select {
			case clickLat = <-latCh:
			case <-time.After(3 * time.Second):
				clickLat = -1
			}

			fmt.Printf("%-26s | %-10s | %6.1f | %9.2f | %7d | %10s\n",
				sc.name, mc.name, fps, mibPerSec, dropped, clickLat.Round(time.Millisecond))

			_ = ctrl.Close()
			cancel()
		}
	}
	fmt.Println("BENCH_TABLE_END")
}
