// Command gwv-manifest generates Ed25519 keypairs and signs or verifies
// gowaku-webview runtime distribution manifests.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	wvruntime "github.com/internetisalie/gowaku-webview/runtime"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = cmdKeygen(os.Args[2:])
	case "sign":
		err = cmdSign(os.Args[2:])
	case "verify":
		err = cmdVerify(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "gwv-manifest: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: gwv-manifest <keygen|sign|verify> [flags]")
}

func cmdKeygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	privPath := fs.String("priv", "release.key", "output path for base64 Ed25519 private key")
	pubPath := fs.String("pub", "release.pub", "output path for base64 Ed25519 public key")
	_ = fs.Parse(args)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*privPath, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(*pubPath, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s and %s\n", *privPath, *pubPath)
	return nil
}

func cmdSign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	privPath := fs.String("priv", "", "path to base64 Ed25519 private key")
	keyID := fs.String("key-id", "release-v1", "signing key identifier")
	version := fs.String("version", "", "runtime release version (e.g. cef-158.0.7-r1)")
	platform := fs.String("platform", "linux", "target GOOS (linux, darwin)")
	arch := fs.String("arch", "amd64", "target GOARCH (amd64, arm64)")
	cefVersion := fs.String("cef-version", "", "pinned CEF version string")
	protoVer := fs.Uint("protocol-version", uint(wvruntime.ProtocolVersion), "IPC protocol version")
	archivePath := fs.String("archive", "", "local path to .tar.gz archive to hash")
	archiveURL := fs.String("url", "", "download URL for the archive")
	helperRel := fs.String("helper-rel", "", "relative path to helper inside archive (defaults by platform)")
	outPath := fs.String("out", "manifest.json", "output path for signed manifest")
	_ = fs.Parse(args)

	if *privPath == "" || *version == "" || *archivePath == "" || *archiveURL == "" {
		return fmt.Errorf("-priv, -version, -archive, and -url are required")
	}
	privBytes, err := readBase64Key(*privPath, ed25519.PrivateKeySize)
	if err != nil {
		return err
	}
	sum, size, err := hashFile(*archivePath)
	if err != nil {
		return err
	}
	relPath := *helperRel
	if relPath == "" {
		relPath = wvruntime.DefaultHelperRelPath(*platform)
	}
	m := wvruntime.Manifest{
		SchemaVersion: wvruntime.ManifestSchemaVersion,
		PublishedAt:   time.Now().UTC().Format(time.RFC3339),
		Releases: []wvruntime.Release{
			{
				Version:         *version,
				Platform:        *platform,
				Arch:            *arch,
				CEFVersion:      *cefVersion,
				ProtocolVersion: uint32(*protoVer),
				ArchiveURL:      *archiveURL,
				ArchiveSHA256:   sum,
				ArchiveSize:     size,
				HelperRelPath:   relPath,
			},
		},
	}
	signed, err := wvruntime.SignManifest(m, ed25519.PrivateKey(privBytes), *keyID)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*outPath, append(signed, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("signed %s (sha256=%s size=%d)\n", *outPath, sum, size)
	return nil
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	pubPath := fs.String("pub", "", "path to base64 Ed25519 public key")
	keyID := fs.String("key-id", "release-v1", "signing key identifier")
	manifestPath := fs.String("manifest", "manifest.json", "path to signed manifest")
	_ = fs.Parse(args)

	if *pubPath == "" {
		return fmt.Errorf("-pub is required")
	}
	pubBytes, err := readBase64Key(*pubPath, ed25519.PublicKeySize)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*manifestPath)
	if err != nil {
		return err
	}
	m, err := wvruntime.VerifyManifest(raw, map[string]ed25519.PublicKey{
		*keyID: ed25519.PublicKey(pubBytes),
	})
	if err != nil {
		return err
	}
	fmt.Printf("verified %s: schema=%d releases=%d\n", *manifestPath, m.SchemaVersion, len(m.Releases))
	return nil
}

func readBase64Key(path string, expectedLen int) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoded, err := base64.StdEncoding.DecodeString(string(trimBytes(raw)))
	if err != nil {
		return nil, err
	}
	if len(decoded) != expectedLen {
		return nil, fmt.Errorf("unexpected key length %d (expected %d)", len(decoded), expectedLen)
	}
	return decoded, nil
}

func trimBytes(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ' || b[len(b)-1] == '\t') {
		b = b[:len(b)-1]
	}
	return b
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
