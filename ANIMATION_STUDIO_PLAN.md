# Animation Studio Implementation Plan (`ffarm-zoom`)

Detailed implementation plan for adding keyframe-based fractal animation, camera smooth auto-focus, anti-jitter rendering, coloring parameter interpolation, source gradient morphing, and video/frame-sequence export to `ffarm-zoom`.

---

## 1. Core Design Goals & Anti-Jitter Math

Standard linear interpolation breaks down on deep fractal zooms. The Animation Studio addresses camera drift, octave popping, and sub-pixel shimmer directly in the engine.

### A. Smooth Fractal Camera (`cx`, `cy`, `zoom`) + Hyperbolic Auto-Focus

1. **Log-Space Zoom Interpolation**
   - Zoom is interpolated in log space:
     $$\ell(t) = \ln(\text{zoom}(t)), \qquad \text{zoom}(t) = e^{\ell(t)}$$
   - This produces constant apparent optical zoom velocity across arbitrary depth (`1×` → `10¹²×`).

2. **Scale-Coupled Hyperbolic Auto-Focus (Van Wijk–Nuij)**
   - Linearly interpolating `(cx, cy)` while zooming exponentially causes the target feature to drift off-screen and whip back sharply during the final frames.
   - Coupling center motion to the viewport span $s(t) = 1/\text{zoom}(t)$ prevents drift:
     $$w(t) = \frac{s_0 - s(t)}{s_0 - s_1}, \qquad c(t) = c_0 + w(t)\,(c_1 - c_0)$$
   - When zooming in ($s_1 \ll s_0$), the camera glides onto the target early while zoomed out, then locks steadily on center as zoom deepens.
   - When $|\ell_1 - \ell_0| \approx 0$ (pure pan at nearly constant zoom), $w(t)$ smoothly falls back to the segment's easing curve.
   - Across 3+ keyframes, **Catmull-Rom / PCHIP spline tangents** smooth transitions so there are no velocity kinks at intermediate keyframes.

3. **Smart Detail Auto-Focus Probe (Keyframe Assist)**
   - A `FindFocusPoint(vp, probeSize)` helper probes a coarse `32×32` local gradient-energy grid around `(cx, cy)` so a keyframe target can be snapped onto the highest-detail fractal structure rather than drifting into a flat region.

### B. Anti-Jitter Rendering Pipeline (`internal/farm`)

1. **Fractional Plasma LOD Cross-Fade (No Octave Popping)**
   - Currently `TargetFractalLevel` in `internal/farm/zoom.go` selects an integer `level = ceil(log2(density))`, causing a single-frame texture pop whenever zoom crosses a power of 2.
   - Replace integer `fractalLevel` with continuous `fractalLOD float64` in `internal/farm/fractal_plasma.go`:
     - Sample `lo = floor(lod)` and `hi = min(lo + 1, 48)` (note `lo` is already the cached parent tile of `hi`).
     - Blend with `smoothstep(lod - lo)` so newly subdivided diamond-square octaves fade in smoothly without popping.
     - Preserve bit-for-bit identical behavior when `frac == 0` (static renders).

2. **Optional `2×2` Supersampling (`SSAA`)**
   - Eliminates sub-pixel shimmering along hard `switch`/`gswitch` edges, thin stripes, and high-frequency `bump` normals during camera motion.

3. **Deterministic Per-Frame Reuse**
   - Every frame evaluates through the same prepared `ZoomPlan` with a fresh deterministic dither state and per-frame `ContinuousSource` override, reusing the `fractalPlasma` tile cache across consecutive frames instead of rebuilding `256×256` base grids per frame.

### C. Coloring Algorithm Interpolation (`Cycles`, `Phase`, `Relief`)

- **Cycles & Relief:** Smoothly interpolated along the segment easing/spline curve.
- **Unwrapped Phase + Continuous Drift:** Keyframe `phase` is stored unwrapped (e.g., `0.0 → 4.0` for 4 smooth full palette rotations), combined with an optional global **phase drift rate** (`cycles/sec`).
- **Cross-Fade Across Mode / Palette Changes:** If adjacent keyframes use different colorizer modes or palettes (e.g., `ultra` → `fire`, or `palette` → `bump`), both colorizers are applied to the same `raw []float64` filter output buffer and smoothly blended — avoiding hard cuts and avoiding evaluating the filter tree twice.

### D. Source Gradient & Mandelbrot Interpolation

- **Palette / Color Stop Morphing (`GradientSpec`):**
  - Even when Keyframe A has 3 stops and Keyframe B has 6 stops, compute the **sorted union** of all stop positions in `[0, 1]`, evaluate both gradients at each union position, and smoothly interpolate the resulting stop RGBs so any palette morphs seamlessly into any other.
- **Angle:** Shortest-arc angular interpolation by default (preventing jumps across `350° → 10°`), plus support for continuous multi-turn spin (`GradSpinDeg`, deg/sec).
- **Scale & Center:** Log-space scale interpolation (clamped `>= 0.1`) and smooth center interpolation.
- **Style / Source-Mode Cross-Fade:** A `BlendedSource{A, B, Alpha}` implementing `ContinuousSource` smoothly cross-fades across different gradient styles (`linear` → `diamond`) or across source types (`Gradient` ↔ `Mandelbrot` ↔ `Image`) while remaining resolution-independent.
- **Mandelbrot Source Parameters:** Smoothly interpolates `cx`, `cy`, log(`scale`), `juliaRe`, `juliaIm`, `maxIter`, `cycles`, and `phase`.

---

## 2. File & Module Breakdown

### Phase 1: Engine Enhancements (`internal/farm/`)

- **`internal/farm/fractal_plasma.go`**
  - Add continuous `fractalLOD float64` cross-fade between `floor(lod)` and `ceil(lod)` using `smoothstep`.
  - Keep exact integer behavior when `frac == 0`.
- **`internal/farm/source.go`**
  - Add `BlendedSource` implementing `ContinuousSource`.
  - Add `InterpolateGradient(a, b GradientSpec, t float64) (ContinuousSource, GradientSpec)` supporting stop-union morphing, shortest-arc angle interpolation, and log-scale interpolation.
- **`internal/farm/colorize.go`**
  - Add `ApplyColorizerBlend(raw []float64, w, h int, a, b ColorizerSpec, mix float64) *Frame` to blend two colorizer configurations on a single continuous float64 evaluation buffer.
- **`internal/farm/mandelbrot.go`**
  - Add `InterpolateMandelbrot(a, b MandelbrotSpec, t float64) MandelbrotSpec`.
- **`internal/farm/zoom.go`**
  - Add `RenderOptions`:
    ```go
    type RenderOptions struct {
        Width, Height int
        Viewport      Viewport
        Source        ContinuousSource // optional per-frame override (defaults to zp.src)
        Colorizer     ColorizerSpec
        ColorizerB    ColorizerSpec
        ColorMix      float64
        SmoothLOD     bool
        SSAA          bool
    }
    ```
  - Add `(zp *ZoomPlan) RenderFrame(opts RenderOptions) (*Frame, float64)`.
  - Add `(zp *ZoomPlan) FindFocusPoint(vp Viewport, probeSize int) (cx, cy float64)` using a coarse local gradient-energy probe.

### Phase 2: Animation Timeline & Render Pipeline (`internal/anim/`)

Create package `internal/anim`:

- **`internal/anim/project.go`**
  - `Project`:
    - `Version int`
    - `FPS int` (`24`, `30`, `60`)
    - `Duration float64` (seconds)
    - `Loop bool`
    - `CameraMode string` (`"autofocus"`, `"spline"`, `"linear"`)
    - `Easing string` (`"easeInOut"`, `"linear"`, `"catmullRom"`)
    - `PhaseDrift float64` (cycles/sec)
    - `GradSpinDeg float64` (deg/sec)
    - `SmoothLOD bool`
    - `SSAA bool`
    - `Keyframes []Keyframe`
  - `Keyframe`:
    - `ID string`
    - `Time float64` (seconds)
    - `CX, CY, Zoom float64`
    - `Colorizer farm.ColorizerSpec`
    - `SourceMode string` (`"gradient"`, `"mandelbrot"`, `"image"`)
    - `Gradient farm.GradientSpec`
    - `Mandelbrot farm.MandelbrotSpec`
- **`internal/anim/interp.go`**
  - `Evaluate(p Project, tSec float64) FrameState` implementing:
    - Log-space zoom interpolation
    - Van Wijk–Nuij scale-coupled hyperbolic auto-focus (and multi-keyframe tangent smoothing)
    - Unwrapped phase + `PhaseDrift`
    - Colorizer cycles/phase/relief interpolation + mode/palette cross-fade factor
    - Gradient stop-union morphing + shortest-arc angle + `GradSpinDeg` + log-scale
    - Mandelbrot/Julia interpolation and `BlendedSource` fallback across source-mode transitions
- **`internal/anim/render.go`**
  - Background `Runner` (modeled on `internal/batch/batch.go`) with `context.Context` cancellation, live `Progress` (`Frame`, `Total`, `ElapsedSec`, `ETASec`, `State`, `Error`, `SizeBytes`), and output encoders:
    - **MP4 (H.264)** via `ffmpeg` stdin raw `rgb24` pipe (`-c:v libx264 -preset slow -crf <crf> -pix_fmt yuv420p -movflags +faststart`).
    - **WebM (VP9)** via `ffmpeg` stdin raw `rgb24` pipe.
    - **GIF** via `ffmpeg` `palettegen` / `paletteuse`.
    - **Lossless PNG Sequence (`.zip`)** in pure Go (`archive/zip`) as a zero-dependency lossless fallback.
- **`internal/anim/anim_test.go`**
  - Unit and integration tests for:
    - Exact keyframe endpoint fidelity
    - Log-zoom monotonicity
    - Van Wijk–Nuij target centering across `1× → 10⁶×`
    - Shortest-arc angle wrap (`350° → 10°`)
    - Mismatched gradient stop-count morphing
    - Continuous phase wrapping and drift
    - Short MP4 / PNG-ZIP render smoke test

---

## 3. HTTP API Contract (`cmd/ffarm-zoom/main.go`)

Add the following endpoints to `cmd/ffarm-zoom/main.go`:

- `GET /api/anim/project` — return the current `anim.Project` JSON.
- `POST /api/anim/project` — validate and update `anim.Project` (also supports JSON project import).
- `POST /api/anim/autofocus` — run `ZoomPlan.FindFocusPoint` around `(cx, cy, zoom)` and return refined `(cx, cy)`.
- `GET /api/anim/frame.png?t=<sec>&w=<w>&h=<h>&draft=1` — render any interpolated timestamp `t` on demand for scrubbing and preview playback.
- `POST /api/anim/render` — launch background export job (`width`, `height`, `fps`, `format`, `crf`, `ssaa`, `smoothLOD`).
- `GET /api/anim/render/status` — poll export progress (`frame`, `total`, `elapsedSec`, `etaSec`, `state`, `error`, `sizeBytes`).
- `POST /api/anim/render/cancel` — cancel an active export job.
- `GET /api/anim/render/download` — download the finished `.mp4`, `.webm`, `.gif`, or `.zip`.

---

## 4. Animation Studio Web UI (`cmd/ffarm-zoom/index.html`)

Add a collapsible **Animation Studio** dock below the main viewport:

1. **Keyframe Bar**
   - `Add Keyframe`: captures current camera (`cx, cy, zoom`), colorizer state, and source state (`gradient` / `mandelbrot` / `image`) with thumbnail.
   - `Update Selected`, `Duplicate`, `Delete`, and editable timestamp (`s`).
   - `Auto-Focus`: snaps current center onto local peak fractal detail via `POST /api/anim/autofocus`.
   - Clicking any keyframe jumps the viewport and sidebar controls to that keyframe for editing.

2. **Timeline Scrubber & Preview Playback**
   - Interactive ruler (`0s` → `duration`) with clickable/draggable keyframe markers and playhead slider.
   - Scrubbing live-updates the viewport and sidebar readouts (`Zoom`, `Cycles`, `Phase`, `Angle`, `Scale`).
   - `Play / Pause` draft preview loop (renders low-res frames into a client frame cache for smooth real-time playback verification before full export).

3. **Motion & Anti-Jitter Settings**
   - Camera mode (`Hyperbolic Auto-Focus`, `Smooth Spline`, `Linear`).
   - Easing (`Ease In-Out`, `Linear`, `Catmull-Rom`).
   - Toggles/inputs for `Smooth Fractal LOD`, `2× Anti-Aliasing (SSAA)`, `Phase Drift (cycles/s)`, `Gradient Spin (°/s)`, and `Loop`.

4. **Export & Project Controls**
   - Resolution presets (`720p`, `1080p`, `1440p`, `4K`, or match current canvas).
   - FPS (`24`, `30`, `60`), Format (`MP4 H.264`, `WebM VP9`, `GIF`, `PNG ZIP`), Quality (`CRF 16 / 18 / 22`).
   - `Render Video` with live progress bar, ETA, `Cancel`, and `Download`, plus `Save / Load Project (.json)`.

---

## 5. Verification Plan

1. Run `go test -race ./internal/farm/... ./internal/anim/... ./cmd/ffarm-zoom/...`.
2. Confirm all existing `internal/farm` bit-parity tests remain untouched and green.
3. Rebuild `./ffarm-zoom` (`go build -o ffarm-zoom ./cmd/ffarm-zoom`), start on port `7890`, and end-to-end test:
   - Adding keyframes and running `/api/anim/autofocus`
   - Scrubbing `/api/anim/frame.png` across intermediate timestamps
   - Rendering and downloading a sample `.mp4` and `.zip`.

---

## 6. Open Confirmation Items

1. **Default export format:** `MP4 (H.264 via ffmpeg)` as default (with WebM, GIF, and PNG ZIP selectable).
2. **Default camera smoothing:** `Hyperbolic Auto-Focus + Smooth Fractal LOD Cross-Fade` enabled by default (`2× SSAA` off for fast preview, optional for final video export).
3. **Keyframed state scope:** Camera (`cx, cy, zoom`), Colorizer (`mode, palette, cycles, phase, relief`), and Source (Gradient `style, stops, angle, scale, cx, cy` or Mandelbrot `kind, coloring, palette, cx, cy, scale, juliaRe, juliaIm, maxIter, cycles, phase`).
