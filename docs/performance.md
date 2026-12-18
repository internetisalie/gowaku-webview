# Performance and Frame Transport Measurements

Measured on Debian 13 (Linux amd64, Xvfb + Mesa software Vulkan, CEF `158.0.7+g8900448+chromium-158.0.8127.108`, `CGO_ENABLED=0` Go host) via `RUN_BENCHMARKS=1 go test -v -tags integration -run TestPhase3Benchmarks .`.

## Transport modes compared

1. **`PipeFull` (`TransportPipeFull`, baseline):** Full BGRA frame written over `fd 3` pipe on every `on_paint`.
2. **`PipeDirty` (`TransportPipeDirty`):** Only CEF's `dirty_rects` pixels written over `fd 3` pipe and composited onto the host's retained `*image.RGBA`.
3. **`SHMDirty` (`TransportSHMDirty`):** Double-buffered POSIX shared memory (`shm_open` + `mmap` in `/dev/shm`, 32 MiB = two 16 MiB slots). Helper copies only dirty rects into the active SHM slot and sends a 52-byte header + rect list over `fd 3` (zero pixel bytes on the pipe). Falls back cleanly to `PipeFull` if SHM is unavailable or a frame exceeds the slot size.

All three modes use a **1-slot bounded coalescing buffer** on the Go host so a slow UI never blocks CEF's `on_paint` and memory stays bounded.

## Results (60 Hz target)

| Scenario | Physical pixels | Transport | Sustained FPS | Pipe Bandwidth (MiB/s) | Dropped Frames | Click → Paint Latency |
| --- | --- | --- | ---: | ---: | ---: | ---: |
| `1280×720 @ 1×` small dirty (80×80) | 1280×720 | `PipeFull` | 119.9 | 421.67 | 0 | 14 ms |
| `1280×720 @ 1×` small dirty (80×80) | 1280×720 | `PipeDirty` | 60.0 | 1.47 | 0 | 7 ms |
| `1280×720 @ 1×` small dirty (80×80) | 1280×720 | `SHMDirty` | 60.0 | **0.00** | 0 | **7 ms** |
| `1920×1080 @ 1×` small dirty (80×80) | 1920×1080 | `PipeFull` | 60.0 | 474.52 | 0 | 15 ms |
| `1920×1080 @ 1×` small dirty (80×80) | 1920×1080 | `PipeDirty` | 60.0 | 1.47 | 0 | 17 ms |
| `1920×1080 @ 1×` small dirty (80×80) | 1920×1080 | `SHMDirty` | 60.0 | **0.00** | 0 | **16 ms** |
| `1920×1080 @ 1×` full-screen animation | 1920×1080 | `PipeFull` | 120.0 | 949.22 | 0 | 17 ms |
| `1920×1080 @ 1×` full-screen animation | 1920×1080 | `PipeDirty` | 60.0 | 474.41 | 0 | 15 ms |
| `1920×1080 @ 1×` full-screen animation | 1920×1080 | `SHMDirty` | 60.0 | **0.00** | 0 | **14 ms** |
| `1280×720 @ 2×` (Retina) small dirty | 2560×1440 | `PipeFull` | 60.0 | 843.74 | 0 | 16 ms |
| `1280×720 @ 2×` (Retina) small dirty | 2560×1440 | `PipeDirty` | 60.0 | 5.86 | 0 | 20 ms |
| `1280×720 @ 2×` (Retina) small dirty | 2560×1440 | `SHMDirty` | 60.0 | **0.00** | 0 | **18 ms** |

## Recommendation

- **Production transport:** Use **`SHMDirty`** on Linux (and POSIX SHM on macOS) as the primary transport, with **`PipeDirty`** as the automatic fallback whenever SHM is unavailable or a frame exceeds the SHM slot size.
- `SHMDirty` eliminates up to **949 MiB/s** of kernel pipe copies on full-screen 1080p animation (down to ~3 KB/s of metadata) while sustaining 60 FPS and **7–18 ms** click-to-paint latency.
- **Hidden views:** `Controller.SetHidden(true)` calls CEF `was_hidden(1)` and pauses `requestAnimationFrame` painting (0 frames painted while hidden, immediate resume on `SetHidden(false)`).
- **Crash recovery & cycles:** Verified forced `SIGKILL` recovery (`EventCrashed` + `Controller.Recover`) and 5 repeated open/close cycles with zero leaked helper/Chromium processes.
