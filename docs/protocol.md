# Gowaku WebView IPC Protocol (v1)

This document defines the wire protocol between the `CGO_ENABLED=0` Go host (`github.com/internetisalie/gowaku-webview`) and the native CEF helper process (`gowaku-webview-helper`).

## Design

One helper process owns one CEF browser session. Traffic is split into two channels over OS pipes created by the host:

| Channel | File descriptors | Encoding | Purpose |
| --- | --- | --- | --- |
| **Control** | `stdin` (host → helper), `stdout` (helper → host) | Length-delimited Protobuf (`proto/webview.proto`) | Handshake, navigation, resize/scale, input, lifecycle events |
| **Frames** | `fd 3` (helper → host, `ExtraFiles[0]`) | Fixed 28-byte binary header + raw pixel bytes | Offscreen `on_paint` frames without protobuf/JSON copies |
| **Diagnostics** | `stderr` (helper → host) | UTF-8 text | Helper/CEF diagnostic logs |

At startup, the helper duplicates `fd 1` for its control writer and redirects `fd 1` to `fd 2` so CEF/Chromium stdout logging cannot corrupt the control stream.

The Go host encodes/decodes Protobuf with `github.com/VictoriaMetrics/easyproto` (no `google.golang.org/protobuf` runtime). The C helper uses vendored `nanopb` (`-DPB_ENABLE_MALLOC`).

## Control channel framing

Each message on `stdin` and `stdout` is framed as:

```text
[uint32 little-endian payload_len][payload_len bytes of protobuf]
```

- Maximum control message size: `16 MiB` (`16 * 1024 * 1024`). Larger lengths are a protocol error and terminate the session.
- Host → helper payloads decode as `gowaku.webview.v1.HostMessage`.
- Helper → host payloads decode as `gowaku.webview.v1.HelperMessage`.

## Version handshake

Current protocol version: **`1`**.

1. Immediately after starting (and before `cef_initialize`), the helper sends `HelperMessage.hello` with `protocol_version = 1` and its compiled `cef_version` string.
2. The host checks `hello.protocol_version == 1`. On mismatch, the host closes the pipes, terminates the helper, and returns `ErrIncompatibleHelper`.
3. The host sends `HostMessage.init` with `protocol_version = 1`, initial logical `width` and `height`, `scale` (device scale factor, `>= 1.0`), and `cache_dir` (empty string for an ephemeral cache).
4. The helper initializes CEF, creates the windowless browser, and sends `HelperMessage.ready` (or `HelperMessage.fatal` on error).

## Generation counters and stale-frame rejection

The host maintains two monotonically increasing `uint32` counters per session:

- `size_gen`: starts at `1` in `Init`; incremented on every `Resize`.
- `nav_gen`: starts at `0`; incremented on every `LoadURL` and `LoadHTML`.

The helper echoes the latest received `size_gen` and `nav_gen` into every emitted frame header. The host discards any frame where:

- `frame.size_gen < host.size_gen` (stale size/scale after a resize),
- `frame.nav_gen < host.nav_gen` (stale content after a navigation), or
- the session is closing or closed.

## Frame channel binary format

Every frame written to `fd 3` starts with a 28-byte little-endian header:

| Offset | Type | Field | Description |
| --- | --- | --- | --- |
| 0 | `uint32` | `magic` | `0x31465747` (`"GWF1"`) |
| 4 | `uint32` | `size_gen` | Generation from `Init` / `Resize` |
| 8 | `uint32` | `nav_gen` | Generation from `LoadURL` / `LoadHTML` |
| 12 | `uint32` | `width` | Frame width in physical pixels |
| 16 | `uint32` | `height` | Frame height in physical pixels |
| 20 | `uint32` | `scale_bits` | IEEE 754 `float32` display scale factor |
| 24 | `uint32` | `pixel_format` | `1` = `BGRA8888` (`width * height * 4` bytes follow) |

Immediately after the header follow `width * height * 4` raw BGRA bytes (or, in future Milestone 3 transport extensions, a different `pixel_format` carrying an SHM descriptor).

## Input coordinate mapping

All pointer coordinates (`MouseEvent.x/y`, `WheelEvent.x/y`) are sent in **logical (CSS) pixels** relative to the widget's top-left corner (`[0, width) × [0, height)`), matching CEF's `cef_mouse_event_t` expectations regardless of `scale`.

## Shutdown

1. The host sends `HostMessage.close` and closes `stdin`.
2. The helper closes the CEF browser (`close_browser(force=1)`), waits for `on_before_close`, emits `HelperMessage.closed`, runs `cef_shutdown()`, and exits `0`.
3. On Linux, the host also sets `Pdeathsig: SIGTERM` on the helper process (and kills the process group after a bounded grace period) so no helper or Chromium subprocesses outlive the host.
