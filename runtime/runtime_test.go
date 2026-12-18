package runtime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func buildTestTarGz(t *testing.T, files map[string][]byte, execPaths map[string]bool) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		mode := int64(0o644)
		if execPaths[name] {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name: name,
			Mode: mode,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %s: %v", name, err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("write tar body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestManifestSignVerifyAndSelect(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{
		SchemaVersion: ManifestSchemaVersion,
		PublishedAt:   "2026-12-18T00:00:00Z",
		Releases: []Release{
			{
				Version:         "cef-158.0.7-r1",
				Platform:        "linux",
				Arch:            "amd64",
				CEFVersion:      "158.0.7",
				ProtocolVersion: ProtocolVersion,
				ArchiveURL:      "https://example.invalid/runtime.tar.gz",
				ArchiveSHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				ArchiveSize:     1234,
				HelperRelPath:   "gowaku-webview-helper",
			},
		},
	}
	signed, err := SignManifest(m, priv, "k1")
	if err != nil {
		t.Fatalf("SignManifest: %v", err)
	}

	got, err := VerifyManifest(signed, map[string]ed25519.PublicKey{"k1": pub})
	if err != nil {
		t.Fatalf("VerifyManifest: %v", err)
	}
	rel, err := got.Select("linux", "amd64", ProtocolVersion)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if rel.Version != "cef-158.0.7-r1" {
		t.Fatalf("unexpected version %q", rel.Version)
	}

	// Unknown key rejected.
	if _, err := VerifyManifest(signed, map[string]ed25519.PublicKey{"other": pub}); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("expected ErrUnknownKey, got %v", err)
	}

	// Tampered payload rejected.
	tampered := bytes.Replace(signed, []byte("cef-158.0.7-r1"), []byte("cef-158.0.7-r9"), 1)
	if _, err := VerifyManifest(tampered, map[string]ed25519.PublicKey{"k1": pub}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature, got %v", err)
	}

	// Incompatible protocol version rejected.
	if _, err := got.Select("linux", "amd64", ProtocolVersion+1); !errors.Is(err, ErrIncompatibleRuntime) {
		t.Fatalf("expected ErrIncompatibleRuntime, got %v", err)
	}
}

func TestManagerInstallRejectRollbackPruneAndReuse(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	v1Archive, v1Sum := buildTestTarGz(t, map[string][]byte{
		"gowaku-webview-helper": []byte("#!/bin/sh\necho v1\n"),
		"LICENSE.txt":           []byte("BSD"),
		"CREDITS.html":          []byte("<html>credits</html>"),
	}, map[string]bool{"gowaku-webview-helper": true})

	v2Archive, v2Sum := buildTestTarGz(t, map[string][]byte{
		"gowaku-webview-helper": []byte("#!/bin/sh\necho v2\n"),
		"LICENSE.txt":           []byte("BSD"),
	}, map[string]bool{"gowaku-webview-helper": true})

	v3Archive, v3Sum := buildTestTarGz(t, map[string][]byte{
		"gowaku-webview-helper": []byte("#!/bin/sh\necho v3\n"),
	}, map[string]bool{"gowaku-webview-helper": true})

	var v1Downloads int
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		v1Downloads++
		_, _ = w.Write(v1Archive)
	})
	mux.HandleFunc("/corrupt.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		corrupt := append([]byte(nil), v2Archive...)
		corrupt[len(corrupt)-1] ^= 0xff
		_, _ = w.Write(corrupt)
	})
	mux.HandleFunc("/v2.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(v2Archive)
	})
	mux.HandleFunc("/v3.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(v3Archive)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	signOne := func(ver string, protoVer uint32, urlPath, sum string, size int64) []byte {
		raw, err := SignManifest(Manifest{
			SchemaVersion: ManifestSchemaVersion,
			PublishedAt:   "2026-12-18T00:00:00Z",
			Releases: []Release{{
				Version:         ver,
				Platform:        "linux",
				Arch:            "amd64",
				CEFVersion:      "158.0.7",
				ProtocolVersion: protoVer,
				ArchiveURL:      srv.URL + urlPath,
				ArchiveSHA256:   sum,
				ArchiveSize:     size,
				HelperRelPath:   "gowaku-webview-helper",
			}},
		}, priv, "k1")
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	cacheDir := filepath.Join(t.TempDir(), "cache")
	mgr, err := NewManager(Config{
		CacheDir:        cacheDir,
		Platform:        "linux",
		Arch:            "amd64",
		ProtocolVersion: ProtocolVersion,
		TrustedKeys:     map[string]ed25519.PublicKey{"k1": pub},
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Clean machine has no cached runtime.
	if _, _, err := mgr.Resolve(); !errors.Is(err, ErrRuntimeNotFound) {
		t.Fatalf("expected ErrRuntimeNotFound on clean cache, got %v", err)
	}

	// 1. Install v1 cleanly.
	ctx := context.Background()
	res1, err := mgr.InstallFromManifest(ctx, signOne("v1", ProtocolVersion, "/v1.tar.gz", v1Sum, int64(len(v1Archive))))
	if err != nil {
		t.Fatalf("install v1: %v", err)
	}
	if res1.Reused || v1Downloads != 1 {
		t.Fatalf("expected fresh download, reused=%v downloads=%d", res1.Reused, v1Downloads)
	}
	resolved, src, err := mgr.Resolve()
	if err != nil || src != SourceCache || resolved != res1.HelperPath {
		t.Fatalf("resolve after v1: path=%q src=%q err=%v", resolved, src, err)
	}

	// 2. Corrupt update rejected; v1 remains active.
	_, err = mgr.InstallFromManifest(ctx, signOne("v2-corrupt", ProtocolVersion, "/corrupt.tar.gz", v2Sum, int64(len(v2Archive))))
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	resolvedAfterCorrupt, _, err := mgr.Resolve()
	if err != nil || resolvedAfterCorrupt != res1.HelperPath {
		t.Fatalf("working runtime should be preserved after corrupt update: got %q err=%v", resolvedAfterCorrupt, err)
	}

	// 3. Incompatible IPC protocol rejected; v1 remains active.
	_, err = mgr.InstallFromManifest(ctx, signOne("v2-proto", ProtocolVersion+1, "/v2.tar.gz", v2Sum, int64(len(v2Archive))))
	if !errors.Is(err, ErrIncompatibleRuntime) {
		t.Fatalf("expected ErrIncompatibleRuntime, got %v", err)
	}

	// 4. Simulate application upgrade: brand new Manager pointing at same CacheDir reuses v1 without downloading.
	mgr2, err := NewManager(Config{
		CacheDir:        cacheDir,
		Platform:        "linux",
		Arch:            "amd64",
		ProtocolVersion: ProtocolVersion,
		TrustedKeys:     map[string]ed25519.PublicKey{"k1": pub},
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	reuseRes, err := mgr2.InstallFromManifest(ctx, signOne("v1", ProtocolVersion, "/v1.tar.gz", v1Sum, int64(len(v1Archive))))
	if err != nil {
		t.Fatalf("reuse v1: %v", err)
	}
	if !reuseRes.Reused || v1Downloads != 1 {
		t.Fatalf("expected reuse with 0 extra downloads, reused=%v downloads=%d", reuseRes.Reused, v1Downloads)
	}

	// 5. Upgrade to v2, then rollback to v1, then install v3 and prune.
	res2, err := mgr2.InstallFromManifest(ctx, signOne("v2", ProtocolVersion, "/v2.tar.gz", v2Sum, int64(len(v2Archive))))
	if err != nil {
		t.Fatalf("install v2: %v", err)
	}
	if got, _, _ := mgr2.Resolve(); got != res2.HelperPath {
		t.Fatalf("expected v2 active, got %q", got)
	}
	if err := mgr2.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if got, _, _ := mgr2.Resolve(); got != res1.HelperPath {
		t.Fatalf("expected rollback to v1, got %q", got)
	}

	// Install v3 (current=v3, previous=v1) -> v2 is unreferenced and Prune removes it.
	if _, err := mgr2.InstallFromManifest(ctx, signOne("v3", ProtocolVersion, "/v3.tar.gz", v3Sum, int64(len(v3Archive)))); err != nil {
		t.Fatalf("install v3: %v", err)
	}
	removed, err := mgr2.Prune()
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if len(removed) != 1 || removed[0] != "v2" {
		t.Fatalf("expected Prune to remove [v2], got %v", removed)
	}
}

func TestResolvePrecedenceDevBundleCache(t *testing.T) {
	tmp := t.TempDir()
	devHelper := filepath.Join(tmp, "dev-helper")
	bundleDir := filepath.Join(tmp, "bundle")
	bundleHelper := filepath.Join(bundleDir, "gowaku-webview-helper")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devHelper, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundleHelper, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Dev path wins over bundle.
	m1, err := NewManager(Config{
		DevHelperPath: devHelper,
		BundleDir:     bundleDir,
		CacheDir:      filepath.Join(tmp, "cache"),
		Platform:      "linux",
		Arch:          "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, src, err := m1.Resolve()
	if err != nil || src != SourceDev || p != devHelper {
		t.Fatalf("expected SourceDev %q, got src=%q path=%q err=%v", devHelper, src, p, err)
	}

	// Bundle wins when dev path is unset.
	t.Setenv("GOWAKU_WEBVIEW_HELPER", "")
	m2, err := NewManager(Config{
		BundleDir: bundleDir,
		CacheDir:  filepath.Join(tmp, "cache"),
		Platform:  "linux",
		Arch:      "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, src, err = m2.Resolve()
	if err != nil || src != SourceBundle || p != bundleHelper {
		t.Fatalf("expected SourceBundle %q, got src=%q path=%q err=%v", bundleHelper, src, p, err)
	}
}

func TestExtractRejectsPathTraversal(t *testing.T) {
	badTar, _ := buildTestTarGz(t, map[string][]byte{
		"../escape": []byte("nope"),
	}, nil)
	tmp := t.TempDir()
	archive := filepath.Join(tmp, "bad.tar.gz")
	if err := os.WriteFile(archive, badTar, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGz(archive, filepath.Join(tmp, "dest")); err == nil {
		t.Fatalf("expected path traversal archive to be rejected")
	}
}
