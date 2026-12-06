package farm

import (
	"math"
	"runtime"
	"strings"
	"sync"

	"ffarmgo/internal/x87"
)

// ColorPalettes lists the supported cyclic Mandelbrot color palettes.
var ColorPalettes = []string{"ultra", "fire", "electric", "aurora", "gold", "spectral"}

// ColorizerModes lists the post-evaluation coloring algorithms.
var ColorizerModes = []string{"none", "palette", "cosine", "domain", "stripes", "bump"}

// ColorizerSpec configures Mandelbrot-style coloring on the continuous
// float64 filter output before 8-bit quantization.
type ColorizerSpec struct {
	Mode    string  `json:"mode"`
	Palette string  `json:"palette"`
	Cycles  float64 `json:"cycles"`
	Phase   float64 `json:"phase"`
	Relief  float64 `json:"relief"`
}

// DefaultColorizer returns the default colorizer settings (disabled).
func DefaultColorizer() ColorizerSpec {
	return ColorizerSpec{
		Mode:    "none",
		Palette: "ultra",
		Cycles:  3.0,
		Phase:   0.0,
		Relief:  1.0,
	}
}

type colorStop struct {
	pos     float64
	r, g, b float64
}

func hexStop(pos float64, rgb uint32) colorStop {
	return colorStop{
		pos: pos,
		r:   float64((rgb>>16)&0xff) / 255.0,
		g:   float64((rgb>>8)&0xff) / 255.0,
		b:   float64(rgb&0xff) / 255.0,
	}
}

var fractalPalettes = map[string][]colorStop{
	"ultra": {
		hexStop(0.00, 0x000764),
		hexStop(0.16, 0x206bcb),
		hexStop(0.42, 0xedffff),
		hexStop(0.6425, 0xffaa00),
		hexStop(0.8575, 0x000200),
		hexStop(1.00, 0x000764),
	},
	"fire": {
		hexStop(0.00, 0x06020a),
		hexStop(0.24, 0x7a0b2e),
		hexStop(0.52, 0xf96815),
		hexStop(0.76, 0xfff275),
		hexStop(0.90, 0xffffff),
		hexStop(1.00, 0x06020a),
	},
	"electric": {
		hexStop(0.00, 0x050514),
		hexStop(0.22, 0x290d8a),
		hexStop(0.48, 0x00e5ff),
		hexStop(0.68, 0xf4ffff),
		hexStop(0.84, 0xff1ec8),
		hexStop(1.00, 0x050514),
	},
	"aurora": {
		hexStop(0.00, 0x03101f),
		hexStop(0.24, 0x0fa968),
		hexStop(0.50, 0x5ef2e8),
		hexStop(0.74, 0xc8b6ff),
		hexStop(0.89, 0x3a1c71),
		hexStop(1.00, 0x03101f),
	},
	"gold": {
		hexStop(0.00, 0x0c0806),
		hexStop(0.22, 0x6e3714),
		hexStop(0.50, 0xe6a938),
		hexStop(0.72, 0xfff7dc),
		hexStop(0.88, 0x1b3554),
		hexStop(1.00, 0x0c0806),
	},
	"spectral": {
		hexStop(0.00, 0xff2442),
		hexStop(1.0/9.0, 0xff7b00),
		hexStop(2.0/9.0, 0xffd60a),
		hexStop(3.0/9.0, 0x2ec46b),
		hexStop(4.0/9.0, 0x00bbf9),
		hexStop(5.0/9.0, 0x3a56ff),
		hexStop(6.0/9.0, 0x9b2cff),
		hexStop(7.0/9.0, 0x000000),
		hexStop(8.0/9.0, 0xffffff),
		hexStop(1.00, 0xff2442),
	},
}

type cosineTriple struct {
	a, b, c, d [3]float64
}

var cosinePalettes = map[string]cosineTriple{
	"ultra": {
		a: [3]float64{0.50, 0.50, 0.50},
		b: [3]float64{0.50, 0.50, 0.50},
		c: [3]float64{1.00, 1.00, 1.00},
		d: [3]float64{0.00, 0.10, 0.20},
	},
	"fire": {
		a: [3]float64{0.52, 0.42, 0.28},
		b: [3]float64{0.48, 0.45, 0.30},
		c: [3]float64{1.00, 1.00, 1.00},
		d: [3]float64{0.00, 0.15, 0.35},
	},
	"electric": {
		a: [3]float64{0.50, 0.50, 0.55},
		b: [3]float64{0.50, 0.50, 0.45},
		c: [3]float64{1.00, 1.00, 1.00},
		d: [3]float64{0.30, 0.20, 0.20},
	},
	"aurora": {
		a: [3]float64{0.42, 0.52, 0.55},
		b: [3]float64{0.42, 0.48, 0.45},
		c: [3]float64{1.00, 1.00, 0.80},
		d: [3]float64{0.55, 0.15, 0.05},
	},
	"gold": {
		a: [3]float64{0.52, 0.46, 0.38},
		b: [3]float64{0.46, 0.42, 0.38},
		c: [3]float64{1.00, 1.00, 1.00},
		d: [3]float64{0.05, 0.14, 0.38},
	},
	"spectral": {
		a: [3]float64{0.50, 0.50, 0.50},
		b: [3]float64{0.50, 0.50, 0.50},
		c: [3]float64{1.00, 1.00, 1.00},
		d: [3]float64{0.00, 0.33, 0.67},
	},
}

func wrapFrac(t float64) float64 {
	if math.IsNaN(t) || math.IsInf(t, 0) {
		return 0
	}
	u := t - math.Floor(t)
	if u < 0 || u >= 1 {
		return 0
	}
	return u
}

// SampleFractalPalette samples a closed-loop palette preset periodically at t
// using cosine smoothing between stops.
func SampleFractalPalette(preset string, t float64) (r, g, b float64) {
	stops, ok := fractalPalettes[strings.ToLower(strings.TrimSpace(preset))]
	if !ok {
		stops = fractalPalettes["ultra"]
	}
	u := wrapFrac(t)
	for i := 1; i < len(stops); i++ {
		s0, s1 := stops[i-1], stops[i]
		if u <= s1.pos || i == len(stops)-1 {
			span := s1.pos - s0.pos
			if span <= 1e-12 {
				return s1.r, s1.g, s1.b
			}
			f := clamp01((u - s0.pos) / span)
			f = 0.5 - 0.5*math.Cos(f*math.Pi)
			return s0.r + (s1.r-s0.r)*f, s0.g + (s1.g-s0.g)*f, s0.b + (s1.b-s0.b)*f
		}
	}
	s := stops[0]
	return s.r, s.g, s.b
}

// SampleCosinePalette evaluates IQ-style trigonometric color harmonics
// clamp01(a + b*cos(2π*(c*t + d))) for the named preset.
func SampleCosinePalette(preset string, t float64) (r, g, b float64) {
	p, ok := cosinePalettes[strings.ToLower(strings.TrimSpace(preset))]
	if !ok {
		p = cosinePalettes["ultra"]
	}
	if math.IsNaN(t) || math.IsInf(t, 0) {
		t = 0
	}
	r = clamp01(p.a[0] + p.b[0]*math.Cos(2*math.Pi*(p.c[0]*t+p.d[0])))
	g = clamp01(p.a[1] + p.b[1]*math.Cos(2*math.Pi*(p.c[1]*t+p.d[1])))
	b = clamp01(p.a[2] + p.b[2]*math.Cos(2*math.Pi*(p.c[2]*t+p.d[2])))
	return r, g, b
}

func hsvToRGB(h, s, v float64) (r, g, b float64) {
	h = wrapFrac(h) * 6.0
	s = clamp01(s)
	v = clamp01(v)
	i := int(math.Floor(h))
	f := h - float64(i)
	p := v * (1 - s)
	q := v * (1 - s*f)
	t := v * (1 - s*(1-f))
	switch i % 6 {
	case 0:
		return v, t, p
	case 1:
		return q, v, p
	case 2:
		return p, v, t
	case 3:
		return p, q, v
	case 4:
		return t, p, v
	default:
		return v, p, q
	}
}

func sanitizeFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// ApplyColorizer maps w*h*3 continuous float64 filter outputs through a
// Mandelbrot-style coloring algorithm and encodes an 8-bit RGB Frame.
func ApplyColorizer(raw []float64, w, h int, spec ColorizerSpec) *Frame {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	cycles := spec.Cycles
	if cycles <= 0 || math.IsNaN(cycles) || math.IsInf(cycles, 0) {
		cycles = 3.0
	}
	phase := sanitizeFloat(spec.Phase)
	relief := spec.Relief
	if math.IsNaN(relief) || math.IsInf(relief, 0) || relief < 0 {
		relief = 1.0
	} else if relief > 4 {
		relief = 4
	}
	mode := strings.ToLower(strings.TrimSpace(spec.Mode))

	n := w * h
	pot := make([]float64, n)
	for i := 0; i < n; i++ {
		idx := i * 3
		r := sanitizeFloat(raw[idx])
		g := sanitizeFloat(raw[idx+1])
		b := sanitizeFloat(raw[idx+2])
		pot[i] = 0.299*r + 0.587*g + 0.114*b
	}

	// Precompute normalized light & half-vector for bump mode.
	lx, ly, lz := 0.55, -0.55, 0.63
	lLen := math.Sqrt(lx*lx + ly*ly + lz*lz)
	lx, ly, lz = lx/lLen, ly/lLen, lz/lLen
	hx, hy, hz := lx, ly, lz+1.0
	hLen := math.Sqrt(hx*hx + hy*hy + hz*hz)
	hx, hy, hz = hx/hLen, hy/hLen, hz/hLen

	out := &Frame{W: w, H: h, Planes: 3, Channels: 3, Pix: make([]byte, n*3)}
	colorRowRange := func(ya, yb int) {
		for y := ya; y < yb; y++ {
			ym := max(0, y-1)
			yp := min(h-1, y+1)
			for x := 0; x < w; x++ {
				i := y*w + x
				idx := i * 3
				var rr, gg, bb float64

				switch mode {
				case "cosine":
					rr, gg, bb = SampleCosinePalette(spec.Palette, pot[i]*cycles+phase)
				case "domain":
					r0 := sanitizeFloat(raw[idx])
					g0 := sanitizeFloat(raw[idx+1])
					b0 := sanitizeFloat(raw[idx+2])
					if math.Abs(r0-g0)+math.Abs(g0-b0) > 1e-6 {
						angle := math.Atan2(g0-0.5, r0-0.5) / (2 * math.Pi)
						mag := math.Hypot(r0-0.5, g0-0.5)
						hue := angle*cycles + phase
						val := 0.35 + 0.65*(0.5+0.5*math.Cos(2*math.Pi*(mag*cycles*2+b0)))
						rr, gg, bb = hsvToRGB(hue, 0.85, val)
					} else {
						hue := pot[i]*cycles + phase
						val := 0.45 + 0.55*(0.5+0.5*math.Sin(2*math.Pi*pot[i]*cycles*2))
						rr, gg, bb = hsvToRGB(hue, 0.85, val)
					}
				case "stripes":
					rr, gg, bb = SampleFractalPalette(spec.Palette, pot[i]*cycles+phase)
					stripeAmp := clamp01(0.35 * relief)
					mod := 1.0 - stripeAmp*(0.5-0.5*math.Cos(2*math.Pi*pot[i]*cycles*4))
					rr, gg, bb = rr*mod, gg*mod, bb*mod
				case "bump":
					rr, gg, bb = SampleFractalPalette(spec.Palette, pot[i]*cycles+phase)
					xm := max(0, x-1)
					xp := min(w-1, x+1)
					gx := (pot[y*w+xp] - pot[y*w+xm]) * 0.5
					gy := (pot[yp*w+x] - pot[ym*w+x]) * 0.5
					k := 18.0 * relief
					nx, ny, nz := -gx*k, -gy*k, 1.0
					nLen := math.Sqrt(nx*nx + ny*ny + nz*nz)
					nx, ny, nz = nx/nLen, ny/nLen, nz/nLen
					diff := max(0.0, nx*lx+ny*ly+nz*lz)
					specDot := max(0.0, nx*hx+ny*hy+nz*hz)
					specLight := math.Pow(specDot, 24.0) * 0.45 * min(relief, 2.0)
					shade := 0.28 + 0.85*diff
					rr = clamp01(rr*shade + specLight)
					gg = clamp01(gg*shade + specLight)
					bb = clamp01(bb*shade + specLight)
				default: // "palette"
					rr, gg, bb = SampleFractalPalette(spec.Palette, pot[i]*cycles+phase)
				}

				out.Pix[idx] = uint8(clamp01(rr)*255 + 0.5)
				out.Pix[idx+1] = uint8(clamp01(gg)*255 + 0.5)
				out.Pix[idx+2] = uint8(clamp01(bb)*255 + 0.5)
			}
		}
	}

	workers := runtime.GOMAXPROCS(0)
	if n < 1<<16 || h < 2 || workers <= 1 {
		colorRowRange(0, h)
		return out
	}
	workers = min(workers, h)
	var wg sync.WaitGroup
	for t := 0; t < workers; t++ {
		ya := t * h / workers
		yb := (t + 1) * h / workers
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			colorRowRange(a, b)
		}(ya, yb)
	}
	wg.Wait()
	return out
}

func encodeRawFrame(raw []float64, w, h int) *Frame {
	n := w * h
	out := &Frame{W: w, H: h, Planes: 3, Channels: 3, Pix: make([]byte, n*3)}
	for i := 0; i < n*3; i++ {
		out.Pix[i] = x87.Encode(raw[i])
	}
	return out
}

// ApplyColorizerBlend renders a smooth blend between two ColorizerSpec settings
// from a single continuous float64 evaluation buffer.
func ApplyColorizerBlend(raw []float64, w, h int, a, b ColorizerSpec, mix float64) *Frame {
	mix = clamp01(mix)
	renderOne := func(spec ColorizerSpec) *Frame {
		if spec.Mode == "" || spec.Mode == "none" {
			return encodeRawFrame(raw, w, h)
		}
		return ApplyColorizer(raw, w, h, spec)
	}
	if mix <= 1e-6 {
		return renderOne(a)
	}
	if mix >= 1-1e-6 {
		return renderOne(b)
	}
	fa := renderOne(a)
	fb := renderOne(b)
	inv := 1.0 - mix
	out := &Frame{W: w, H: h, Planes: 3, Channels: 3, Pix: make([]byte, len(fa.Pix))}
	for i := range out.Pix {
		out.Pix[i] = uint8(float64(fa.Pix[i])*inv + float64(fb.Pix[i])*mix + 0.5)
	}
	return out
}
