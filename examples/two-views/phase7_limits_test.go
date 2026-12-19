//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	webview "github.com/internetisalie/gowaku-webview"
)

// limitsMaxBytes is the messaging limit the size tests run under.
const limitsMaxBytes = 4 << 20

// limitsPage answers commands from Go. makeStr builds the same string as makeLimitsString.
const limitsPage = `<!doctype html><html><head><title>Limits</title></head><body>
<script>
function makeStr(n) {
  const a = 'abcdefghijklmnopqrstuvwxyz0123456789';
  const out = new Array(n);
  for (let i = 0; i < n; i++) out[i] = a[(i * 7 + (i >> 12)) % 36];
  return out.join('');
}
function report(channel, fn) {
  try { fn(); window.gowaku.postMessage(channel, 'sent'); }
  catch (e) { window.gowaku.postMessage(channel, 'threw'); }
}
function wire() {
  const g = window.gowaku;
  g.onMessage('echo', function(d) { g.postMessage('echo.back', d); });
  g.onMessage('gen', function(n) { g.postMessage('gen.back', makeStr(n)); });
  g.onMessage('over', function(n) {
    report('over.result', function() { g.postMessage('over.x', makeStr(n)); });
  });
  g.onMessage('accented', function(n) {
    report('accented.result', function() { g.postMessage('accented.x', 'é'.repeat(n)); });
  });
  g.onMessage('burst', function(n) {
    for (let i = 0; i < n; i++) g.postMessage('seq', i);
  });
  document.title = 'LIMITS_READY';
}
if (window.gowaku) wire();
else window.addEventListener('gowaku:ready', wire, { once: true });
</script></body></html>`

func makeLimitsString(n int) string {
	const a = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = a[(i*7+(i>>12))%36]
	}
	return string(b)
}

// makeMixedString returns a string of exactly n UTF-8 bytes mixing ASCII with 2-, 3- and
// 4-byte characters, none of which either side's JSON encoder escapes.
func makeMixedString(n int) string {
	var sb strings.Builder
	sb.Grow(n)
	for i := 0; ; i++ {
		var r rune
		switch {
		case i%4099 == 4098:
			r = '😀'
		case i%1009 == 1008:
			r = '€'
		case i%97 == 96:
			r = 'é'
		default:
			r = rune("abcdefghijklmnopqrstuvwxyz0123456789"[i%36])
		}
		size := len(string(r))
		if sb.Len()+size > n {
			break
		}
		sb.WriteRune(r)
	}
	for sb.Len() < n {
		sb.WriteByte('z')
	}
	return sb.String()
}

type limitsView struct {
	ctrl   *webview.Controller
	titles chan string
	mu     sync.Mutex
	got    map[string]chan []byte
}

// startLimitsView starts a controller with messaging at limitsMaxBytes on limitsPage and
// routes each listed channel's payloads to its own Go channel.
func startLimitsView(t *testing.T, ctx context.Context, channels ...string) *limitsView {
	t.Helper()
	helperPath := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helperPath == "" {
		t.Skip("GOWAKU_WEBVIEW_HELPER not set")
	}
	prov := webview.MapProvider(map[string]webview.ResourceResponse{
		"limits.html": {MIMEType: "text/html; charset=utf-8", Body: []byte(limitsPage)},
	})
	v := &limitsView{
		ctrl: webview.NewController(
			webview.WithHelperPath(helperPath),
			webview.WithPolicy(webview.InteractiveArtifactPolicy()),
			webview.WithResources(prov),
			webview.WithMessaging(webview.MessagingConfig{MaxBytes: limitsMaxBytes}),
		),
		titles: make(chan string, 32),
		got:    map[string]chan []byte{},
	}
	t.Cleanup(func() { _ = v.ctrl.Close() })
	for _, ch := range channels {
		out := make(chan []byte, 64)
		v.got[ch] = out
		v.ctrl.HandleMessage(ch, func(_ context.Context, msg webview.Message) {
			out <- msg.Payload
		})
	}
	v.ctrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventTitle && ev.Title != "" {
			select {
			case v.titles <- ev.Title:
			default:
			}
		}
	})
	if err := v.ctrl.Start(ctx, 400, 200, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := v.ctrl.LoadResource("limits.html"); err != nil {
		t.Fatalf("LoadResource: %v", err)
	}
	waitForTitle(t, v.titles, "LIMITS_READY")
	return v
}

func (v *limitsView) post(t *testing.T, channel string, data any) {
	t.Helper()
	if err := v.ctrl.PostMessage(channel, data); err != nil {
		t.Fatalf("PostMessage %s: %v", channel, err)
	}
}

func (v *limitsView) receive(t *testing.T, channel string) []byte {
	t.Helper()
	select {
	case p := <-v.got[channel]:
		return p
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for a message on %s", channel)
		return nil
	}
}

func waitForTitle(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case got := <-ch:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for title %q", want)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestPhase7MessagesUpToMaxBytesPassWhole sends a message of exactly MaxBytes each way and
// checks it arrives byte-identical, and that a message one byte over is refused on each side.
func TestPhase7MessagesUpToMaxBytesPassWhole(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	v := startLimitsView(t, ctx, "echo.back", "gen.back", "over.result", "over.x")

	// Go -> view -> Go: the page echoes what it received.
	mixed := makeMixedString(limitsMaxBytes - 2)
	want := mustJSON(t, mixed)
	if len(want) != limitsMaxBytes {
		t.Fatalf("echo payload is %d bytes, want %d", len(want), limitsMaxBytes)
	}
	v.post(t, "echo", mixed)
	if got := v.receive(t, "echo.back"); !bytes.Equal(got, want) {
		t.Fatalf("echoed payload differs: got %d bytes, want %d", len(got), len(want))
	}

	// View -> Go: the page builds the payload itself.
	v.post(t, "gen", limitsMaxBytes-2)
	want = mustJSON(t, makeLimitsString(limitsMaxBytes-2))
	if got := v.receive(t, "gen.back"); !bytes.Equal(got, want) {
		t.Fatalf("generated payload differs: got %d bytes, want %d", len(got), len(want))
	}

	// One byte over, each way.
	err := v.ctrl.PostMessage("echo", makeLimitsString(limitsMaxBytes-1))
	if !errors.Is(err, webview.ErrMessageTooLarge) {
		t.Fatalf("PostMessage over MaxBytes: want ErrMessageTooLarge, got %v", err)
	}
	v.post(t, "over", limitsMaxBytes-1)
	if got := string(v.receive(t, "over.result")); got != `"threw"` {
		t.Fatalf("page postMessage over MaxBytes: got %s, want \"threw\"", got)
	}
	select {
	case p := <-v.got["over.x"]:
		t.Fatalf("an over-limit message reached Go: %d bytes", len(p))
	default:
	}
}

// TestPhase7PageSizeCheckCountsUTF8 checks the page refuses a message by its UTF-8 size, the
// size the helper enforces: one just under passes whole, one just over throws in the page.
func TestPhase7PageSizeCheckCountsUTF8(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	v := startLimitsView(t, ctx, "accented.result", "accented.x")

	// 'é' is one UTF-16 unit and two UTF-8 bytes; the JSON adds two quote bytes.
	under := (limitsMaxBytes - 4) / 2
	v.post(t, "accented", under)
	if got := string(v.receive(t, "accented.result")); got != `"sent"` {
		t.Fatalf("under the limit in UTF-8: got %s, want \"sent\"", got)
	}
	want := mustJSON(t, strings.Repeat("é", under))
	if got := v.receive(t, "accented.x"); !bytes.Equal(got, want) {
		t.Fatalf("accented payload differs: got %d bytes, want %d", len(got), len(want))
	}

	// Over the limit in UTF-8 bytes, under it in UTF-16 units.
	over := limitsMaxBytes / 2
	v.post(t, "accented", over)
	if got := string(v.receive(t, "accented.result")); got != `"threw"` {
		t.Fatalf("over the limit in UTF-8 (%d bytes, %d UTF-16 units): got %s, want \"threw\"",
			2*over+2, over+2, got)
	}
}

// TestPhase7MessagesArriveInOrder posts a burst from the page and checks the handler sees it
// in order. The handler's work varies per message, as real handlers' does.
func TestPhase7MessagesArriveInOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	v := startLimitsView(t, ctx)

	const n = 50
	var mu sync.Mutex
	var order []int
	done := make(chan struct{})
	v.ctrl.HandleMessage("seq", func(_ context.Context, msg webview.Message) {
		var i int
		if err := json.Unmarshal(msg.Payload, &i); err != nil {
			return
		}
		time.Sleep(time.Duration(i%3) * time.Millisecond)
		mu.Lock()
		order = append(order, i)
		if len(order) == n {
			close(done)
		}
		mu.Unlock()
	})
	v.post(t, "burst", n)
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("timed out: %d of %d messages arrived", len(order), n)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, got := range order {
		if got != i {
			t.Fatalf("messages arrived out of order: %v", order)
		}
	}
}

// TestPhase7LargeResourceServedWhole fetches a 3 MiB ResourceProvider body from the page and
// checks its length and FNV-1a hash as the page computed them.
func TestPhase7LargeResourceServedWhole(t *testing.T) {
	helperPath := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helperPath == "" {
		t.Skip("GOWAKU_WEBVIEW_HELPER not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	blob := make([]byte, 3<<20)
	x := uint32(2463534242)
	for i := range blob {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		blob[i] = byte(x)
	}
	h := fnv.New32a()
	_, _ = h.Write(blob)
	want := fmt.Sprintf("RES:%d:%d", len(blob), h.Sum32())

	page := `<!doctype html><html><head><title>Res</title></head><body><script>
fetch('blob.bin').then(function(r) { return r.arrayBuffer(); }).then(function(buf) {
  const b = new Uint8Array(buf);
  let h = 0x811c9dc5;
  for (let i = 0; i < b.length; i++) { h ^= b[i]; h = Math.imul(h, 0x01000193) >>> 0; }
  document.title = 'RES:' + b.length + ':' + h;
}).catch(function(e) { document.title = 'RES_ERR:' + e; });
</script></body></html>`

	prov := webview.MapProvider(map[string]webview.ResourceResponse{
		"res.html": {MIMEType: "text/html; charset=utf-8", Body: []byte(page)},
		"blob.bin": {MIMEType: "application/octet-stream", Body: blob},
	})
	ctrl := webview.NewController(
		webview.WithHelperPath(helperPath),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
		webview.WithResources(prov),
	)
	defer ctrl.Close()

	titles := make(chan string, 32)
	ctrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventTitle && strings.HasPrefix(ev.Title, "RES") {
			select {
			case titles <- ev.Title:
			default:
			}
		}
	})
	if err := ctrl.Start(ctx, 400, 200, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := ctrl.LoadResource("res.html"); err != nil {
		t.Fatalf("LoadResource: %v", err)
	}
	select {
	case got := <-titles:
		if got != want {
			t.Fatalf("resource as the page read it: got %q, want %q", got, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for the page to read the %d-byte resource", len(blob))
	}
}
