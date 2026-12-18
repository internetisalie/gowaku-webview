// Package runtime manages discovery, cryptographic verification, atomic
// installation, rollback, and cleanup of platform-specific CEF helper bundles.
package runtime

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/internetisalie/gowaku-webview/internal/proto"
)

const (
	// ManifestSchemaVersion is the supported signed runtime manifest schema.
	ManifestSchemaVersion = 1
	// ProtocolVersion is the IPC protocol version expected by this Go module.
	ProtocolVersion = proto.ProtocolVersion
)

var (
	// ErrInvalidSignature indicates the manifest Ed25519 signature did not verify.
	ErrInvalidSignature = errors.New("runtime: invalid manifest signature")
	// ErrUnknownKey indicates the manifest was signed by an untrusted key ID.
	ErrUnknownKey = errors.New("runtime: unknown signing key")
	// ErrUnsupportedSchema indicates the manifest schema version is not supported.
	ErrUnsupportedSchema = errors.New("runtime: unsupported manifest schema version")
	// ErrIncompatibleRuntime indicates no release matches platform, arch, and IPC protocol version.
	ErrIncompatibleRuntime = errors.New("runtime: no compatible release in manifest")
	// ErrChecksumMismatch indicates a downloaded archive failed SHA-256 or size verification.
	ErrChecksumMismatch = errors.New("runtime: archive checksum or size mismatch")
	// ErrRuntimeNotFound indicates no helper binary could be located via dev path, bundle, or cache.
	ErrRuntimeNotFound = errors.New("runtime: helper binary not found")
	// ErrNoRollbackVersion indicates no previous working runtime version is available for rollback.
	ErrNoRollbackVersion = errors.New("runtime: no previous version available for rollback")
)

// Manifest lists platform-specific CEF helper bundles published for a release.
type Manifest struct {
	SchemaVersion int       `json:"schema_version"`
	PublishedAt   string    `json:"published_at"`
	Releases      []Release `json:"releases"`
}

// Release describes a single platform/arch CEF runtime archive.
type Release struct {
	Version         string `json:"version"`
	Platform        string `json:"platform"`
	Arch            string `json:"arch"`
	CEFVersion      string `json:"cef_version"`
	ProtocolVersion uint32 `json:"protocol_version"`
	ArchiveURL      string `json:"archive_url"`
	ArchiveSHA256   string `json:"archive_sha256"`
	ArchiveSize     int64  `json:"archive_size"`
	HelperRelPath   string `json:"helper_rel_path"`
}

// SignedManifest wraps a canonical Manifest JSON payload with an Ed25519 signature.
type SignedManifest struct {
	KeyID     string          `json:"key_id"`
	Signature string          `json:"signature"`
	Payload   json.RawMessage `json:"payload"`
}

// SignManifest marshals m and signs the exact payload bytes with priv.
func SignManifest(m Manifest, priv ed25519.PrivateKey, keyID string) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("runtime: invalid ed25519 private key length %d", len(priv))
	}
	if keyID == "" {
		return nil, errors.New("runtime: key_id is required")
	}
	if m.SchemaVersion == 0 {
		m.SchemaVersion = ManifestSchemaVersion
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("runtime: marshal manifest: %w", err)
	}
	sig := ed25519.Sign(priv, payload)
	env := SignedManifest{
		KeyID:     keyID,
		Signature: base64.StdEncoding.EncodeToString(sig),
		Payload:   json.RawMessage(payload),
	}
	return json.MarshalIndent(env, "", "  ")
}

// VerifyManifest verifies the Ed25519 signature on raw against trustedKeys and
// returns the decoded Manifest.
func VerifyManifest(raw []byte, trustedKeys map[string]ed25519.PublicKey) (*Manifest, error) {
	var env SignedManifest
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("runtime: decode signed manifest: %w", err)
	}
	pub, ok := trustedKeys[env.KeyID]
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: %q", ErrUnknownKey, env.KeyID)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, ErrInvalidSignature
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, env.Payload); err != nil {
		return nil, fmt.Errorf("runtime: compact manifest payload: %w", err)
	}
	if compact.Len() == 0 || !ed25519.Verify(pub, compact.Bytes(), sig) {
		return nil, ErrInvalidSignature
	}
	var m Manifest
	if err := json.Unmarshal(env.Payload, &m); err != nil {
		return nil, fmt.Errorf("runtime: decode manifest payload: %w", err)
	}
	if m.SchemaVersion != ManifestSchemaVersion {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedSchema, m.SchemaVersion)
	}
	return &m, nil
}

// Select finds the first release matching platform, arch, and exact protocolVersion.
func (m *Manifest) Select(platform, arch string, protocolVersion uint32) (*Release, error) {
	var foundPlatform bool
	for i := range m.Releases {
		r := &m.Releases[i]
		if r.Platform != platform || r.Arch != arch {
			continue
		}
		foundPlatform = true
		if r.ProtocolVersion != protocolVersion {
			continue
		}
		if err := validateRelease(r); err != nil {
			return nil, err
		}
		cp := *r
		return &cp, nil
	}
	if foundPlatform {
		return nil, fmt.Errorf("%w: %s/%s found, but none match protocol v%d",
			ErrIncompatibleRuntime, platform, arch, protocolVersion)
	}
	return nil, fmt.Errorf("%w: no release for %s/%s (protocol v%d)",
		ErrIncompatibleRuntime, platform, arch, protocolVersion)
}

func validateRelease(r *Release) error {
	if r.Version == "" || strings.ContainsAny(r.Version, "/\\") || r.Version == "." || r.Version == ".." {
		return fmt.Errorf("runtime: invalid release version %q", r.Version)
	}
	if r.ArchiveURL == "" {
		return fmt.Errorf("runtime: release %q missing archive_url", r.Version)
	}
	sum := strings.ToLower(strings.TrimSpace(r.ArchiveSHA256))
	if len(sum) != 64 {
		return fmt.Errorf("runtime: release %q invalid sha256 length", r.Version)
	}
	if _, err := hex.DecodeString(sum); err != nil {
		return fmt.Errorf("runtime: release %q invalid sha256 hex: %w", r.Version, err)
	}
	if r.HelperRelPath == "" || strings.HasPrefix(r.HelperRelPath, "/") || strings.Contains(r.HelperRelPath, "..") {
		return fmt.Errorf("runtime: release %q invalid helper_rel_path %q", r.Version, r.HelperRelPath)
	}
	return nil
}

// DefaultHelperRelPath returns the conventional helper path inside a runtime bundle.
func DefaultHelperRelPath(platform string) string {
	if platform == "darwin" {
		return "gowaku-webview-helper.app/Contents/MacOS/gowaku-webview-helper"
	}
	return "gowaku-webview-helper"
}
