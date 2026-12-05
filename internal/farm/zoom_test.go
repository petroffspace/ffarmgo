package farm

import (
	"bytes"
	"math"
	"sync"
	"testing"

	"ffarmgo/internal/rng"
)

func TestFractalPlasmaTileSeams(t *testing.T) {
	t.Parallel()

	e := NewEngine()
	e.FractalPlasma = true
	e.ContinuousSrc = RandomGradient(42, "linear", nil)
	e.PlasmaN = 256
	e.fractalLevel = fractalBaseLevel
	e.src = unitSource{}

	// Build a fractal plasma node with a coordinate-dependent child (mu).
	muNode := ops[0].ctor(e, &growCtx{dims: Dims{256, 256}, rng: rng.FromState(10)}, TScalar, nil)
	n := e.fractalFractCtor("rfract", 0, &growCtx{dims: Dims{256, 256}, rng: rng.FromState(12345)}, TScalar, []*Node{muNode})
	fp := n.priv.(*fractalPlasma)

	levels := []int{9, 10, 15, 30, 45}
	for _, lvl := range levels {
		tilesPerAxis := int64(1) << (lvl - 4)
		sampleCoords := [][2]int64{
			{0, 0},
			{1, 2},
			{tilesPerAxis - 1, tilesPerAxis - 1}, // torus wrap edge
			{tilesPerAxis / 2, tilesPerAxis / 3},
		}
		for _, tc := range sampleCoords {
			tx, ty := tc[0], tc[1]
			cur := fp.getTile(lvl, tx, ty)
			right := fp.getTile(lvl, (tx+1)&(tilesPerAxis-1), ty)
			down := fp.getTile(lvl, tx, (ty+1)&(tilesPerAxis-1))

			// Right overlap: cur local i in {15,16,17} == right local i in {-1,0,1}
			// which corresponds to indices {16,17,18} vs {0,1,2}.
			for row := 0; row < tileDim; row++ {
				for k := 0; k < 3; k++ {
					if a, b := cur[row][16+k], right[row][k]; a != b {
						t.Fatalf("level %d (%d,%d)->right row=%d k=%d: %v != %v", lvl, tx, ty, row, k, a, b)
					}
				}
			}
			// Bottom overlap: cur indices {16,17,18} == down indices {0,1,2}.
			for col := 0; col < tileDim; col++ {
				for k := 0; k < 3; k++ {
					if a, b := cur[16+k][col], down[k][col]; a != b {
						t.Fatalf("level %d (%d,%d)->down col=%d k=%d: %v != %v", lvl, tx, ty, col, k, a, b)
					}
				}
			}
		}
	}
}

func TestGradientStylesAndPalette(t *testing.T) {
	t.Parallel()

	for _, style := range GradientStyles {
		gs := RandomGradient(99, style, nil)
		if gs.Style != style {
			t.Fatalf("got style %q, want %q", gs.Style, style)
		}
		if len(gs.Stops) < 2 {
			t.Fatalf("style %q has %d stops", style, len(gs.Stops))
		}
		f := gs.PreviewFrame(64, 64)
		distinct := map[[3]byte]bool{}
		for i := 0; i < len(f.Pix); i += 3 {
			distinct[[3]byte(f.Pix[i:i+3])] = true
		}
		if len(distinct) < 8 {
			t.Fatalf("style %q produced only %d distinct colors", style, len(distinct))
		}

		// Range and mirror continuity across u=1 boundary (except angle which wraps in atan2).
		for _, u := range []float64{-0.25, 0, 0.5, 1.0, 1.37} {
			for _, v := range []float64{-0.1, 0.25, 0.75, 1.4} {
				r, g, b := gs.RGBAtUV(u, v)
				if r < 0 || r > 1 || g < 0 || g > 1 || b < 0 || b > 1 || math.IsNaN(r) || math.IsNaN(g) || math.IsNaN(b) {
					t.Fatalf("style %q out-of-range RGB (%v,%v,%v) at (%v,%v)", style, r, g, b, u, v)
				}
			}
		}
		r1, g1, b1 := gs.RGBAtUV(1-1e-6, 0.37)
		r2, g2, b2 := gs.RGBAtUV(1+1e-6, 0.37)
		if math.Abs(r1-r2) > 1e-4 || math.Abs(g1-g2) > 1e-4 || math.Abs(b1-b2) > 1e-4 {
			t.Fatalf("style %q discontinuous at mirror boundary: (%v,%v,%v) vs (%v,%v,%v)",
				style, r1, g1, b1, r2, g2, b2)
		}
	}

	// Verify palette filtering respects allowed colors (red + white only).
	gs := RandomGradient(7, "linear", []string{"red", "white"})
	for _, st := range gs.Stops {
		isRed := math.Abs(st.R-1) < 1e-6 && math.Abs(st.G-float64(0x24)/255) < 1e-6
		isWhite := math.Abs(st.R-1) < 1e-6 && math.Abs(st.G-1) < 1e-6 && math.Abs(st.B-1) < 1e-6
		if !isRed && !isWhite {
			t.Fatalf("unexpected stop color %+v when restricted to red/white", st)
		}
	}
}

func TestDeepZoomRenderAndParallelism(t *testing.T) {
	t.Parallel()
	f := loadRender(t)
	src := RandomGradient(2026, "diamond", []string{"cyan", "violet", "black", "white"})
	zp := NewZoomPlan(f, src)

	zooms := []float64{1, 100, 1e6, 1e11}
	for _, z := range zooms {
		vp := ViewportFromCenter(0.4123, 0.6234, z)
		a, lvlA := zp.Render(96, 72, vp)
		b, lvlB := zp.Render(96, 72, vp)
		if lvlA != lvlB {
			t.Fatalf("zoom %g: level mismatch %d vs %d", z, lvlA, lvlB)
		}
		if !bytes.Equal(a.Pix, b.Pix) {
			t.Fatalf("zoom %g: non-deterministic output", z)
		}
		distinct := map[[3]byte]bool{}
		for i := 0; i < len(a.Pix); i += 3 {
			distinct[[3]byte(a.Pix[i:i+3])] = true
		}
		if len(distinct) < 6 {
			t.Fatalf("zoom %g: too few distinct colors (%d)", z, len(distinct))
		}
	}

	// Verify sequential == parallel on a large enough frame (> 65536 px) using fractal plasma.
	// Build a cell from DefaultGrammar that exercises plasma + warp + source.
	vp := ViewportFromCenter(0.37, 0.52, 5000)
	seqFrame := renderZoomWithWorkers(zp, 280, 260, vp, 1)
	parFrame := renderZoomWithWorkers(zp, 280, 260, vp, 4)
	if !bytes.Equal(seqFrame.Pix, parFrame.Pix) {
		t.Fatal("zoom parallel render differs from sequential render")
	}
}

func renderZoomWithWorkers(zp *ZoomPlan, w, h int, vp Viewport, workers int) *Frame {
	level := TargetFractalLevel(vp, w, h)
	eng := &Engine{
		perm:          zp.perm,
		dither:        rng.FromState(rng.DitherState),
		PlasmaN:       256,
		src:           unitSource{},
		FractalPlasma: true,
		ContinuousSrc: zp.src,
		fractalLevel:  level,
		Workers:       workers,
	}
	root := cloneTree(zp.root, map[*Node]*Node{})
	out := &Frame{W: w, H: h, Planes: 3, Channels: 3, Pix: make([]byte, w*h*3)}
	p := &stripPass{e: eng, src: out, out: out, w: int32(w), h: int32(h), root: root, rootType: zp.rootType, vp: vp}
	ctx := &Ctx{Mask: DepPixel | DepCoord}
	if workers > 1 && eng.renderParallel(p, ctx, workers) {
		return out
	}
	p.rows(eng.dither, ctx, 0, int32(h), -1)
	return out
}

func TestZoomPlanSyntheticPlasmaTreeAndConcurrency(t *testing.T) {
	t.Parallel()
	// Find or construct a session tree with plasma (rfract/bfract) + source,
	// then zoom concurrently across multiple goroutines.
	g := DefaultGrammar()
	sess := NewSession(g, TImage, 9, 0x4242, Dims{131, 71})
	src := RandomGradient(555, "radial", nil)

	var plasmaPlan *ZoomPlan
	for _, cell := range sess.Session.Cells {
		zp := NewZoomPlan(cell, src)
		if zp.Summary().HasPlasma {
			plasmaPlan = zp
			break
		}
	}
	if plasmaPlan == nil {
		// Fallback to another seed if needed; deterministic check.
		sess2 := NewSession(g, TImage, 9, 0x9999, Dims{131, 71})
		for _, cell := range sess2.Session.Cells {
			zp := NewZoomPlan(cell, src)
			if zp.Summary().HasPlasma {
				plasmaPlan = zp
				break
			}
		}
	}
	if plasmaPlan == nil {
		t.Fatal("expected at least one generated cell with plasma")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			z := math.Pow(10, float64(idx+1))
			vp := ViewportFromCenter(0.3+float64(idx)*0.05, 0.4+float64(idx)*0.03, z)
			fr, lvl := plasmaPlan.Render(96, 96, vp)
			if lvl < fractalBaseLevel || lvl > fractalMaxLevel {
				t.Errorf("invalid level %d", lvl)
			}
			if len(fr.Pix) != 96*96*3 {
				t.Errorf("unexpected pixel buffer len %d", len(fr.Pix))
			}
		}(i)
	}
	wg.Wait()
}
