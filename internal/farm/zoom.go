package farm

import (
	"fmt"
	"math"
	"strings"

	"ffarmgo/internal/gdo"
	"ffarmgo/internal/rng"
)

// Viewport defines the normalized coordinate sub-window [U0, U0+DU) × [V0, V0+DV).
type Viewport struct {
	U0, V0 float64
	DU, DV float64
}

// ViewportFromCenter returns a Viewport centered at (cx, cy) with zoom factor zoom.
func ViewportFromCenter(cx, cy, zoom float64) Viewport {
	if math.IsNaN(cx) || math.IsInf(cx, 0) {
		cx = 0.5
	}
	if math.IsNaN(cy) || math.IsInf(cy, 0) {
		cy = 0.5
	}
	if zoom <= 0 || math.IsNaN(zoom) || math.IsInf(zoom, 0) {
		zoom = 1
	}
	span := 1.0 / zoom
	return Viewport{
		U0: cx - 0.5*span,
		V0: cy - 0.5*span,
		DU: span,
		DV: span,
	}
}

// TargetFractalLevel chooses the plasma subdivision level needed so that
// texels stay finer than output pixels inside vp.
func TargetFractalLevel(vp Viewport, w, h int) int {
	lod := TargetFractalLOD(vp, w, h)
	level := int(math.Ceil(lod))
	if level < fractalBaseLevel {
		return fractalBaseLevel
	}
	if level > fractalMaxLevel {
		return fractalMaxLevel
	}
	return level
}

// TargetFractalLOD returns the continuous fractional plasma subdivision level
// log2(pixel density) clamped to [fractalBaseLevel, fractalMaxLevel].
func TargetFractalLOD(vp Viewport, w, h int) float64 {
	du := math.Abs(vp.DU)
	dv := math.Abs(vp.DV)
	if du <= 0 || math.IsNaN(du) || math.IsInf(du, 0) {
		du = 1
	}
	if dv <= 0 || math.IsNaN(dv) || math.IsInf(dv, 0) {
		dv = 1
	}
	density := max(float64(max(w, 1))/du, float64(max(h, 1))/dv)
	if density <= 1 {
		return float64(fractalBaseLevel)
	}
	lod := math.Log2(density)
	if lod < float64(fractalBaseLevel) {
		return float64(fractalBaseLevel)
	}
	if lod > float64(fractalMaxLevel) {
		return float64(fractalMaxLevel)
	}
	return lod
}

// FilterSummary describes the operators used by a grown filter tree.
type FilterSummary struct {
	RootType  int      `json:"rootType"`
	RootName  string   `json:"rootName"`
	HasPlasma bool     `json:"hasPlasma"`
	HasNoise  bool     `json:"hasNoise"`
	HasSource bool     `json:"hasSource"`
	HasWarp   bool     `json:"hasWarp"`
	HasDither bool     `json:"hasDither"`
	NodeCount int      `json:"nodeCount"`
	Ops       []string `json:"ops"`
	Expr      string   `json:"expr"`
}

type unitSource struct{}

func (unitSource) Size() (int32, int32)             { return 256, 256 }
func (unitSource) RGB(_, _ int32) (uint8, uint8, uint8) { return 0, 0, 0 }

// ZoomPlan holds a prepared expression tree with fractal plasma nodes and
// a continuous source, ready for fast concurrent zoomed renders.
type ZoomPlan struct {
	perm     [1024]int32
	src      ContinuousSource
	root     *Node
	rootType int
	summary  FilterSummary
}

// NewZoomPlan grows and prepares f with infinite fractal plasma and the
// continuous source src.
func NewZoomPlan(f *gdo.File, src ContinuousSource) *ZoomPlan {
	if src == nil {
		src = RandomGradient(1, "linear", nil)
	}
	e := NewEngine()
	e.FractalPlasma = true
	e.ContinuousSrc = src
	e.PlasmaN = 256
	e.fractalLevel = fractalBaseLevel
	e.src = unitSource{}

	t := e.Grow(f, Dims{W: 256, H: 256})
	ctx := &Ctx{Mask: DepPixel | DepCoord}
	e.prepare(t.Root, ctx)

	zp := &ZoomPlan{
		perm:     e.perm,
		src:      src,
		root:     t.Root,
		rootType: t.RootType,
	}
	zp.summary = summarizeTree(t.Root, t.RootType)
	return zp
}

// Summary returns metadata about the filter tree.
func (zp *ZoomPlan) Summary() FilterSummary {
	return zp.summary
}

// Render evaluates the filter at resolution w×h over viewport vp.
// Safe for concurrent calls across different viewports and sizes.
func (zp *ZoomPlan) Render(w, h int, vp Viewport) (*Frame, int) {
	return zp.RenderColored(w, h, vp, ColorizerSpec{})
}

// RenderColored evaluates the filter at resolution w×h over viewport vp
// and applies col to the continuous float64 output before 8-bit encoding.
// Safe for concurrent calls across different viewports and sizes.
func (zp *ZoomPlan) RenderColored(w, h int, vp Viewport, col ColorizerSpec) (*Frame, int) {
	fr, lod := zp.RenderFrame(RenderOptions{
		Width:     w,
		Height:    h,
		Viewport:  vp,
		Colorizer: col,
	})
	return fr, int(math.Ceil(lod))
}

// RenderOptions configures a single frame evaluation on a ZoomPlan.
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

// RenderFrame evaluates the filter according to opts, supporting continuous LOD
// cross-fade, per-frame source overrides, blended colorizers, and 2×2 SSAA.
// Safe for concurrent calls.
func (zp *ZoomPlan) RenderFrame(opts RenderOptions) (*Frame, float64) {
	w := max(opts.Width, 1)
	h := max(opts.Height, 1)
	vp := opts.Viewport
	if vp.DU == 0 || vp.DV == 0 {
		vp = Viewport{U0: 0, V0: 0, DU: 1, DV: 1}
	}
	src := opts.Source
	if src == nil {
		src = zp.src
	}

	var level int
	var lod float64
	if opts.SmoothLOD {
		lod = TargetFractalLOD(vp, w, h)
		level = int(math.Ceil(lod))
	} else {
		level = TargetFractalLevel(vp, w, h)
		lod = float64(level)
	}

	rw, rh := w, h
	if opts.SSAA {
		rw = w * 2
		rh = h * 2
	}

	eng := &Engine{
		perm:          zp.perm,
		dither:        rng.FromState(rng.DitherState),
		PlasmaN:       256,
		src:           unitSource{},
		FractalPlasma: true,
		ContinuousSrc: src,
		fractalLevel:  level,
	}
	if opts.SmoothLOD {
		eng.fractalLOD = lod
	}

	root := cloneTree(zp.root, map[*Node]*Node{})
	ctx := &Ctx{Mask: DepPixel | DepCoord}

	blendingColor := opts.ColorMix > 1e-6 &&
		(opts.Colorizer.Mode != opts.ColorizerB.Mode ||
			opts.Colorizer.Palette != opts.ColorizerB.Palette ||
			opts.Colorizer.Cycles != opts.ColorizerB.Cycles ||
			opts.Colorizer.Phase != opts.ColorizerB.Phase ||
			opts.Colorizer.Relief != opts.ColorizerB.Relief)
	hasColorizer := (opts.Colorizer.Mode != "" && opts.Colorizer.Mode != "none") ||
		(blendingColor && opts.ColorizerB.Mode != "" && opts.ColorizerB.Mode != "none")

	var out *Frame
	if !hasColorizer {
		out = &Frame{
			W:        rw,
			H:        rh,
			Planes:   3,
			Channels: 3,
			Pix:      make([]byte, rw*rh*3),
		}
		p := &stripPass{
			e:        eng,
			src:      out,
			out:      out,
			w:        int32(rw),
			h:        int32(rh),
			root:     root,
			rootType: zp.rootType,
			vp:       vp,
		}
		if n := eng.workers(rw * rh); n > 1 && rh > 1 && eng.renderParallel(p, ctx, n) {
			if opts.SSAA {
				return downsample2x2(out, w, h), lod
			}
			return out, lod
		}
		p.rows(eng.dither, ctx, 0, int32(rh), -1)
		if opts.SSAA {
			return downsample2x2(out, w, h), lod
		}
		return out, lod
	}

	raw := make([]float64, rw*rh*3)
	dummy := &Frame{W: rw, H: rh, Planes: 3, Channels: 3}
	p := &stripPass{
		e:        eng,
		src:      dummy,
		out:      dummy,
		w:        int32(rw),
		h:        int32(rh),
		root:     root,
		rootType: zp.rootType,
		vp:       vp,
		rawOut:   raw,
	}
	if n := eng.workers(rw * rh); n > 1 && rh > 1 && eng.renderParallel(p, ctx, n) {
		out = applyFrameColorizer(raw, rw, rh, opts, blendingColor)
	} else {
		p.rows(eng.dither, ctx, 0, int32(rh), -1)
		out = applyFrameColorizer(raw, rw, rh, opts, blendingColor)
	}
	if opts.SSAA {
		return downsample2x2(out, w, h), lod
	}
	return out, lod
}

func applyFrameColorizer(raw []float64, w, h int, opts RenderOptions, blending bool) *Frame {
	if blending {
		return ApplyColorizerBlend(raw, w, h, opts.Colorizer, opts.ColorizerB, opts.ColorMix)
	}
	return ApplyColorizer(raw, w, h, opts.Colorizer)
}

func downsample2x2(hi *Frame, w, h int) *Frame {
	out := &Frame{W: w, H: h, Planes: 3, Channels: 3, Pix: make([]byte, w*h*3)}
	stride := hi.W * 3
	for y := 0; y < h; y++ {
		r0 := (y * 2) * stride
		r1 := r0 + stride
		for x := 0; x < w; x++ {
			c0 := x * 6
			c1 := c0 + 3
			dst := (y*w + x) * 3
			for ch := 0; ch < 3; ch++ {
				sum := int(hi.Pix[r0+c0+ch]) + int(hi.Pix[r0+c1+ch]) +
					int(hi.Pix[r1+c0+ch]) + int(hi.Pix[r1+c1+ch])
				out.Pix[dst+ch] = byte((sum + 2) >> 2)
			}
		}
	}
	return out
}

// FindFocusPoint probes a coarse local gradient-energy grid inside vp and
// returns the refined (cx, cy) centered on the highest-detail fractal structure.
func (zp *ZoomPlan) FindFocusPoint(vp Viewport, probeSize int, src ContinuousSource, col ColorizerSpec) (cx, cy float64) {
	if vp.DU == 0 || vp.DV == 0 {
		vp = Viewport{U0: 0, V0: 0, DU: 1, DV: 1}
	}
	if probeSize < 16 {
		probeSize = 32
	} else if probeSize > 64 {
		probeSize = 64
	}
	fr, _ := zp.RenderFrame(RenderOptions{
		Width:     probeSize,
		Height:    probeSize,
		Viewport:  vp,
		Source:    src,
		Colorizer: col,
	})
	luma := make([]float64, probeSize*probeSize)
	for i := 0; i < probeSize*probeSize; i++ {
		idx := i * 3
		luma[i] = 0.299*float64(fr.Pix[idx]) + 0.587*float64(fr.Pix[idx+1]) + 0.114*float64(fr.Pix[idx+2])
	}

	var sumW, sumX, sumY float64
	for y := 1; y < probeSize-1; y++ {
		ny := (float64(y)+0.5)/float64(probeSize) - 0.5
		for x := 1; x < probeSize-1; x++ {
			nx := (float64(x)+0.5)/float64(probeSize) - 0.5
			gx := math.Abs(luma[y*probeSize+x+1] - luma[y*probeSize+x-1])
			gy := math.Abs(luma[(y+1)*probeSize+x] - luma[(y-1)*probeSize+x])
			energy := (gx + gy) * math.Exp(-2.0*(nx*nx+ny*ny))
			w := energy * energy * energy
			if w > 0 {
				sumW += w
				sumX += w * (float64(x) / float64(probeSize))
				sumY += w * (float64(y) / float64(probeSize))
			}
		}
	}
	if sumW <= 1e-12 {
		return vp.U0 + 0.5*vp.DU, vp.V0 + 0.5*vp.DV
	}
	return vp.U0 + (sumX/sumW)*vp.DU, vp.V0 + (sumY/sumW)*vp.DV
}

func summarizeTree(root *Node, rootType int) FilterSummary {
	s := FilterSummary{
		RootType: rootType,
		RootName: typeLabel(rootType),
	}
	seenOp := make(map[string]bool)
	var walk func(n *Node, depth int) string
	walk = func(n *Node, depth int) string {
		if n == nil {
			return ""
		}
		s.NodeCount++
		if n.Name != "" && !seenOp[n.Name] {
			seenOp[n.Name] = true
			s.Ops = append(s.Ops, n.Name)
		}
		switch n.Name {
		case "rfract", "bfract":
			s.HasPlasma = true
		case "dopnoise2", "dopbnoise2", "dopdnoise2":
			s.HasNoise = true
		case "phtshp", "vphtshp":
			s.HasSource = true
		case "trfmap", "ri2cx":
			s.HasWarp = true
		case "dither":
			s.HasDither = true
		}

		var childExprs []string
		if fp, ok := n.priv.(*fractalPlasma); ok && fp.child != nil {
			childExprs = append(childExprs, walk(fp.child, depth+1))
		}
		for _, k := range n.Kids {
			if k != nil {
				childExprs = append(childExprs, walk(k, depth+1))
			}
		}
		if depth >= 3 {
			if len(childExprs) > 0 {
				return n.Name + "(…)"
			}
			return n.Name
		}
		if n.Name == "c" && len(n.Args) > 0 {
			return fmt.Sprintf("%.2f", n.Args[0].D[0])
		}
		if len(childExprs) == 0 {
			return n.Name
		}
		return n.Name + "(" + strings.Join(childExprs, ", ") + ")"
	}
	s.Expr = walk(root, 0)
	if len(s.Expr) > 220 {
		s.Expr = s.Expr[:217] + "…"
	}
	return s
}

func typeLabel(t int) string {
	switch t {
	case TImage:
		return "image"
	case TScalar:
		return "scalar"
	case TPoint:
		return "point"
	case TMap:
		return "map"
	default:
		return fmt.Sprintf("type(%d)", t)
	}
}
