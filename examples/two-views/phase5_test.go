//go:build integration

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync/atomic"
	"testing"
	"time"

	webview "github.com/internetisalie/gowaku-webview"
	wvruntime "github.com/internetisalie/gowaku-webview/runtime"
)

// TestPhase5RuntimeDistribution proves the Phase 5 acceptance criteria end-to-end
// using a real packaged CEF runtime archive:
//  1. Clean-machine install from a signed manifest + verified SHA-256 archive.
//  2. Launch a real Controller via WithRuntimeManager and render a page.
//  3. Reject a corrupt archive update and an incompatible IPC protocol update while
//     preserving the working runtime.
//  4. Reuse the cached runtime across an application upgrade (new Manager + Controller)
//     with zero re-download.
func TestPhase5RuntimeDistribution(t *testing.T) {
	archivePath := os.Getenv("RUNTIME_ARCHIVE")
	if archivePath == "" {
		t.Skip("RUNTIME_ARCHIVE not set (run via `make check-runtime`)")
	}

	// Hash the real packaged runtime archive.
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open runtime archive: %v", err)
	}
	h := sha256.New()
	size, err := io.Copy(h, f)
	f.Close()
	if err != nil {
		t.Fatalf("hash runtime archive: %v", err)
	}
	archiveSum := hex.EncodeToString(h.Sum(nil))

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	var downloads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/runtime.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		http.ServeFile(w, r, archivePath)
	})
	mux.HandleFunc("/corrupt.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not a valid runtime archive"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	signManifest := func(ver string, protoVer uint32, path, sum string, sz int64) []byte {
		raw, err := wvruntime.SignManifest(wvruntime.Manifest{
			SchemaVersion: wvruntime.ManifestSchemaVersion,
			PublishedAt:   time.Now().UTC().Format(time.RFC3339),
			Releases: []wvruntime.Release{{
				Version:         ver,
				Platform:        goruntime.GOOS,
				Arch:            goruntime.GOARCH,
				CEFVersion:      "158.0.7",
				ProtocolVersion: protoVer,
				ArchiveURL:      srv.URL + path,
				ArchiveSHA256:   sum,
				ArchiveSize:     sz,
				HelperRelPath:   wvruntime.DefaultHelperRelPath(goruntime.GOOS),
			}},
		}, priv, "ci-key-1")
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	t.Setenv("GOWAKU_WEBVIEW_HELPER", "")
	cacheDir := filepath.Join(t.TempDir(), "clean-runtime-cache")
	mgr, err := wvruntime.NewManager(wvruntime.Config{
		CacheDir:    cacheDir,
		TrustedKeys: map[string]ed25519.PublicKey{"ci-key-1": pub},
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// 1. Install compatible runtime on a clean machine.
	goodManifest := signManifest("cef-158.0.7-r1", wvruntime.ProtocolVersion, "/runtime.tar.gz", archiveSum, size)
	res, err := mgr.InstallFromManifest(ctx, goodManifest)
	if err != nil {
		t.Fatalf("clean install failed: %v", err)
	}
	if res.Reused || downloads.Load() != 1 {
		t.Fatalf("expected 1 fresh download, reused=%v downloads=%d", res.Reused, downloads.Load())
	}

	// Verify license notices were included in the installed bundle.
	verDir := filepath.Join(cacheDir, "versions", "cef-158.0.7-r1")
	for _, notice := range []string{"LICENSE.txt", "CREDITS.html"} {
		if _, err := os.Stat(filepath.Join(verDir, notice)); err != nil {
			t.Fatalf("installed runtime missing %s: %v", notice, err)
		}
	}

	// 2. Reject corrupt update and incompatible protocol update.
	corruptManifest := signManifest("cef-158.0.7-r2", wvruntime.ProtocolVersion, "/corrupt.tar.gz", archiveSum, size)
	if _, err := mgr.InstallFromManifest(ctx, corruptManifest); !errors.Is(err, wvruntime.ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	incompatManifest := signManifest("cef-158.0.7-r3", wvruntime.ProtocolVersion+1, "/runtime.tar.gz", archiveSum, size)
	if _, err := mgr.InstallFromManifest(ctx, incompatManifest); !errors.Is(err, wvruntime.ErrIncompatibleRuntime) {
		t.Fatalf("expected ErrIncompatibleRuntime, got %v", err)
	}

	// 3. Simulate an application upgrade: new Manager pointing at same cache reuses runtime with 0 downloads.
	upgradedMgr, err := wvruntime.NewManager(wvruntime.Config{
		CacheDir:    cacheDir,
		TrustedKeys: map[string]ed25519.PublicKey{"ci-key-1": pub},
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	reuseRes, err := upgradedMgr.InstallFromManifest(ctx, goodManifest)
	if err != nil {
		t.Fatalf("reuse check failed: %v", err)
	}
	if !reuseRes.Reused || downloads.Load() != 1 {
		t.Fatalf("expected cached runtime reuse without download, reused=%v downloads=%d", reuseRes.Reused, downloads.Load())
	}

	// 4. Launch a real Controller using WithRuntimeManager(upgradedMgr) and render HTML.
	ctrl := webview.NewController(webview.WithRuntimeManager(upgradedMgr))
	defer ctrl.Close()

	titleCh := make(chan string, 16)
	ctrl.SetOnEvent(func(ev webview.Event) {
		if ev.Kind == webview.EventTitle && ev.Title != "" && ev.Title != "about:blank" {
			select {
			case titleCh <- ev.Title:
			default:
			}
		}
	})
	if err := ctrl.Start(ctx, 400, 300, 1.0); err != nil {
		t.Fatalf("Controller.Start via cached runtime failed: %v", err)
	}
	if err := ctrl.LoadHTML(`<!doctype html><html><head><title>Phase5-OK</title></head><body><h1>Cached Runtime</h1></body></html>`, ""); err != nil {
		t.Fatalf("LoadHTML: %v", err)
	}
	select {
	case got := <-titleCh:
		if got != "Phase5-OK" {
			t.Fatalf("expected title Phase5-OK, got %q", got)
		}
		t.Logf("Phase 5 verified: clean install -> corrupt/incompat rejected -> upgrade reused (downloads=%d) -> rendered %q", downloads.Load(), got)
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for Phase5-OK title from cached runtime")
	}
}
