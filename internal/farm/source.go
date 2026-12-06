package farm

import (
	"math"
	"math/rand"
	"sort"
	"strings"
)

// ContinuousSource evaluates a source image at normalized coordinates
// (u, v) in continuous [0, 1] space, returning RGB values in [0, 1].
type ContinuousSource interface {
	RGBAtUV(u, v float64) (r, g, b float64)
}

// NamedColor is one entry of the procedural gradient palette.
type NamedColor struct {
	Name string  `json:"name"`
	Hex  string  `json:"hex"`
	R    float64 `json:"r"`
	G    float64 `json:"g"`
	B    float64 `json:"b"`
}

func rgbHex(name, hex string, r, g, b uint8) NamedColor {
	return NamedColor{
		Name: name,
		Hex:  hex,
		R:    float64(r) / 255.0,
		G:    float64(g) / 255.0,
		B:    float64(b) / 255.0,
	}
}

// Palette defines the 7 spectral colors plus black and white.
var Palette = []NamedColor{
	rgbHex("red", "#ff2442", 0xff, 0x24, 0x42),
	rgbHex("orange", "#ff7b00", 0xff, 0x7b, 0x00),
	rgbHex("yellow", "#ffd60a", 0xff, 0xd6, 0x0a),
	rgbHex("green", "#2ec46b", 0x2e, 0xc4, 0x6b),
	rgbHex("cyan", "#00bbf9", 0x00, 0xbb, 0xf9),
	rgbHex("blue", "#3a56ff", 0x3a, 0x56, 0xff),
	rgbHex("violet", "#9b2cff", 0x9b, 0x2c, 0xff),
	rgbHex("black", "#000000", 0x00, 0x00, 0x00),
	rgbHex("white", "#ffffff", 0xff, 0xff, 0xff),
}

// GradientStyles lists the supported procedural gradient geometries.
var GradientStyles = []string{"linear", "radial", "angle", "reflected", "diamond"}

// GradientStop is one color stop in a procedural gradient.
type GradientStop struct {
	Pos float64 `json:"pos"`
	R   float64 `json:"r"`
	G   float64 `json:"g"`
	B   float64 `json:"b"`
}

// GradientSpec describes a resolution-independent procedural gradient.
type GradientSpec struct {
	Style   string         `json:"style"`
	Stops   []GradientStop `json:"stops"`
	Angle   float64        `json:"angle"`
	CenterX float64        `json:"cx"`
	CenterY float64        `json:"cy"`
	Scale   float64        `json:"scale"`
	Seed    int64          `json:"seed"`
	Colors  []string       `json:"colors"`
}

// mirrorUV folds any coordinate continuously into [0, 1] with mirror
// symmetry across integer boundaries, matching mirror(x, w).
func mirrorUV(t float64) float64 {
	if math.IsNaN(t) || math.IsInf(t, 0) {
		return 0
	}
	tile := math.Floor(t)
	frac := t - tile
	if int64(tile)&1 != 0 {
		return 1 - frac
	}
	return frac
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func validStyle(style string) bool {
	for _, s := range GradientStyles {
		if s == style {
			return true
		}
	}
	return false
}

// RandomGradient creates a procedural gradient seeded deterministically.
// When style is "" or "random", one of the 5 GradientStyles is chosen.
// If allowedColors has fewer than 2 recognized palette names, all 9
// palette colors are used.
func RandomGradient(seed int64, style string, allowedColors []string) GradientSpec {
	rng := rand.New(rand.NewSource(seed))

	style = strings.ToLower(strings.TrimSpace(style))
	if !validStyle(style) {
		style = GradientStyles[rng.Intn(len(GradientStyles))]
	}

	byName := make(map[string]NamedColor, len(Palette))
	for _, c := range Palette {
		byName[c.Name] = c
	}

	var pool []NamedColor
	var usedNames []string
	seen := make(map[string]bool, len(Palette))
	for _, raw := range allowedColors {
		name := strings.ToLower(strings.TrimSpace(raw))
		if c, ok := byName[name]; ok && !seen[name] {
			seen[name] = true
			pool = append(pool, c)
			usedNames = append(usedNames, name)
		}
	}
	if len(pool) < 2 {
		pool = append([]NamedColor(nil), Palette...)
		usedNames = make([]string, len(Palette))
		for i, c := range Palette {
			usedNames[i] = c.Name
		}
	}

	rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })

	maxK := min(len(pool), 7)
	k := 2
	if maxK > 2 {
		k = 2 + rng.Intn(maxK-1)
	}

	stops := make([]GradientStop, k)
	for i := 0; i < k; i++ {
		var pos float64
		switch i {
		case 0:
			pos = 0
		case k - 1:
			pos = 1
		default:
			base := float64(i) / float64(k-1)
			jitter := (rng.Float64() - 0.5) * (0.6 / float64(k-1))
			pos = clamp01(base + jitter)
		}
		c := pool[i]
		stops[i] = GradientStop{Pos: pos, R: c.R, G: c.G, B: c.B}
	}
	sort.Slice(stops, func(i, j int) bool { return stops[i].Pos < stops[j].Pos })
	stops[0].Pos = 0
	stops[len(stops)-1].Pos = 1

	return GradientSpec{
		Style:   style,
		Stops:   stops,
		Angle:   rng.Float64() * 2 * math.Pi,
		CenterX: 0.25 + rng.Float64()*0.5,
		CenterY: 0.25 + rng.Float64()*0.5,
		Scale:   0.65 + rng.Float64()*0.6,
		Seed:    seed,
		Colors:  usedNames,
	}
}

// RGBAtUV evaluates the procedural gradient continuously at (u, v).
func (gs GradientSpec) RGBAtUV(u, v float64) (r, g, b float64) {
	u = mirrorUV(u)
	v = mirrorUV(v)

	cx := gs.CenterX
	cy := gs.CenterY
	dx := u - cx
	dy := v - cy
	ca := math.Cos(gs.Angle)
	sa := math.Sin(gs.Angle)
	rx := dx*ca + dy*sa
	ry := -dx*sa + dy*ca

	sc := gs.Scale
	if sc < 1e-4 {
		sc = 1e-4
	}

	var t float64
	switch gs.Style {
	case "radial":
		t = clamp01(math.Hypot(dx, dy) / (0.5 * sc))
	case "angle":
		t = math.Atan2(ry, rx) / (2 * math.Pi)
		if t < 0 {
			t += 1
		}
		t = clamp01(t)
	case "reflected":
		t = clamp01(math.Abs(rx) / (0.5 * sc))
	case "diamond":
		t = clamp01((math.Abs(rx) + math.Abs(ry)) / (0.5 * sc))
	default: // "linear"
		t = clamp01(0.5 + rx/sc)
	}

	return sampleStops(gs.Stops, t)
}

func sampleStops(stops []GradientStop, t float64) (r, g, b float64) {
	if len(stops) == 0 {
		return t, t, t
	}
	if len(stops) == 1 || t <= stops[0].Pos {
		s := stops[0]
		return s.R, s.G, s.B
	}
	last := stops[len(stops)-1]
	if t >= last.Pos {
		return last.R, last.G, last.B
	}
	for i := 1; i < len(stops); i++ {
		s0, s1 := stops[i-1], stops[i]
		if t <= s1.Pos {
			span := s1.Pos - s0.Pos
			if span <= 1e-12 {
				return s1.R, s1.G, s1.B
			}
			f := (t - s0.Pos) / span
			return s0.R + (s1.R-s0.R)*f, s0.G + (s1.G-s0.G)*f, s0.B + (s1.B-s0.B)*f
		}
	}
	return last.R, last.G, last.B
}

// BlendedSource cross-fades two ContinuousSource instances by Alpha in [0, 1].
type BlendedSource struct {
	A, B  ContinuousSource
	Alpha float64
}

// RGBAtUV evaluates and blends A and B at (u, v).
func (bs BlendedSource) RGBAtUV(u, v float64) (r, g, b float64) {
	m := clamp01(bs.Alpha)
	if bs.A == nil && bs.B == nil {
		return 0, 0, 0
	}
	if bs.A == nil || m >= 1-1e-9 {
		return bs.B.RGBAtUV(u, v)
	}
	if bs.B == nil || m <= 1e-9 {
		return bs.A.RGBAtUV(u, v)
	}
	r0, g0, b0 := bs.A.RGBAtUV(u, v)
	r1, g1, b1 := bs.B.RGBAtUV(u, v)
	return r0 + (r1-r0)*m, g0 + (g1-g0)*m, b0 + (b1-b0)*m
}

// InterpolateGradient morphs stops (even across mismatched stop counts),
// shortest-arc angle, log-space scale, and center between two gradients.
// When styles differ, it returns a BlendedSource cross-fading the two styles.
func InterpolateGradient(a, b GradientSpec, t float64) (ContinuousSource, GradientSpec) {
	t = clamp01(t)

	// Sorted deduplicated union of stop positions.
	allPos := make([]float64, 0, len(a.Stops)+len(b.Stops)+2)
	allPos = append(allPos, 0, 1)
	for _, s := range a.Stops {
		allPos = append(allPos, clamp01(s.Pos))
	}
	for _, s := range b.Stops {
		allPos = append(allPos, clamp01(s.Pos))
	}
	sort.Float64s(allPos)
	uniq := make([]float64, 0, len(allPos))
	for _, p := range allPos {
		if len(uniq) == 0 || p-uniq[len(uniq)-1] > 1e-6 {
			uniq = append(uniq, p)
		}
	}

	stops := make([]GradientStop, len(uniq))
	for i, p := range uniq {
		r0, g0, b0 := sampleStops(a.Stops, p)
		r1, g1, b1 := sampleStops(b.Stops, p)
		stops[i] = GradientStop{
			Pos: p,
			R:   r0 + (r1-r0)*t,
			G:   g0 + (g1-g0)*t,
			B:   b0 + (b1-b0)*t,
		}
	}

	// Shortest-arc angular interpolation.
	da := math.Mod(b.Angle-a.Angle+math.Pi, 2*math.Pi)
	if da < 0 {
		da += 2 * math.Pi
	}
	da -= math.Pi
	angle := a.Angle + t*da

	sa := max(a.Scale, 0.05)
	sb := max(b.Scale, 0.05)
	scale := math.Exp(math.Log(sa)*(1-t) + math.Log(sb)*t)

	cx := a.CenterX + (b.CenterX-a.CenterX)*t
	cy := a.CenterY + (b.CenterY-a.CenterY)*t

	style := a.Style
	if t >= 0.5 && b.Style != "" {
		style = b.Style
	}
	spec := GradientSpec{
		Style:   style,
		Stops:   stops,
		Angle:   angle,
		CenterX: cx,
		CenterY: cy,
		Scale:   scale,
		Seed:    a.Seed,
		Colors:  a.Colors,
	}
	if a.Style == b.Style || a.Style == "" || b.Style == "" {
		return spec, spec
	}
	ga := spec
	ga.Style = a.Style
	gb := spec
	gb.Style = b.Style
	return BlendedSource{A: ga, B: gb, Alpha: t}, spec
}

// PreviewFrame renders the gradient directly into an RGB Frame of size w×h.
func (gs GradientSpec) PreviewFrame(w, h int) *Frame {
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
			r, g, b := gs.RGBAtUV(u, v)
			i := (y*w + x) * 3
			f.Pix[i] = uint8(clamp01(r)*255 + 0.5)
			f.Pix[i+1] = uint8(clamp01(g)*255 + 0.5)
			f.Pix[i+2] = uint8(clamp01(b)*255 + 0.5)
		}
	}
	return f
}

// BilinearFrameSource wraps an 8-bit Frame as a ContinuousSource using
// mirror-tiled bilinear interpolation.
type BilinearFrameSource struct {
	Frame *Frame
}

// RGBAtUV samples the wrapped frame continuously using bilinear interpolation.
func (s BilinearFrameSource) RGBAtUV(u, v float64) (r, g, b float64) {
	f := s.Frame
	if f == nil || f.W <= 0 || f.H <= 0 || len(f.Pix) == 0 {
		return 0, 0, 0
	}
	fx := mirrorUV(u) * float64(f.W-1)
	fy := mirrorUV(v) * float64(f.H-1)

	x0 := int(math.Floor(fx))
	y0 := int(math.Floor(fy))
	if x0 < 0 {
		x0 = 0
	} else if x0 >= f.W {
		x0 = f.W - 1
	}
	if y0 < 0 {
		y0 = 0
	} else if y0 >= f.H {
		y0 = f.H - 1
	}
	x1 := min(x0+1, f.W-1)
	y1 := min(y0+1, f.H-1)

	tx := fx - float64(x0)
	ty := fy - float64(y0)

	r00, g00, b00 := frameRGB(f, x0, y0)
	r10, g10, b10 := frameRGB(f, x1, y0)
	r01, g01, b01 := frameRGB(f, x0, y1)
	r11, g11, b11 := frameRGB(f, x1, y1)

	r0 := r00 + (r10-r00)*tx
	r1 := r01 + (r11-r01)*tx
	g0 := g00 + (g10-g00)*tx
	g1 := g01 + (g11-g01)*tx
	b0 := b00 + (b10-b00)*tx
	b1 := b01 + (b11-b01)*tx

	return (r0 + (r1-r0)*ty) * inv255, (g0 + (g1-g0)*ty) * inv255, (b0 + (b1-b0)*ty) * inv255
}

func frameRGB(f *Frame, x, y int) (r, g, b float64) {
	p := f.at(x, y)
	if f.Planes < 3 {
		v := float64(p[0])
		return v, v, v
	}
	return float64(p[0]), float64(p[1]), float64(p[2])
}
