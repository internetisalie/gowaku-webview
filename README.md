# gowaku-webview

Reusable offscreen Chromium (CEF) WebView add-on for [Gowaku](https://github.com/bankai-tensei/gowaku) with `CGO_ENABLED=0`.

## Architecture

- **Go host (`github.com/internetisalie/gowaku-webview`):** pure Go (`CGO_ENABLED=0`), encodes/decodes the versioned Protobuf v1 control protocol using `github.com/VictoriaMetrics/easyproto`, and reads raw BGRA frames on a dedicated binary pipe (`fd 3`).
- **Native helper (`helper/cef/main.c`):** links against the pinned prebuilt CEF C API and `nanopb` (`-DPB_ENABLE_MALLOC`). One helper process per session.
- **Protocol spec:** [docs/protocol.md](docs/protocol.md) and [proto/webview.proto](proto/webview.proto).
- **Keyboard:** a focused `WebView` forwards the keys it maps to the page; the keys in `WebView.PassKeys` (nil by default) it leaves unhandled, so they reach the focus targets above it, as Escape reaches a dialog.
- **Content sizing:** a `WebView` with `Sizing: ContentHeight` takes the page's measured height up to `MaxHeight`, 0 for none. The height is the root element's, which holds the margins of the body's first and last children where they collapse through it, so an uncapped page never scrolls inside its view. A new `MaxHeight`, or `Controller.SetMaxHeight`, resizes the browser viewport to the latest measurement under the new cap at once.
- **Delivery:** a `WebView` takes frames, events and heights on the UI goroutine through its State's `Poster`, so it renders under `gowakutest` as it does under `gowaku.Run`.
- **Harness (`examples/two-views/`):** standalone Gowaku module consuming `github.com/internetisalie/gowaku-webview` to exercise two independent, resizable views and clean shutdown.

## Build and verify (Linux amd64)

```sh
make test            # Go unit tests (codec, protocol version rejection, stale-frame dropping)
make build           # Downloads pinned CEF + nanopb, builds C helper + two-views harness
make check-two-views # Runs Milestone 1 Xvfb Go integration test
```

## Runtime releases

Each `v*` tag publishes a GitHub release carrying the prebuilt CEF runtime (the helper plus the
pinned CEF binaries, `LICENSE.txt` and `CREDITS.html`) for each supported platform. Each
platform's runner builds its archive natively with `make package-runtime` and publishes it with
GoReleaser (`.goreleaser.yaml`):

| platform | archive | checksums |
|---|---|---|
| Linux amd64 | `gowaku-webview-runtime-linux-amd64.tar.gz` | `checksums-linux-amd64.txt` |
| macOS arm64 | `gowaku-webview-runtime-darwin-arm64.tar.gz` | `checksums-darwin-arm64.txt` |

Each checksums file holds the SHA-256 of its platform's archive, in `sha256sum -c` format.
Archives are unsigned and carry no manifest.
