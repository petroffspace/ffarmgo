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
		return fractalBaseLevel
	}
	level := int(math.Ceil(math.Log2(density)))
	if level < fractalBaseLevel {
		return fractalBaseLevel
	}
	if level > fractalMaxLevel {
		return fractalMaxLevel
	}
	return level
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
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	if vp.DU == 0 || vp.DV == 0 {
		vp = Viewport{U0: 0, V0: 0, DU: 1, DV: 1}
	}
	level := TargetFractalLevel(vp, w, h)

	eng := &Engine{
		perm:          zp.perm,
		dither:        rng.FromState(rng.DitherState),
		PlasmaN:       256,
		src:           unitSource{},
		FractalPlasma: true,
		ContinuousSrc: zp.src,
		fractalLevel:  level,
	}
	root := cloneTree(zp.root, map[*Node]*Node{})
	ctx := &Ctx{Mask: DepPixel | DepCoord}

	if col.Mode == "" || col.Mode == "none" {
		out := &Frame{
			W:        w,
			H:        h,
			Planes:   3,
			Channels: 3,
			Pix:      make([]byte, w*h*3),
		}
		p := &stripPass{
			e:        eng,
			src:      out,
			out:      out,
			w:        int32(w),
			h:        int32(h),
			root:     root,
			rootType: zp.rootType,
			vp:       vp,
		}
		if n := eng.workers(w * h); n > 1 && h > 1 && eng.renderParallel(p, ctx, n) {
			return out, level
		}
		p.rows(eng.dither, ctx, 0, int32(h), -1)
		return out, level
	}

	raw := make([]float64, w*h*3)
	dummy := &Frame{W: w, H: h, Planes: 3, Channels: 3}
	p := &stripPass{
		e:        eng,
		src:      dummy,
		out:      dummy,
		w:        int32(w),
		h:        int32(h),
		root:     root,
		rootType: zp.rootType,
		vp:       vp,
		rawOut:   raw,
	}
	if n := eng.workers(w * h); n > 1 && h > 1 && eng.renderParallel(p, ctx, n) {
		return ApplyColorizer(raw, w, h, col), level
	}
	p.rows(eng.dither, ctx, 0, int32(h), -1)
	return ApplyColorizer(raw, w, h, col), level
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
