//go:build (linux && amd64 && integration) || (darwin && arm64 && integration)

package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	webview "github.com/internetisalie/gowaku-webview"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(im.Pix); i += 4 {
		im.Pix[i] = c.R
		im.Pix[i+1] = c.G
		im.Pix[i+2] = c.B
		im.Pix[i+3] = c.A
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestPhase4DefaultNoScripts(t *testing.T) {
	helper := resolveTestHelper(t)
	// Default Policy{} has AllowScripts: false.
	ctrl := webview.NewController(webview.WithHelperPath(helper), webview.WithTransport(webview.TransportSHMDirty))
	defer ctrl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := ctrl.Start(ctx, 400, 300, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}

	_ = ctrl.LoadHTML(`<!doctype html><html><head><title>STATIC-SAFE</title></head><body><script>document.title='PWNED';</script><h1>Safe</h1></body></html>`, "")
	waitUntil(t, "static page painted", 10*time.Second, func() bool {
		return ctrl.Title() == "STATIC-SAFE" && ctrl.Frame() != nil
	})
	time.Sleep(300 * time.Millisecond)
	if ctrl.Title() != "STATIC-SAFE" {
		t.Fatalf("script executed under default fail-closed policy: title=%q", ctrl.Title())
	}
	t.Log("default Policy{} blocked inline script execution")
}

func TestPhase4ScopedReportAndIsolation(t *testing.T) {
	helper := resolveTestHelper(t)

	// Start a simulated authenticated host API that MUST NOT be reached by the report.
	var authHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/secret", func(w http.ResponseWriter, r *http.Request) {
		authHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"token":"super-secret-host-cred"}`)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock host api: %v", err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	hostAPIURL := "http://" + ln.Addr().String() + "/api/secret"

	// Report B (separate ephemeral origin with its own secret).
	provB := webview.MapProvider(map[string]webview.ResourceResponse{
		"secret.json": {Body: []byte(`{"secret":"REPORT-B-SECRET"}`)},
		"index.html":  {Body: []byte(`<!doctype html><html><head><title>REPORT-B</title></head><body>B</body></html>`)},
	})
	ctrlB := webview.NewController(
		webview.WithHelperPath(helper),
		webview.WithTransport(webview.TransportSHMDirty),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
		webview.WithResources(provB),
	)
	defer ctrlB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := ctrlB.Start(ctx, 400, 300, 1.0); err != nil {
		t.Fatalf("Start B: %v", err)
	}
	if err := ctrlB.LoadResource("index.html"); err != nil {
		t.Fatalf("LoadResource B: %v", err)
	}
	waitUntil(t, "Report B loaded", 15*time.Second, func() bool {
		return ctrlB.Title() == "REPORT-B"
	})
	originB := ctrlB.Origin()
	t.Logf("Report B running on ephemeral origin %s", originB)

	// Report A: multi-file offline report (HTML + CSS + JS + JSON + PNG) that ALSO tries to
	// exfiltrate Report B, the local authenticated API, file://, and window.open.
	pngBytes := makeTestPNG(t, 32, 24, color.RGBA{R: 20, G: 200, B: 40, A: 255})
	provA := webview.MapProvider(map[string]webview.ResourceResponse{
		"index.html": {Body: []byte(`<!doctype html><html><head><title>LOADING</title>
<link rel="stylesheet" href="./assets/style.css" />
</head><body>
<img id="badge" src="./assets/badge.png" />
<img id="exfil" src="` + hostAPIURL + `" />
<script src="./assets/app.js"></script>
</body></html>`)},
		"assets/style.css": {Body: []byte(`body { background-color: rgb(18, 52, 86); }`)},
		"assets/badge.png": {Body: pngBytes},
		"assets/data.json": {Body: []byte(`{"metric":42}`)},
		"assets/app.js": {Body: []byte(fmt.Sprintf(`
(async () => {
  const bg = getComputedStyle(document.body).backgroundColor;
  const img = document.getElementById('badge');
  if (!img.complete) await new Promise(r => img.onload = r);
  const data = await (await fetch('./assets/data.json')).json();

  let bBlocked = false;
  try { await fetch(%q); } catch (e) { bBlocked = true; }

  let apiBlocked = false;
  try { await fetch(%q); } catch (e) { apiBlocked = true; }

  let fileBlocked = false;
  try { await fetch('file:///etc/hostname'); } catch (e) { fileBlocked = true; }

  const pop = window.open(%q, '_blank');
  const popBlocked = (pop === null);

  document.title = [
    'OK',
    'bg=' + bg,
    'img=' + img.naturalWidth + 'x' + img.naturalHeight,
    'm=' + data.metric,
    'bBlk=' + bBlocked,
    'apiBlk=' + apiBlocked,
    'fileBlk=' + fileBlocked,
    'popBlk=' + popBlocked
  ].join('|');
})();
`, originB+"/secret.json", hostAPIURL, hostAPIURL))},
	})

	ctrlA := webview.NewController(
		webview.WithHelperPath(helper),
		webview.WithTransport(webview.TransportSHMDirty),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
		webview.WithResources(provA),
	)
	defer ctrlA.Close()

	if err := ctrlA.Start(ctx, 500, 360, 1.0); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	if ctrlA.Origin() == originB {
		t.Fatalf("ephemeral origins collided: %s", originB)
	}
	if err := ctrlA.LoadResource("index.html"); err != nil {
		t.Fatalf("LoadResource A: %v", err)
	}

	wantTitle := "OK|bg=rgb(18, 52, 86)|img=32x24|m=42|bBlk=true|apiBlk=true|fileBlk=true|popBlk=true"
	waitUntil(t, "Report A offline render + isolation checks", 15*time.Second, func() bool {
		return ctrlA.Title() == wantTitle && ctrlA.Frame() != nil
	})
	if hits := authHits.Load(); hits != 0 {
		t.Fatalf("isolated report reached authenticated host endpoint %d times (want 0)", hits)
	}
	t.Logf("Report A verified offline + isolated: %s (host API hits=0)", ctrlA.Title())
}

func TestPhase4ResourceCancellation(t *testing.T) {
	helper := resolveTestHelper(t)

	startedCh := make(chan struct{}, 1)
	canceledCh := make(chan struct{}, 1)
	prov := webview.ResourceProviderFunc(func(ctx context.Context, relPath string) (*webview.ResourceResponse, error) {
		if relPath == "/slow.html" {
			select {
			case startedCh <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case canceledCh <- struct{}{}:
			default:
			}
			return nil, ctx.Err()
		}
		return &webview.ResourceResponse{
			StatusCode: 200,
			MIMEType:   "text/html; charset=utf-8",
			Body:       []byte(`<!doctype html><html><head><title>FAST</title></head><body>Fast</body></html>`),
		}, nil
	})

	ctrl := webview.NewController(
		webview.WithHelperPath(helper),
		webview.WithTransport(webview.TransportSHMDirty),
		webview.WithResources(prov),
	)
	defer ctrl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := ctrl.Start(ctx, 400, 300, 1.0); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := ctrl.LoadResource("slow.html"); err != nil {
		t.Fatalf("LoadResource slow: %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for slow resource fetch to start")
	}

	// Navigate away to fast.html — must cancel slow.html's context promptly.
	if err := ctrl.LoadResource("fast.html"); err != nil {
		t.Fatalf("LoadResource fast: %v", err)
	}
	select {
	case <-canceledCh:
		t.Log("pending resource fetch canceled on navigation")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for slow resource context cancellation")
	}
	waitUntil(t, "fast page loaded after cancellation", 10*time.Second, func() bool {
		return ctrl.Title() == "FAST"
	})
}
