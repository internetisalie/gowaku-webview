package runtime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"
)

// Source identifies where Resolve located the helper binary.
type Source string

const (
	SourceDev    Source = "dev"
	SourceBundle Source = "bundle"
	SourceCache  Source = "cache"
)

// Config configures a runtime Manager.
type Config struct {
	// DevHelperPath is an explicit development helper binary path (highest priority).
	// If empty, GOWAKU_WEBVIEW_HELPER from the environment is checked.
	DevHelperPath string

	// BundleDir is an application bundle directory containing the packaged runtime
	// (e.g., <app>/cef-runtime or <app>.app/Contents/Helpers). If empty, Resolve checks
	// standard directories adjacent to os.Executable().
	BundleDir string

	// CacheDir is the root directory for the versioned runtime cache.
	// If empty, DefaultCacheDir() is used.
	CacheDir string

	// DisableCache disables versioned cache lookup when set to true.
	DisableCache bool

	// TrustedKeys maps key_id -> Ed25519 public key for manifest signature verification.
	TrustedKeys map[string]ed25519.PublicKey

	// HTTPClient is used for manifest and archive downloads. Defaults to a client with
	// a 10-minute timeout.
	HTTPClient *http.Client

	// Platform, Arch, and ProtocolVersion default to runtime.GOOS, runtime.GOARCH,
	// and ProtocolVersion.
	Platform        string
	Arch            string
	ProtocolVersion uint32
}

// InstalledRelease records metadata for a version installed in the cache.
type InstalledRelease struct {
	Version         string `json:"version"`
	CEFVersion      string `json:"cef_version"`
	ProtocolVersion uint32 `json:"protocol_version"`
	ArchiveSHA256   string `json:"archive_sha256"`
	HelperRelPath   string `json:"helper_rel_path"`
	InstalledAt     string `json:"installed_at"`
}

// CacheState is persisted atomically to <CacheDir>/state.json.
type CacheState struct {
	Current   string                      `json:"current,omitempty"`
	Previous  string                      `json:"previous,omitempty"`
	Installed map[string]InstalledRelease `json:"installed,omitempty"`
}

// InstallResult describes the outcome of an Install call.
type InstallResult struct {
	Release    Release
	HelperPath string
	Reused     bool
}

// Manager discovers, verifies, installs, rolls back, and prunes CEF runtimes.
type Manager struct {
	cfg Config
}

// DefaultCacheDir returns the OS-appropriate versioned runtime cache directory.
func DefaultCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("runtime: user cache dir: %w", err)
	}
	return filepath.Join(base, "gowaku-webview", "runtimes"), nil
}

// NewManager creates a Manager with defaults filled in.
func NewManager(cfg Config) (*Manager, error) {
	if cfg.Platform == "" {
		cfg.Platform = goruntime.GOOS
	}
	if cfg.Arch == "" {
		cfg.Arch = goruntime.GOARCH
	}
	if cfg.ProtocolVersion == 0 {
		cfg.ProtocolVersion = ProtocolVersion
	}
	if cfg.CacheDir == "" && !cfg.DisableCache {
		dir, err := DefaultCacheDir()
		if err != nil {
			return nil, err
		}
		cfg.CacheDir = dir
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Minute}
	}
	return &Manager{cfg: cfg}, nil
}

// CacheDir returns the configured versioned runtime cache directory.
func (m *Manager) CacheDir() string {
	return m.cfg.CacheDir
}

// Resolve locates a usable helper binary in precedence order:
//  1. Explicit development path (Config.DevHelperPath or GOWAKU_WEBVIEW_HELPER).
//  2. Application bundle (Config.BundleDir or adjacent to os.Executable()).
//  3. Versioned runtime cache (Current, falling back to Previous if intact).
func (m *Manager) Resolve() (string, Source, error) {
	// 1. Explicit dev path.
	devPath := m.cfg.DevHelperPath
	if devPath == "" {
		devPath = os.Getenv("GOWAKU_WEBVIEW_HELPER")
	}
	if devPath != "" {
		if isExecutableFile(devPath) {
			return devPath, SourceDev, nil
		}
		return "", "", fmt.Errorf("%w: explicit dev helper %q is not executable", ErrRuntimeNotFound, devPath)
	}

	// 2. Application bundle.
	if p := m.resolveBundle(); p != "" {
		return p, SourceBundle, nil
	}

	// 3. Versioned runtime cache.
	if !m.cfg.DisableCache && m.cfg.CacheDir != "" {
		if p, ok := m.resolveCache(); ok {
			return p, SourceCache, nil
		}
	}

	return "", "", ErrRuntimeNotFound
}

func (m *Manager) resolveBundle() string {
	rel := DefaultHelperRelPath(m.cfg.Platform)
	var dirs []string
	if m.cfg.BundleDir != "" {
		dirs = append(dirs, m.cfg.BundleDir, filepath.Join(m.cfg.BundleDir, "cef-runtime"))
	} else if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		dirs = append(dirs,
			filepath.Join(exeDir, "cef-runtime"),
			exeDir,
			filepath.Join(exeDir, "..", "Helpers"),
			filepath.Join(exeDir, "..", "Resources", "cef-runtime"),
		)
	}
	for _, d := range dirs {
		cand := filepath.Join(d, filepath.FromSlash(rel))
		if isExecutableFile(cand) {
			return cand
		}
	}
	return ""
}

func (m *Manager) resolveCache() (string, bool) {
	st, err := m.State()
	if err != nil {
		return "", false
	}
	for _, ver := range []string{st.Current, st.Previous} {
		if ver == "" {
			continue
		}
		rec, ok := st.Installed[ver]
		if !ok || rec.ProtocolVersion != m.cfg.ProtocolVersion {
			continue
		}
		cand := m.versionHelperPath(ver, rec.HelperRelPath)
		if isExecutableFile(cand) {
			return cand, true
		}
	}
	return "", false
}

// State reads the current persisted cache state. Returns an empty CacheState if
// state.json does not exist yet.
func (m *Manager) State() (CacheState, error) {
	if m.cfg.CacheDir == "" {
		return CacheState{}, errors.New("runtime: cache dir is not configured")
	}
	raw, err := os.ReadFile(filepath.Join(m.cfg.CacheDir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return CacheState{Installed: map[string]InstalledRelease{}}, nil
	}
	if err != nil {
		return CacheState{}, fmt.Errorf("runtime: read state: %w", err)
	}
	var st CacheState
	if err := json.Unmarshal(raw, &st); err != nil {
		return CacheState{}, fmt.Errorf("runtime: decode state: %w", err)
	}
	if st.Installed == nil {
		st.Installed = map[string]InstalledRelease{}
	}
	return st, nil
}

// Install fetches a signed manifest from manifestURL, verifies its Ed25519
// signature, selects the compatible release, verifies the archive SHA-256,
// extracts atomically into the versioned cache, and retains the previous
// working version for rollback.
func (m *Manager) Install(ctx context.Context, manifestURL string) (*InstallResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, fmt.Errorf("runtime: build manifest request: %w", err)
	}
	resp, err := m.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("runtime: fetch manifest: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("runtime: fetch manifest: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("runtime: read manifest: %w", err)
	}
	return m.InstallFromManifest(ctx, raw)
}

// InstallFromManifest performs the verified atomic install given raw signed manifest bytes.
func (m *Manager) InstallFromManifest(ctx context.Context, signedManifest []byte) (*InstallResult, error) {
	if m.cfg.DisableCache || m.cfg.CacheDir == "" {
		return nil, errors.New("runtime: cache is disabled")
	}
	manifest, err := VerifyManifest(signedManifest, m.cfg.TrustedKeys)
	if err != nil {
		return nil, err
	}
	rel, err := manifest.Select(m.cfg.Platform, m.cfg.Arch, m.cfg.ProtocolVersion)
	if err != nil {
		return nil, err
	}

	st, err := m.State()
	if err != nil {
		return nil, err
	}

	// Reuse if this exact version + checksum is already installed and intact.
	if rec, ok := st.Installed[rel.Version]; ok &&
		strings.EqualFold(rec.ArchiveSHA256, rel.ArchiveSHA256) &&
		rec.ProtocolVersion == rel.ProtocolVersion {
		helperPath := m.versionHelperPath(rel.Version, rec.HelperRelPath)
		if isExecutableFile(helperPath) {
			if st.Current != rel.Version {
				if st.Current != "" {
					st.Previous = st.Current
				}
				st.Current = rel.Version
				if err := m.writeState(st); err != nil {
					return nil, err
				}
			}
			return &InstallResult{
				Release:    *rel,
				HelperPath: helperPath,
				Reused:     true,
			}, nil
		}
	}

	versionsDir := filepath.Join(m.cfg.CacheDir, "versions")
	stagingDir := filepath.Join(m.cfg.CacheDir, "staging")
	if err := os.MkdirAll(versionsDir, 0o755); err != nil {
		return nil, fmt.Errorf("runtime: mkdir versions: %w", err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return nil, fmt.Errorf("runtime: mkdir staging: %w", err)
	}

	workDir, err := os.MkdirTemp(stagingDir, "install-*")
	if err != nil {
		return nil, fmt.Errorf("runtime: create staging dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	archivePath := filepath.Join(workDir, "runtime.tar.gz")
	if err := m.downloadAndVerify(ctx, rel, archivePath); err != nil {
		return nil, err
	}

	extractDir := filepath.Join(workDir, "extracted")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return nil, fmt.Errorf("runtime: mkdir extract: %w", err)
	}
	if err := extractTarGz(archivePath, extractDir); err != nil {
		return nil, err
	}

	stagedHelper := filepath.Join(extractDir, filepath.FromSlash(rel.HelperRelPath))
	if !isExecutableFile(stagedHelper) {
		return nil, fmt.Errorf("runtime: extracted archive missing executable helper %q", rel.HelperRelPath)
	}

	destDir := filepath.Join(versionsDir, rel.Version)
	if _, err := os.Stat(destDir); err == nil {
		// Broken or older copy of same version name: replace atomically via backup.
		oldTmp := filepath.Join(workDir, "replaced")
		if err := os.Rename(destDir, oldTmp); err != nil {
			return nil, fmt.Errorf("runtime: replace existing version dir: %w", err)
		}
	}
	if err := os.Rename(extractDir, destDir); err != nil {
		return nil, fmt.Errorf("runtime: atomic promote %s: %w", rel.Version, err)
	}

	if st.Current != "" && st.Current != rel.Version {
		st.Previous = st.Current
	}
	st.Current = rel.Version
	st.Installed[rel.Version] = InstalledRelease{
		Version:         rel.Version,
		CEFVersion:      rel.CEFVersion,
		ProtocolVersion: rel.ProtocolVersion,
		ArchiveSHA256:   strings.ToLower(rel.ArchiveSHA256),
		HelperRelPath:   rel.HelperRelPath,
		InstalledAt:     time.Now().UTC().Format(time.RFC3339),
	}
	if err := m.writeState(st); err != nil {
		return nil, err
	}

	return &InstallResult{
		Release:    *rel,
		HelperPath: m.versionHelperPath(rel.Version, rel.HelperRelPath),
		Reused:     false,
	}, nil
}

// Rollback switches the active runtime back to the previously working version.
func (m *Manager) Rollback() error {
	st, err := m.State()
	if err != nil {
		return err
	}
	if st.Previous == "" {
		return ErrNoRollbackVersion
	}
	rec, ok := st.Installed[st.Previous]
	if !ok || !isExecutableFile(m.versionHelperPath(st.Previous, rec.HelperRelPath)) {
		return fmt.Errorf("%w: %q is missing or damaged", ErrNoRollbackVersion, st.Previous)
	}
	st.Current, st.Previous = st.Previous, st.Current
	return m.writeState(st)
}

// Prune removes unreferenced cached versions (keeping Current and Previous)
// and cleans up any leftover staging directories.
func (m *Manager) Prune() ([]string, error) {
	st, err := m.State()
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	if st.Current != "" {
		keep[st.Current] = true
	}
	if st.Previous != "" {
		keep[st.Previous] = true
	}

	var removed []string
	versionsDir := filepath.Join(m.cfg.CacheDir, "versions")
	entries, err := os.ReadDir(versionsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("runtime: read versions dir: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if keep[name] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(versionsDir, name)); err != nil {
			return removed, fmt.Errorf("runtime: remove old version %q: %w", name, err)
		}
		delete(st.Installed, name)
		removed = append(removed, name)
	}

	// Clean any stale staging artifacts.
	stagingDir := filepath.Join(m.cfg.CacheDir, "staging")
	if sEntries, err := os.ReadDir(stagingDir); err == nil {
		for _, e := range sEntries {
			_ = os.RemoveAll(filepath.Join(stagingDir, e.Name()))
		}
	}

	if len(removed) > 0 {
		if err := m.writeState(st); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

func (m *Manager) versionHelperPath(version, relPath string) string {
	return filepath.Join(m.cfg.CacheDir, "versions", version, filepath.FromSlash(relPath))
}

func (m *Manager) writeState(st CacheState) error {
	if err := os.MkdirAll(m.cfg.CacheDir, 0o755); err != nil {
		return fmt.Errorf("runtime: mkdir cache: %w", err)
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("runtime: marshal state: %w", err)
	}
	raw = append(raw, '\n')
	tmp := filepath.Join(m.cfg.CacheDir, fmt.Sprintf("state.json.tmp.%d", os.Getpid()))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("runtime: open state tmp: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("runtime: write state tmp: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("runtime: sync state tmp: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("runtime: close state tmp: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(m.cfg.CacheDir, "state.json")); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("runtime: commit state.json: %w", err)
	}
	return nil
}

func (m *Manager) downloadAndVerify(ctx context.Context, rel *Release, dstPath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.ArchiveURL, nil)
	if err != nil {
		return fmt.Errorf("runtime: build archive request: %w", err)
	}
	resp, err := m.cfg.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("runtime: download archive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("runtime: download archive: HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("runtime: create archive file: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	closeErr := f.Close()
	if err != nil {
		return fmt.Errorf("runtime: write archive: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("runtime: close archive: %w", closeErr)
	}
	if rel.ArchiveSize > 0 && n != rel.ArchiveSize {
		return fmt.Errorf("%w: got %d bytes, expected %d", ErrChecksumMismatch, n, rel.ArchiveSize)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, rel.ArchiveSHA256) {
		return fmt.Errorf("%w: got sha256 %s, expected %s", ErrChecksumMismatch, got, rel.ArchiveSHA256)
	}
	return nil
}

func extractTarGz(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("runtime: open archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("runtime: open gzip: %w", err)
	}
	defer gz.Close()

	cleanRoot := filepath.Clean(destDir)
	rootPrefix := cleanRoot + string(os.PathSeparator)

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("runtime: read tar: %w", err)
		}
		if hdr.Name == "" || hdr.Name == "." || hdr.Name == "./" {
			continue
		}
		target := filepath.Join(cleanRoot, filepath.Clean(hdr.Name))
		if target != cleanRoot && !strings.HasPrefix(target, rootPrefix) {
			return fmt.Errorf("runtime: archive path escapes destination: %q", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)&0o777|0o700); err != nil {
				return fmt.Errorf("runtime: mkdir %q: %w", hdr.Name, err)
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("runtime: mkdir parent %q: %w", hdr.Name, err)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return fmt.Errorf("runtime: create %q: %w", hdr.Name, err)
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return fmt.Errorf("runtime: extract %q: %w", hdr.Name, err)
			}
			if err := out.Close(); err != nil {
				return fmt.Errorf("runtime: close %q: %w", hdr.Name, err)
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("runtime: mkdir parent %q: %w", hdr.Name, err)
			}
			if filepath.IsAbs(hdr.Linkname) {
				return fmt.Errorf("runtime: absolute symlink not allowed: %q -> %q", hdr.Name, hdr.Linkname)
			}
			resolved := filepath.Join(filepath.Dir(target), hdr.Linkname)
			if resolved != cleanRoot && !strings.HasPrefix(resolved, rootPrefix) {
				return fmt.Errorf("runtime: symlink escapes destination: %q -> %q", hdr.Name, hdr.Linkname)
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return fmt.Errorf("runtime: symlink %q: %w", hdr.Name, err)
			}
		case tar.TypeLink:
			linkTarget := filepath.Join(cleanRoot, filepath.Clean(hdr.Linkname))
			if linkTarget != cleanRoot && !strings.HasPrefix(linkTarget, rootPrefix) {
				return fmt.Errorf("runtime: hardlink escapes destination: %q -> %q", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("runtime: mkdir parent %q: %w", hdr.Name, err)
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				return fmt.Errorf("runtime: hardlink %q: %w", hdr.Name, err)
			}
		}
	}
	return nil
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}
