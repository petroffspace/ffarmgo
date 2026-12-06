package farm

import (
	"math"
	"strings"
)

// MandelbrotKinds lists the supported escape-time complex-plane fractal types.
var MandelbrotKinds = []string{"mandelbrot", "julia", "burningship", "tricorn"}

// MandelbrotColorings lists the continuous coloring formulas for MandelbrotSpec.
var MandelbrotColorings = []string{"smooth", "orbit_circle", "orbit_cross", "orbit_stalks"}

// MandelbrotSpec defines a resolution-independent escape-time fractal source
// implementing ContinuousSource.
type MandelbrotSpec struct {
	Kind     string  `json:"kind"`
	Coloring string  `json:"coloring"`
	Palette  string  `json:"palette"`
	CenterX  float64 `json:"cx"`
	CenterY  float64 `json:"cy"`
	Scale    float64 `json:"scale"`
	JuliaRe  float64 `json:"juliaRe"`
	JuliaIm  float64 `json:"juliaIm"`
	MaxIter  int     `json:"maxIter"`
	Cycles   float64 `json:"cycles"`
	Phase    float64 `json:"phase"`
}

// DefaultMandelbrot returns a balanced initial Mandelbrot source configuration.
func DefaultMandelbrot() MandelbrotSpec {
	return MandelbrotSpec{
		Kind:     "mandelbrot",
		Coloring: "smooth",
		Palette:  "ultra",
		CenterX:  -0.5,
		CenterY:  0.0,
		Scale:    3.0,
		JuliaRe:  -0.74543,
		JuliaIm:  0.11301,
		MaxIter:  160,
		Cycles:   1.5,
		Phase:    0.0,
	}
}

// RGBAtUV evaluates the Mandelbrot / Julia family at normalized coordinates
// (u, v) without mirror folding so deep zoom tracks straight into the complex plane.
func (ms MandelbrotSpec) RGBAtUV(u, v float64) (r, g, b float64) {
	if math.IsNaN(u) || math.IsInf(u, 0) || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, 0, 0
	}
	scale := ms.Scale
	if math.IsNaN(scale) || math.IsInf(scale, 0) || scale < 1e-13 {
		scale = 1e-13
	}
	maxIter := ms.MaxIter
	if maxIter < 16 {
		maxIter = 16
	} else if maxIter > 1024 {
		maxIter = 1024
	}
	cycles := ms.Cycles
	if cycles <= 0 || math.IsNaN(cycles) || math.IsInf(cycles, 0) {
		cycles = 1.5
	}
	phase := sanitizeFloat(ms.Phase)

	cxCenter := sanitizeFloat(ms.CenterX)
	cyCenter := sanitizeFloat(ms.CenterY)
	x0 := cxCenter + (u-0.5)*scale
	y0 := cyCenter + (v-0.5)*scale

	kind := strings.ToLower(strings.TrimSpace(ms.Kind))
	coloring := strings.ToLower(strings.TrimSpace(ms.Coloring))

	// Fast cardioid and period-2 bulb check for smooth Mandelbrot.
	if (kind == "" || kind == "mandelbrot") && (coloring == "" || coloring == "smooth") {
		y2 := y0 * y0
		q := (x0-0.25)*(x0-0.25) + y2
		if q*(q+(x0-0.25)) <= 0.25*y2 || (x0+1.0)*(x0+1.0)+y2 <= 0.0625 {
			return 0, 0, 0
		}
	}

	var zr, zi, cr, ci float64
	if kind == "julia" {
		zr, zi = x0, y0
		cr, ci = sanitizeFloat(ms.JuliaRe), sanitizeFloat(ms.JuliaIm)
	} else {
		zr, zi = 0, 0
		cr, ci = x0, y0
	}

	const escapeR2 = 65536.0 // 256^2 for accurate smooth fractional escape
	trackOrbit := coloring == "orbit_circle" || coloring == "orbit_cross" || coloring == "orbit_stalks"
	minCircle := 1e9
	minCross := 1e9

	n := 0
	var zr2, zi2 float64
	for n < maxIter {
		zr2 = zr * zr
		zi2 = zi * zi
		r2 := zr2 + zi2
		if r2 > escapeR2 {
			break
		}
		if trackOrbit && n > 0 {
			dCircle := math.Abs(math.Sqrt(r2) - 1.0)
			if dCircle < minCircle {
				minCircle = dCircle
			}
			dCross := min(math.Abs(zr), math.Abs(zi))
			if dCross < minCross {
				minCross = dCross
			}
		}

		switch kind {
		case "burningship":
			azr := math.Abs(zr)
			azi := math.Abs(zi)
			zi = 2.0*azr*azi + ci
			zr = zr2 - zi2 + cr
		case "tricorn":
			zi = -2.0*zr*zi + ci
			zr = zr2 - zi2 + cr
		default: // "mandelbrot" or "julia"
			zi = 2.0*zr*zi + ci
			zr = zr2 - zi2 + cr
		}
		n++
	}

	escaped := n < maxIter
	var nuTerm float64
	if escaped {
		r2 := zr*zr + zi*zi
		if r2 < 4.0 {
			r2 = 4.0
		}
		nu := float64(n) + 1.0 - math.Log2(0.5*math.Log2(r2))
		if nu < 0 || math.IsNaN(nu) {
			nu = 0
		}
		nuTerm = math.Log(1.0+nu) * 0.28
	}

	switch coloring {
	case "orbit_circle":
		if minCircle > 1e8 {
			minCircle = 0
		}
		rr, gg, bb := SampleFractalPalette(ms.Palette, minCircle*1.5*cycles+phase)
		dim := 0.25 + 0.75*math.Exp(-1.2*minCircle)
		return rr * dim, gg * dim, bb * dim
	case "orbit_cross":
		if minCross > 1e8 {
			minCross = 0
		}
		return SampleFractalPalette(ms.Palette, math.Sqrt(minCross)*1.4*cycles+phase)
	case "orbit_stalks":
		if minCross > 1e8 {
			minCross = 0
		}
		glow := math.Exp(-5.0 * minCross)
		rr, gg, bb := SampleFractalPalette(ms.Palette, (glow*1.2+nuTerm)*cycles+phase)
		mul := 0.15 + 0.85*clamp01(glow+0.45)
		return rr * mul, gg * mul, bb * mul
	default: // "smooth"
		if !escaped {
			return 0, 0, 0
		}
		return SampleFractalPalette(ms.Palette, nuTerm*cycles+phase)
	}
}

// PreviewFrame renders the Mandelbrot/Julia source directly into an RGB Frame.
func (ms MandelbrotSpec) PreviewFrame(w, h int) *Frame {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	f := &Frame{W: w, H: h, Planes: 3, Channels: 3, Pix: make([]byte, w*h*3)}
	for y := 0; y < h; y++ {
		v := float64(y) / float64(h)
		for x := 0; x < w; x++ {
			u := float64(x) / float64(w)
			r, g, b := ms.RGBAtUV(u, v)
			i := (y*w + x) * 3
			f.Pix[i] = uint8(clamp01(r)*255 + 0.5)
			f.Pix[i+1] = uint8(clamp01(g)*255 + 0.5)
			f.Pix[i+2] = uint8(clamp01(b)*255 + 0.5)
		}
	}
	return f
}

// InterpolateMandelbrot smoothly interpolates between two MandelbrotSpec states,
// cross-fading via BlendedSource when kind, coloring, or palette differs.
func InterpolateMandelbrot(a, b MandelbrotSpec, t float64) (ContinuousSource, MandelbrotSpec) {
	t = clamp01(t)
	sa := max(a.Scale, 1e-13)
	sb := max(b.Scale, 1e-13)
	scale := math.Exp(math.Log(sa)*(1-t) + math.Log(sb)*t)
	iter := int(math.Round(float64(a.MaxIter)*(1-t) + float64(b.MaxIter)*t))

	spec := MandelbrotSpec{
		Kind:     a.Kind,
		Coloring: a.Coloring,
		Palette:  a.Palette,
		CenterX:  a.CenterX + (b.CenterX-a.CenterX)*t,
		CenterY:  a.CenterY + (b.CenterY-a.CenterY)*t,
		Scale:    scale,
		JuliaRe:  a.JuliaRe + (b.JuliaRe-a.JuliaRe)*t,
		JuliaIm:  a.JuliaIm + (b.JuliaIm-a.JuliaIm)*t,
		MaxIter:  iter,
		Cycles:   a.Cycles + (b.Cycles-a.Cycles)*t,
		Phase:    a.Phase + (b.Phase-a.Phase)*t,
	}
	if t >= 0.5 {
		if b.Kind != "" {
			spec.Kind = b.Kind
		}
		if b.Coloring != "" {
			spec.Coloring = b.Coloring
		}
		if b.Palette != "" {
			spec.Palette = b.Palette
		}
	}
	if a.Kind == b.Kind && a.Coloring == b.Coloring && a.Palette == b.Palette {
		return spec, spec
	}
	ma := spec
	ma.Kind, ma.Coloring, ma.Palette = a.Kind, a.Coloring, a.Palette
	mb := spec
	mb.Kind, mb.Coloring, mb.Palette = b.Kind, b.Coloring, b.Palette
	return BlendedSource{A: ma, B: mb, Alpha: t}, spec
}
