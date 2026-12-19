package webview

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
)

// Policy controls what a WebView document is allowed to execute and reach.
// The zero value is fail-closed: no scripts, no external network, no local files,
// no popups, and no downloads.
type Policy struct {
	AllowScripts     bool
	AllowExternalNet bool
	AllowedOrigins   []string
	AllowLocalFiles  bool
	AllowPopups      bool
	AllowDownloads   bool
}

// InteractiveArtifactPolicy allows JavaScript inside an offline, ephemeral-origin artifact
// while keeping external network, local files, popups, and downloads blocked.
func InteractiveArtifactPolicy() Policy {
	return Policy{
		AllowScripts: true,
	}
}

// LivePreviewPolicy allows scripts and network access only to the explicitly listed origin(s)
// (e.g. "http://127.0.0.1:5173"), keeping other origins, file://, popups, and downloads blocked.
func LivePreviewPolicy(origins ...string) Policy {
	cp := make([]string, len(origins))
	copy(cp, origins)
	return Policy{
		AllowScripts:   true,
		AllowedOrigins: cp,
	}
}

// ResourceResponse is returned by a ResourceProvider for a scoped app-origin request.
type ResourceResponse struct {
	StatusCode int
	MIMEType   string
	Body       []byte
}

// ResourceProvider serves scoped files for a WebView's ephemeral origin.
// Implementations must respect ctx cancellation (triggered on navigation or disposal).
type ResourceProvider interface {
	Fetch(ctx context.Context, relPath string) (*ResourceResponse, error)
}

// ResourceProviderFunc adapts a function into a ResourceProvider.
type ResourceProviderFunc func(ctx context.Context, relPath string) (*ResourceResponse, error)

func (f ResourceProviderFunc) Fetch(ctx context.Context, relPath string) (*ResourceResponse, error) {
	return f(ctx, relPath)
}

// FSProvider serves files from an fs.FS, rejecting traversal outside the root.
func FSProvider(fsys fs.FS) ResourceProvider {
	return ResourceProviderFunc(func(ctx context.Context, relPath string) (*ResourceResponse, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clean := strings.TrimPrefix(path.Clean("/"+relPath), "/")
		if clean == "" {
			clean = "index.html"
		}
		if !fs.ValidPath(clean) {
			return &ResourceResponse{StatusCode: http.StatusForbidden, MIMEType: "text/plain", Body: []byte("forbidden")}, nil
		}
		data, err := fs.ReadFile(fsys, clean)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return &ResourceResponse{StatusCode: http.StatusNotFound, MIMEType: "text/plain", Body: []byte("not found")}, nil
			}
			return &ResourceResponse{StatusCode: http.StatusInternalServerError, MIMEType: "text/plain", Body: []byte("read error")}, nil
		}
		return &ResourceResponse{
			StatusCode: http.StatusOK,
			MIMEType:   detectMIME(clean, data),
			Body:       data,
		}, nil
	})
}

// MapProvider serves in-memory resources keyed by relative path (e.g. "index.html", "assets/style.css").
func MapProvider(files map[string]ResourceResponse) ResourceProvider {
	norm := make(map[string]ResourceResponse, len(files))
	for k, v := range files {
		norm[strings.TrimPrefix(path.Clean("/"+k), "/")] = v
	}
	return ResourceProviderFunc(func(ctx context.Context, relPath string) (*ResourceResponse, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clean := strings.TrimPrefix(path.Clean("/"+relPath), "/")
		if clean == "" {
			clean = "index.html"
		}
		res, ok := norm[clean]
		if !ok {
			return &ResourceResponse{StatusCode: http.StatusNotFound, MIMEType: "text/plain", Body: []byte("not found")}, nil
		}
		if res.StatusCode == 0 {
			res.StatusCode = http.StatusOK
		}
		if res.MIMEType == "" {
			res.MIMEType = detectMIME(clean, res.Body)
		}
		return &res, nil
	})
}

// newEphemeralOrigin mints an isolated, unguessable origin for a single artifact/session.
func newEphemeralOrigin() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "https://" + hex.EncodeToString(b[:]) + ".gwv.invalid"
}

func detectMIME(name string, data []byte) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".txt":
		return "text/plain; charset=utf-8"
	}
	if mt := mime.TypeByExtension(filepath.Ext(name)); mt != "" {
		return mt
	}
	return http.DetectContentType(data)
}
