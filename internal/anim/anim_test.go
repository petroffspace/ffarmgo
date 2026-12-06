package anim

import (
	"archive/zip"
	"bytes"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ffarmgo/internal/farm"
	"ffarmgo/internal/gdo"
)

func loadTestFilter(t *testing.T) *gdo.File {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "gdo", "testdata", "render.gdo"))
	if err != nil {
		t.Fatalf("read render.gdo: %v", err)
	}
	f, err := gdo.Parse(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parse render.gdo: %v", err)
	}
	return f
}

func TestEvaluateAutoFocusLogZoomAndInterpolation(t *testing.T) {
	t.Parallel()

	g0 := farm.RandomGradient(1, "linear", []string{"red", "blue"})
	g0.Angle = 350 * math.Pi / 180
	g0.Scale = 0.5
	g1 := farm.RandomGradient(2, "diamond", []string{"yellow", "green", "cyan", "black", "white"})
	g1.Angle = 10 * math.Pi / 180
	g1.Scale = 2.0

	p := DefaultProject()
	p.Duration = 4.0
	p.CameraMode = CameraAutoFocus
	p.Easing = EasingEaseInOut
	p.PhaseDrift = 0.5
	p.GradSpinDeg = 90
	p.Keyframes = []Keyframe{
		{
			ID:         "k0",
			Time:       0,
			CX:         0.5,
			CY:         0.5,
			Zoom:       1,
			Colorizer:  farm.ColorizerSpec{Mode: "palette", Palette: "ultra", Cycles: 2, Phase: 0, Relief: 1},
			SourceMode: "gradient",
			Gradient:   g0,
			Mandelbrot: farm.DefaultMandelbrot(),
		},
		{
			ID:         "k1",
			Time:       4.0,
			CX:         0.72,
			CY:         0.28,
			Zoom:       1e6,
			Colorizer:  farm.ColorizerSpec{Mode: "bump", Palette: "fire", Cycles: 6, Phase: 2, Relief: 2},
			SourceMode: "gradient",
			Gradient:   g1,
			Mandelbrot: farm.DefaultMandelbrot(),
		},
	}

	// Endpoint fidelity at t=0.
	s0 := Evaluate(p, 0, nil)
	if math.Abs(s0.CX-0.5) > 1e-9 || math.Abs(s0.Zoom-1) > 1e-9 {
		t.Fatalf("t=0 state mismatch: %+v", s0)
	}

	// Monotonic log-zoom and Van Wijk–Nuij target centering:
	// target (0.72, 0.28) must remain inside the viewport across the entire zoom!
	prevZoom := 0.0
	for i := 0; i <= 20; i++ {
		ts := 4.0 * float64(i) / 20.0
		st := Evaluate(p, ts, nil)
		if st.Zoom < prevZoom-1e-9 {
			t.Fatalf("zoom decreased at t=%v: %v < %v", ts, st.Zoom, prevZoom)
		}
		prevZoom = st.Zoom
		vp := st.Viewport
		if 0.72 < vp.U0-1e-9 || 0.72 > vp.U0+vp.DU+1e-9 || 0.28 < vp.V0-1e-9 || 0.28 > vp.V0+vp.DV+1e-9 {
			t.Fatalf("target fell outside viewport at t=%v: vp=%+v", ts, vp)
		}
	}

	// Verify phase drift + gradient spin + mode/palette cross-fade at t=2.0.
	mid := Evaluate(p, 2.0, nil)
	if math.Abs(mid.Colorizer.Phase-2.0) > 1e-6 { // 0..2 interp = 1.0 + 0.5*2.0 drift = 2.0
		t.Fatalf("mid phase=%v, want 2.0", mid.Colorizer.Phase)
	}
	if mid.ColorMix <= 0.1 || mid.ColorMix >= 0.9 {
		t.Fatalf("expected mid ColorMix near 0.5, got %v", mid.ColorMix)
	}
}

func TestRunnerExportZIPAndMP4(t *testing.T) {
	t.Parallel()

	f := loadTestFilter(t)
	g0 := farm.RandomGradient(5, "linear", nil)
	g1 := farm.RandomGradient(6, "radial", nil)
	plan := farm.NewZoomPlan(f, g0)

	proj := DefaultProject()
	proj.FPS = 6
	proj.Duration = 1.0
	proj.Keyframes = []Keyframe{
		{
			ID: "a", Time: 0, CX: 0.5, CY: 0.5, Zoom: 1,
			Colorizer: farm.ColorizerSpec{Mode: "cosine", Palette: "ultra", Cycles: 3, Phase: 0, Relief: 1},
			SourceMode: "gradient", Gradient: g0, Mandelbrot: farm.DefaultMandelbrot(),
		},
		{
			ID: "b", Time: 1.0, CX: 0.52, CY: 0.48, Zoom: 4,
			Colorizer: farm.ColorizerSpec{Mode: "cosine", Palette: "fire", Cycles: 5, Phase: 1, Relief: 1},
			SourceMode: "gradient", Gradient: g1, Mandelbrot: farm.DefaultMandelbrot(),
		},
	}

	runJob := func(format string) (string, int64) {
		r := NewRunner()
		if err := r.Start(plan, proj, nil, RenderRequest{Width: 64, Height: 48, FPS: 6, Format: format}); err != nil {
			t.Fatalf("Start(%s): %v", format, err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			st := r.Status()
			if st.State == "done" {
				path, _, _, ok := r.Output()
				if !ok {
					t.Fatalf("%s done without output", format)
				}
				return path, st.SizeBytes
			}
			if st.State == "error" {
				t.Fatalf("%s render error: %s", format, st.Error)
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("%s render timed out", format)
		return "", 0
	}

	zipPath, zipSize := runJob("zip")
	defer os.Remove(zipPath)
	if zipSize <= 0 {
		t.Fatal("empty zip output")
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	if len(zr.File) != 6 {
		t.Fatalf("zip frame count = %d, want 6", len(zr.File))
	}

	if FFmpegAvailable() {
		mp4Path, mp4Size := runJob("mp4")
		defer os.Remove(mp4Path)
		if mp4Size <= 100 {
			t.Fatalf("unexpected mp4 size: %d", mp4Size)
		}
	}
}

func TestSingleKeyframeDriftSpinEasingAndCloneConcurrency(t *testing.T) {
	t.Parallel()

	g0 := farm.RandomGradient(33, "linear", nil)
	g0.Angle = 0
	p := DefaultProject()
	p.Duration = 3.0
	p.PhaseDrift = 0.5
	p.GradSpinDeg = 90
	p.Keyframes = []Keyframe{
		{
			ID: "only", Time: 0, CX: 0.5, CY: 0.5, Zoom: 2,
			Colorizer: farm.ColorizerSpec{Mode: "palette", Palette: "ultra", Cycles: 3, Phase: 0.25, Relief: 1},
			SourceMode: "gradient", Gradient: g0, Mandelbrot: farm.DefaultMandelbrot(),
		},
	}

	s0 := Evaluate(p, 0, nil)
	s3 := Evaluate(p, 3.0, nil)
	if math.Abs(s0.Colorizer.Phase-0.25) > 1e-9 {
		t.Fatalf("t=0 phase = %v, want 0.25", s0.Colorizer.Phase)
	}
	if math.Abs(s3.Colorizer.Phase-1.75) > 1e-9 {
		t.Fatalf("t=3 phase = %v, want 1.75 (drift frozen?)", s3.Colorizer.Phase)
	}
	wantRad := 270 * math.Pi / 180.0
	if math.Abs(s3.Gradient.Angle-wantRad) > 1e-9 {
		t.Fatalf("t=3 grad angle = %v, want %v", s3.Gradient.Angle, wantRad)
	}

	// 3-keyframe EasingLinear vs EasingEaseInOut.
	p3 := DefaultProject()
	p3.Duration = 4.0
	p3.CameraMode = CameraAutoFocus
	p3.Easing = EasingLinear
	p3.Keyframes = []Keyframe{
		{ID: "k0", Time: 0, CX: 0.2, CY: 0.2, Zoom: 1},
		{ID: "k1", Time: 2, CX: 0.5, CY: 0.5, Zoom: 16},
		{ID: "k2", Time: 4, CX: 0.8, CY: 0.8, Zoom: 256},
	}
	linMid := Evaluate(p3, 1.0, nil)
	if math.Abs(linMid.Zoom-4.0) > 1e-6 {
		t.Fatalf("linear zoom at t=1 = %v, want 4.0", linMid.Zoom)
	}

	p3.Easing = EasingEaseInOut
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cl := p3.Clone()
			for i := 0; i <= 10; i++ {
				st := Evaluate(cl, float64(i)*0.4, nil)
				if st.Zoom < 1 || st.Zoom > 256 {
					t.Errorf("goroutine %d: out-of-range zoom %v", idx, st.Zoom)
				}
			}
		}(g)
	}
	wg.Wait()
}
