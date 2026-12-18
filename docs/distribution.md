# Runtime distribution

`gowaku-webview` publishes its pure-Go widget module separately from the platform-specific native CEF helper bundles. The Go module is tiny (`CGO_ENABLED=0`), while each CEF runtime bundle is ~375 MiB compressed (~1.5 GB unpacked) and pairs `gowaku-webview-helper` with its matching CEF libraries, subprocesses, resources, locales, and license notices.

## Helper discovery order

`runtime.Manager.Resolve()` locates a helper binary in strict precedence order:

1. **Explicit development path** (`Config.DevHelperPath` or `GOWAKU_WEBVIEW_HELPER` environment variable).
2. **Application bundle** (`Config.BundleDir`, or adjacent to `os.Executable()` in `cef-runtime/`, the executable directory, `../Helpers`, or `../Resources/cef-runtime`).
3. **Versioned runtime cache** (`~/.cache/gowaku-webview/runtimes` on Linux, `~/Library/Caches/gowaku-webview/runtimes` on macOS). `Resolve()` checks `state.json`'s `current` version and verifies that its `protocol_version` matches the Go module; if `current` is missing or damaged, it falls back to `previous`.

Pass the manager to `webview.NewController(webview.WithRuntimeManager(mgr))` so `Controller.Start` resolves the helper automatically.

## Signed manifest format

Each runtime release publishes a `manifest.json` signed with Ed25519:

```json
{
  "key_id": "release-v1",
  "signature": "<base64-ed25519-signature-over-exact-payload-bytes>",
  "payload": {
    "schema_version": 1,
    "published_at": "2026-12-18T23:50:00Z",
    "releases": [
      {
        "version": "cef-158.0.7-r1",
        "platform": "linux",
        "arch": "amd64",
        "cef_version": "158.0.7+g8900448+chromium-158.0.8127.108",
        "protocol_version": 1,
        "archive_url": "https://example.invalid/gowaku-webview-runtime-linux-amd64.tar.gz",
        "archive_sha256": "<64-hex-sha256>",
        "archive_size": 393216000,
        "helper_rel_path": "gowaku-webview-helper"
      }
    ]
  }
}
```

Use `cmd/gwv-manifest` (or `make manifest`) to generate keys, sign, and verify manifests:

```sh
go run ./cmd/gwv-manifest keygen -priv release.key -pub release.pub
make manifest MANIFEST_PRIV_KEY=release.key MANIFEST_ARCHIVE_URL=https://example.invalid/gowaku-webview-runtime-linux-amd64.tar.gz
go run ./cmd/gwv-manifest verify -pub release.pub -manifest dist/manifest.json
```

### Key rotation

`Config.TrustedKeys` is a map of `key_id -> ed25519.PublicKey`. Ship both the retiring and new public keys in an application release before signing manifests with the new `key_id`, then drop the retired key in a subsequent release.

## Atomic installation and rollback

`Manager.Install(ctx, manifestURL)` performs:

1. Ed25519 signature verification against `TrustedKeys`.
2. Selection by `(platform, arch, protocol_version)` — incompatible IPC versions fail closed with `ErrIncompatibleRuntime` before any download.
3. Reuse check — if the exact `(version, archive_sha256, protocol_version)` is already installed and intact, no download occurs.
4. Streaming download into `<CacheDir>/staging/` with simultaneous SHA-256 and byte-length verification (`ErrChecksumMismatch` aborts and removes staging files without touching the active runtime).
5. Safe `.tar.gz` extraction (rejecting `..` traversal, absolute paths, and escaping symlinks/hardlinks) and executable check on `helper_rel_path`.
6. Atomic directory promotion (`os.Rename`) into `<CacheDir>/versions/<version>/`.
7. Atomic `state.json` update (write temp file, `fsync`, `os.Rename`), moving the prior `current` version to `previous`.

Call `Manager.Rollback()` to atomically restore `previous` as `current`.

## Security updates and cadence

Because CEF bundles Chromium, runtime security updates follow Chromium's stable security releases independently of Go application releases:

- Pin a new `CEF_VER` and `CEF_SHA256` in `Makefile`, build and test with `make check-runtime`, publish the new platform archives and signed `manifest.json` with a bumped `version` (e.g. `cef-158.0.8-r1`) while keeping `protocol_version` unchanged.
- Existing applications verify and install the new runtime on next update check without rebuilding the Go binary, and retain the previous runtime for instant rollback.
- Conversely, application upgrades that keep the same `protocol_version` reuse the already-cached runtime on disk with zero re-download.

## Cache cleanup

Call `Manager.Prune()` periodically (for example, after a successful startup or runtime update). `Prune()` deletes all version directories under `<CacheDir>/versions/` except `current` and `previous`, and removes any leftover `staging/` directories from interrupted downloads.

## Redistribution and license notices

CEF is BSD-licensed and Chromium incorporates third-party open-source components (including LGPL/BSD/MIT/Apache libraries). Every packaged bundle produced by `make package` and `make package-runtime` includes:

- `LICENSE.txt` (CEF BSD license)
- `CREDITS.html` (Chromium third-party attributions)

Redistributors must keep both files alongside the runtime bundle and surface them in application About/Licenses UI where required. Note that official Spotify CEF minimal builds exclude proprietary H.264/AAC codecs by default.
