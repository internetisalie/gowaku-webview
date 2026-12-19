//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	webview "github.com/internetisalie/gowaku-webview"
	"github.com/internetisalie/gowaku-webview/internal/proto"
)

// TestPhase7MessagingOptInAndIndependence verifies that application messaging is
// strictly opt-in (window.gowaku is absent by default) even when internal content
// sizing is enabled.
func TestPhase7MessagingOptInAndIndependence(t *testing.T) {
	helperPath := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helperPath == "" {
		t.Skip("GOWAKU_WEBVIEW_HELPER not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	prov := webview.MapProvider(map[string]webview.ResourceResponse{
		"/index.html": {
			MIMEType: "text/html; charset=utf-8",
			Body: []byte(`<!doctype html><html><body style="margin:0"><div style="height:150px">Sizing only</div><script>
window.addEventListener('load', function() {
  setTimeout(function() {
    document.title = 'BRIDGE:' + (typeof window.gowaku);
  }, 150);
});
</script></body></html>`),
		},
	})

	ctrl := webview.NewController(
		webview.WithHelperPath(helperPath),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
		webview.WithResources(prov),
		webview.WithContentSizing(0),
		// Note: WithMessaging is NOT enabled.
	)
	defer ctrl.Close()

	titleCh := make(chan string, 16)
	sizeCh := make(chan webview.ContentMetrics, 16)
	ctrl.OnEvent(func(ev webview.Event) {
		switch ev.Kind {
		case webview.EventTitle:
			if strings.HasPrefix(ev.Title, "BRIDGE:") {
				select {
				case titleCh <- ev.Title:
				default:
				}
			}
		case webview.EventContentSize:
			select {
			case sizeCh <- ev.ContentSize:
			default:
			}
		}
	})

	if err := ctrl.Start(ctx, 400, 100, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := ctrl.LoadResource("index.html"); err != nil {
		t.Fatalf("LoadResource: %v", err)
	}

	// Internal sizing must still work independently.
	waitContentMetrics(t, sizeCh, "sizing without messaging", func(m webview.ContentMetrics) bool {
		return m.ContentHeight >= 145
	})

	select {
	case got := <-titleCh:
		if got != "BRIDGE:undefined" {
			t.Fatalf("expected window.gowaku to be undefined when opt-in messaging is off, got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for BRIDGE title")
	}

	if err := ctrl.PostMessage("theme.change", map[string]string{"theme": "dark"}); !errors.Is(err, webview.ErrMessagingDisabled) {
		t.Fatalf("expected ErrMessagingDisabled, got %v", err)
	}
	t.Log("opt-in independence verified: sizing active while window.gowaku is undefined")
}

// TestPhase7ChartMessagingAndIsolation proves the Phase 7 acceptance criteria:
//  1. Authorized chart selection sends structured JSON to Go and receives a Go->JS theme change.
//  2. Oversized messages are rejected in both directions.
//  3. Navigating to another document in the same view cancels in-flight async handlers
//     and prevents the new document from invoking the handler or receiving PostMessage.
func TestPhase7ChartMessagingAndIsolation(t *testing.T) {
	helperPath := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helperPath == "" {
		t.Skip("GOWAKU_WEBVIEW_HELPER not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	chartHTML := `<!doctype html><html><head><title>Chart</title></head><body style="margin:0">
<button id="bar" style="display:block;width:160px;height:40px;">Select CPU</button>
<script>
function wire() {
  window.gowaku.onMessage('theme.change', function(msg) {
    document.title = 'THEME:' + (msg && msg.theme ? msg.theme : 'none');
  });
  document.getElementById('bar').addEventListener('click', function() {
    var hugeErr = false;
    try {
      window.gowaku.postMessage('chart.select', { pad: 'x'.repeat(2048) });
    } catch (e) {
      hugeErr = true;
    }
    window.gowaku.postMessage('chart.select', { series: 'cpu', value: 42, hugeRejected: hugeErr });
    window.gowaku.postMessage('slow.op', { op: 'export' });
  });
  document.title = 'CHART_READY';
}
if (window.gowaku) wire();
else window.addEventListener('gowaku:ready', wire, { once: true });
</script></body></html>`

	otherHTML := `<!doctype html><html><head><title>OtherDoc</title></head><body style="margin:0">
<p>Second document in the same view</p>
<script>
function tryInvoke() {
  if (window.gowaku) {
    try { window.gowaku.postMessage('chart.select', { series: 'hijack', value: 999 }); } catch (e) {}
  }
  document.title = 'OTHER_ATTEMPTED';
}
if (window.gowaku) tryInvoke();
else {
  window.addEventListener('gowaku:ready', tryInvoke, { once: true });
  setTimeout(tryInvoke, 150);
}
</script></body></html>`

	prov := webview.MapProvider(map[string]webview.ResourceResponse{
		"/chart.html": {MIMEType: "text/html; charset=utf-8", Body: []byte(chartHTML)},
		"/other.html": {MIMEType: "text/html; charset=utf-8", Body: []byte(otherHTML)},
	})

	ctrl := webview.NewController(
		webview.WithHelperPath(helperPath),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
		webview.WithResources(prov),
		webview.WithContentSizing(0),
		webview.WithMessaging(webview.MessagingConfig{MaxBytes: 1024}),
	)
	defer ctrl.Close()

	type selection struct {
		Series       string `json:"series"`
		Value        int    `json:"value"`
		HugeRejected bool   `json:"hugeRejected"`
	}

	selCh := make(chan selection, 8)
	var hijackCount atomic.Int32
	slowStarted := make(chan struct{}, 1)
	slowCanceled := make(chan struct{}, 1)

	ctrl.HandleMessage("chart.select", func(_ context.Context, msg webview.Message) {
		var s selection
		if err := json.Unmarshal(msg.Payload, &s); err != nil {
			return
		}
		if s.Series == "hijack" {
			hijackCount.Add(1)
			return
		}
		selCh <- s
	})

	ctrl.HandleMessage("slow.op", func(hctx context.Context, _ webview.Message) {
		select {
		case slowStarted <- struct{}{}:
		default:
		}
		<-hctx.Done()
		select {
		case slowCanceled <- struct{}{}:
		default:
		}
	})

	titleCh := make(chan string, 32)
	ctrl.OnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventTitle && ev.Title != "" {
			select {
			case titleCh <- ev.Title:
			default:
			}
		}
	})

	waitTitle := func(want string) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case got := <-titleCh:
				if got == want {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for title %q", want)
			}
		}
	}

	if err := ctrl.Start(ctx, 400, 120, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := ctrl.LoadResource("chart.html"); err != nil {
		t.Fatalf("LoadResource chart: %v", err)
	}
	waitTitle("CHART_READY")

	// 1. Click chart bar -> triggers JS->Go selection + slow.op + oversized rejection check.
	_ = ctrl.SendMouse(proto.MouseDown, proto.MouseButtonLeft, 40, 20, 0, 1)
	_ = ctrl.SendMouse(proto.MouseUp, proto.MouseButtonLeft, 40, 20, 0, 1)

	select {
	case s := <-selCh:
		if s.Series != "cpu" || s.Value != 42 || !s.HugeRejected {
			t.Fatalf("unexpected selection payload: %+v", s)
		}
		t.Logf("authorized chart selection received: %+v", s)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for chart.select message")
	}

	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for slow.op handler to start")
	}

	// 2. Oversized Go->JS PostMessage is rejected.
	if err := ctrl.PostMessage("theme.change", map[string]string{"pad": strings.Repeat("a", 2048)}); !errors.Is(err, webview.ErrMessageTooLarge) {
		t.Fatalf("expected ErrMessageTooLarge, got %v", err)
	}

	// 3. Valid Go->JS theme change updates the chart document.
	if err := ctrl.PostMessage("theme.change", map[string]string{"theme": "dark"}); err != nil {
		t.Fatalf("PostMessage theme.change: %v", err)
	}
	waitTitle("THEME:dark")
	t.Log("Go->JS theme.change delivered to authorized chart")

	// 4. Navigate to a different document in the same view.
	if err := ctrl.LoadResource("other.html"); err != nil {
		t.Fatalf("LoadResource other: %v", err)
	}

	// In-flight slow.op handler must be canceled on navigation.
	select {
	case <-slowCanceled:
		t.Log("in-flight async handler canceled on navigation")
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for slow.op context cancellation on navigation")
	}

	waitTitle("OTHER_ATTEMPTED")
	time.Sleep(200 * time.Millisecond)

	if hijackCount.Load() != 0 {
		t.Fatalf("unauthorized second document invoked chart.select handler %d times", hijackCount.Load())
	}
	if err := ctrl.PostMessage("theme.change", map[string]string{"theme": "light"}); !errors.Is(err, webview.ErrUnauthorizedMessage) {
		t.Fatalf("expected ErrUnauthorizedMessage after navigation, got %v", err)
	}
	t.Log("post-navigation isolation verified: second document blocked from invoking handler or receiving PostMessage")
}
