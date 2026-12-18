# Packaging and Platform Requirements

`gowaku-webview` keeps the Go host `CGO_ENABLED=0` and ships the C helper beside a matching prebuilt CEF runtime (`158.0.7+g8900448+chromium-158.0.8127.108`). End users need neither a C compiler nor CEF headers.

## Linux (amd64)

### Runtime system libraries (Debian 13 / Ubuntu 24.04+)

No development headers (`-dev`) are required to run a packaged bundle (`dist/gowaku-webview-linux-amd64.tar.gz`). Only standard desktop Chromium + Vulkan runtime libraries are needed:

- **X11 / display:** `libx11-6`, `libx11-xcb1`, `libxcursor1`, `libxrandr2`, `libxi6`, `libxinerama1`, `libxcomposite1`, `libxdamage1`, `libxfixes3`, `libxkbcommon0`
- **Vulkan / Mesa (for Gowaku):** `libvulkan1`, `mesa-vulkan-drivers`, `libgl1`, `libgbm1`, `libdrm2`
- **Chromium / CEF runtime:** `libnss3`, `libnspr4`, `libatk1.0-0`, `libatk-bridge2.0-0`, `libatspi2.0-0`, `libcups2`, `libpango-1.0-0`, `libcairo2`, `libasound2t64`, `libfontconfig1`, `fonts-dejavu-core`

### Bundle layout

```text
gowaku-webview-linux-amd64/
  two-views                      # CGO_ENABLED=0 Go host binary
  cef-runtime/
    gowaku-webview-helper        # compiled with -Wl,-rpath,$ORIGIN
    libcef.so
    chrome_100_percent.pak
    chrome_200_percent.pak
    icudtl.dat
    resources.pak
    v8_context_snapshot.bin
    locales/
    LICENSE.txt
    CREDITS.html
```

Run `make check-bundle` to build the tarball, unpack it into a fresh temp directory, and run the two-views acceptance test against the extracted bundle.

## macOS (Apple Silicon / arm64)

### Cocoa integration

On macOS, CEF requires:

1. **`NSApplication` conforming to `CrAppControlProtocol`:** `helper/cef/mac_init.m` subclasses `NSApplication` as `GowakuCEFApplication` implementing `-isHandlingSendEvent` / `-setHandlingSendEvent:` and sets `NSApplicationActivationPolicyProhibited` so the helper stays hidden from the Dock and menu bar.
2. **Per-tick `NSAutoreleasePool`:** `main.c` wraps `cef_do_message_loop_work()` in `gowaku_mac_pool_push()` / `gowaku_mac_pool_pop()` so Objective-C objects do not accumulate.
3. **Separate subprocess `.app` bundles:** CEF spawns separate helper bundles (`Renderer`, `GPU`, `Plugin`, `Alerts`) under `Contents/Frameworks/`, each with `LSBackgroundOnly = true` and `LSUIElement = true`, compiled from `helper/cef/mac_subproc.c` with `-Wl,-rpath,@executable_path/../../../../Frameworks`.

### Bundle layout

```text
GowakuWebViewHelper.app/
  Contents/
    Info.plist
    MacOS/
      GowakuWebViewHelper
    Frameworks/
      Chromium Embedded Framework.framework/
      GowakuWebViewHelper (Renderer).app/
      GowakuWebViewHelper (GPU).app/
      GowakuWebViewHelper (Plugin).app/
      GowakuWebViewHelper (Alerts).app/
```

### Signing, notarisation, and sandbox notes

- **Local development / CI:** `make helper` ad-hoc signs the subprocess bundles and outer `.app` (`codesign --force --deep --sign -`).
- **Distribution (Developer ID + notarisation):**
  - Sign inside-out (never rely solely on `--deep` for notarisation): sign `Chromium Embedded Framework.framework`, then each `GowakuWebViewHelper (<Kind>).app` with `--options runtime` and JIT/unsigned-executable-memory entitlements (`com.apple.security.cs.allow-jit`, `com.apple.security.cs.allow-unsigned-executable-memory`, `com.apple.security.cs.disable-library-validation` if needed), then sign `GowakuWebViewHelper.app`.
  - Submit the outer archive/DMG via `xcrun notarytool submit --wait` and staple with `xcrun stapler staple`.
- **App Sandbox:** Chromium's multi-process sandbox conflicts with macOS App Sandbox unless CEF is built/entitled with Mach-lookup exceptions; outside the Mac App Store (Developer ID + hardened runtime), `no_sandbox = 1` with hardened runtime + JIT entitlement is the standard CEF configuration.

## Retina / HiDPI scaling

- `webview.WebView` reads `basic.MediaQueryOf(ctx).Scale` automatically (or uses an explicit `WebView.Scale`) and forwards `(width, height, scale)` in `Init` and `Resize`.
- `helper/cef/main.c` returns `device_scale_factor = scale` from `get_screen_info` and triggers `notify_screen_info_changed()` + `was_resized()` whenever `scale` changes across displays.
- All pointer coordinates (`MouseEvent.x/y`, `WheelEvent.x/y`) remain in logical (CSS) pixels, matching CEF's `cef_mouse_event_t` regardless of `scale`.
- Verified by `TestHiDPIScalingAndInput` (renders at `2.0x`, verifies physical `2W × 2H` frame and `window.devicePixelRatio === 2`, verifies logical click hit-testing, and dynamically resizes `2.0 → 1.0`).
