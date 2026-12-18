# gowaku-webview

Reusable offscreen Chromium (CEF) WebView add-on for [Gowaku](https://github.com/bankai-tensei/gowaku) with `CGO_ENABLED=0`.

## Architecture

- **Go host (`github.com/internetisalie/gowaku-webview`):** pure Go (`CGO_ENABLED=0`), encodes/decodes the versioned Protobuf v1 control protocol using `github.com/VictoriaMetrics/easyproto`, and reads raw BGRA frames on a dedicated binary pipe (`fd 3`).
- **Native helper (`helper/cef/main.c`):** links against the pinned prebuilt CEF C API and vendored `nanopb` (`-DPB_ENABLE_MALLOC`). One helper process per session.
- **Protocol spec:** [docs/protocol.md](docs/protocol.md) and [proto/webview.proto](proto/webview.proto).
- **Harness (`examples/two-views/`):** standalone Gowaku module consuming `github.com/internetisalie/gowaku-webview` to exercise two independent, resizable views and clean shutdown.

## Build and verify (Linux amd64)

```sh
make test            # Go unit tests (codec, protocol version rejection, stale-frame dropping)
make build           # Downloads pinned CEF + nanopb, builds C helper + two-views harness
make check-two-views # Runs Milestone 1 Xvfb acceptance check
```
