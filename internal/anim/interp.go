package anim

import (
	"math"

	"ffarmgo/internal/farm"
)

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func smootherstep(u float64) float64 {
	u = clamp01(u)
	return u * u * u * (u*(u*6-15) + 10)
}

func applyEasing(easing string, u float64) float64 {
	if easing == EasingLinear {
		return clamp01(u)
	}
	return smootherstep(u)
}

func catmullRom(p0, p1, p2, p3, t float64) float64 {
	t2 := t * t
	t3 := t2 * t
	return 0.5 * ((2 * p1) +
		(-p0+p2)*t +
		(2*p0-5*p1+4*p2-p3)*t2 +
		(-p0+3*p1-3*p2+p3)*t3)
}

// pchipEval evaluates a monotone Fritsch-Carlson piecewise cubic Hermite
// interpolant on segment [i, i+1] at normalized u in [0, 1].
func pchipEval(times, vals []float64, i int, u float64, easeEndpoints bool) float64 {
	n := len(vals)
	if n == 1 {
		return vals[0]
	}
	if i >= n-1 {
		return vals[n-1]
	}
	slopes := make([]float64, n-1)
	for k := 0; k < n-1; k++ {
		dt := times[k+1] - times[k]
		if dt > 1e-9 {
			slopes[k] = (vals[k+1] - vals[k]) / dt
		}
	}
	tangents := make([]float64, n)
	if !easeEndpoints {
		tangents[0] = slopes[0]
		tangents[n-1] = slopes[n-2]
	}
	for k := 1; k < n-1; k++ {
		d0, d1 := slopes[k-1], slopes[k]
		if d0 == 0 || d1 == 0 || (d0 > 0) != (d1 > 0) {
			tangents[k] = 0
		} else {
			w1 := 2*(times[k+1]-times[k]) + (times[k] - times[k-1])
			w2 := (times[k+1] - times[k]) + 2*(times[k]-times[k-1])
			tangents[k] = (w1 + w2) / (w1/d0 + w2/d1)
		}
	}

	h := times[i+1] - times[i]
	if h <= 1e-9 {
		return vals[i]
	}
	u = clamp01(u)
	u2 := u * u
	u3 := u2 * u
	h00 := 2*u3 - 3*u2 + 1
	h10 := u3 - 2*u2 + u
	h01 := -2*u3 + 3*u2
	h11 := u3 - u2
	return h00*vals[i] + h10*h*tangents[i] + h01*vals[i+1] + h11*h*tangents[i+1]
}

// Evaluate computes the interpolated FrameState at time tSec without mutating p.
func Evaluate(p Project, tSec float64, imgSrc farm.ContinuousSource) FrameState {
	p = p.Clone()
	p.Normalize()
	return EvaluateNormalized(p, tSec, imgSrc)
}

// EvaluateNormalized computes the interpolated FrameState at tSec on an
// already-normalized Project.
func EvaluateNormalized(p Project, tSec float64, imgSrc farm.ContinuousSource) FrameState {
	if math.IsNaN(tSec) || math.IsInf(tSec, 0) {
		tSec = 0
	}

	if len(p.Keyframes) == 0 {
		tEff := max(0.0, tSec)
		grad := farm.RandomGradient(20261205, "angle", nil)
		grad.Angle += p.GradSpinDeg * math.Pi / 180.0 * tEff
		col := farm.DefaultColorizer()
		col.Phase += p.PhaseDrift * tEff
		return FrameState{
			Time:       tEff,
			CX:         0.5,
			CY:         0.5,
			Zoom:       1,
			Viewport:   farm.ViewportFromCenter(0.5, 0.5, 1),
			Colorizer:  col,
			Source:     grad,
			Gradient:   grad,
			Mandelbrot: farm.DefaultMandelbrot(),
			SourceMode: "gradient",
		}
	}

	kfs := append([]Keyframe(nil), p.Keyframes...)
	var tEffect, tCam float64
	if p.Loop && len(kfs) >= 2 {
		dur := max(p.Duration, kfs[len(kfs)-1].Time)
		wrapped := math.Mod(tSec, dur)
		if wrapped < 0 {
			wrapped += dur
		}
		tEffect = wrapped
		tCam = wrapped
		if kfs[len(kfs)-1].Time < dur-1e-6 {
			closing := kfs[0]
			closing.Time = dur
			kfs = append(kfs, closing)
		}
	} else {
		tEffect = max(0.0, tSec)
		tCam = tSec
		if tCam <= kfs[0].Time {
			tCam = kfs[0].Time
		} else if last := kfs[len(kfs)-1].Time; tCam >= last {
			tCam = last
		}
	}

	spinRad := p.GradSpinDeg * math.Pi / 180.0 * tEffect
	drift := p.PhaseDrift * tEffect

	if len(kfs) == 1 || tCam <= kfs[0].Time {
		return singleFrameState(kfs[0], tEffect, drift, spinRad, imgSrc)
	}
	if last := kfs[len(kfs)-1]; tCam >= last.Time {
		return singleFrameState(last, tEffect, drift, spinRad, imgSrc)
	}

	seg := 0
	for i := 0; i < len(kfs)-1; i++ {
		if tCam <= kfs[i+1].Time {
			seg = i
			break
		}
	}
	k0, k1 := kfs[seg], kfs[seg+1]
	span := k1.Time - k0.Time
	u := 0.0
	if span > 1e-9 {
		u = clamp01((tCam - k0.Time) / span)
	}
	if u <= 1e-9 {
		return singleFrameState(k0, tEffect, drift, spinRad, imgSrc)
	}
	if u >= 1-1e-9 {
		return singleFrameState(k1, tEffect, drift, spinRad, imgSrc)
	}

	uEase := applyEasing(p.Easing, u)

	times := make([]float64, len(kfs))
	logZooms := make([]float64, len(kfs))
	for i, k := range kfs {
		times[i] = k.Time
		logZooms[i] = math.Log(k.Zoom)
	}

	l0, l1 := logZooms[seg], logZooms[seg+1]
	var logZoom float64
	if len(kfs) >= 3 && (p.Easing != EasingLinear || p.CameraMode == CameraSpline) {
		easeEnds := p.Easing == EasingEaseInOut && !p.Loop
		logZoom = pchipEval(times, logZooms, seg, u, easeEnds)
	} else {
		logZoom = l0 + uEase*(l1-l0)
	}
	zoom := math.Exp(logZoom)

	var cx, cy float64
	switch p.CameraMode {
	case CameraAutoFocus:
		s0 := 1.0 / k0.Zoom
		s1 := 1.0 / k1.Zoom
		s := 1.0 / zoom
		var w float64
		if math.Abs(l1-l0) > 1e-4 && math.Abs(s0-s1) > 1e-18 {
			w = clamp01((s0 - s) / (s0 - s1))
		} else {
			w = uEase
		}
		cx = k0.CX + w*(k1.CX-k0.CX)
		cy = k0.CY + w*(k1.CY-k0.CY)
	case CameraSpline:
		i0 := max(0, seg-1)
		i3 := min(len(kfs)-1, seg+2)
		cx = catmullRom(kfs[i0].CX, k0.CX, k1.CX, kfs[i3].CX, u)
		cy = catmullRom(kfs[i0].CY, k0.CY, k1.CY, kfs[i3].CY, u)
	default: // CameraLinear
		cx = k0.CX + uEase*(k1.CX-k0.CX)
		cy = k0.CY + uEase*(k1.CY-k0.CY)
	}

	colA := k0.Colorizer
	colB := k1.Colorizer
	cycles := colA.Cycles + uEase*(colB.Cycles-colA.Cycles)
	phase := colA.Phase + uEase*(colB.Phase-colA.Phase) + drift
	relief := colA.Relief + uEase*(colB.Relief-colA.Relief)

	var outColA, outColB farm.ColorizerSpec
	var colMix float64
	outColA = colA
	outColA.Cycles, outColA.Phase, outColA.Relief = cycles, phase, relief
	if colA.Mode != colB.Mode || colA.Palette != colB.Palette {
		outColB = colB
		outColB.Cycles, outColB.Phase, outColB.Relief = cycles, phase, relief
		colMix = uEase
	}

	src, grad, mandel, srcMode := interpSource(k0, k1, uEase, spinRad, imgSrc)

	return FrameState{
		Time:       tEffect,
		CX:         cx,
		CY:         cy,
		Zoom:       zoom,
		Viewport:   farm.ViewportFromCenter(cx, cy, zoom),
		Colorizer:  outColA,
		ColorizerB: outColB,
		ColorMix:   colMix,
		Source:     src,
		Gradient:   grad,
		Mandelbrot: mandel,
		SourceMode: srcMode,
	}
}

func singleFrameState(k Keyframe, tSec, drift, spinRad float64, imgSrc farm.ContinuousSource) FrameState {
	col := k.Colorizer
	col.Phase += drift
	grad := k.Gradient
	grad.Angle += spinRad
	src := sourceForKeyframe(k, spinRad, imgSrc)
	return FrameState{
		Time:       tSec,
		CX:         k.CX,
		CY:         k.CY,
		Zoom:       k.Zoom,
		Viewport:   farm.ViewportFromCenter(k.CX, k.CY, k.Zoom),
		Colorizer:  col,
		Source:     src,
		Gradient:   grad,
		Mandelbrot: k.Mandelbrot,
		SourceMode: k.SourceMode,
	}
}

func sourceForKeyframe(k Keyframe, spinRad float64, imgSrc farm.ContinuousSource) farm.ContinuousSource {
	switch k.SourceMode {
	case "mandelbrot":
		return k.Mandelbrot
	case "image":
		if imgSrc != nil {
			return imgSrc
		}
	}
	g := k.Gradient
	g.Angle += spinRad
	return g
}

func interpSource(k0, k1 Keyframe, t, spinRad float64, imgSrc farm.ContinuousSource) (farm.ContinuousSource, farm.GradientSpec, farm.MandelbrotSpec, string) {
	m0, m1 := k0.SourceMode, k1.SourceMode
	if m0 == m1 {
		switch m0 {
		case "gradient":
			ga := k0.Gradient
			gb := k1.Gradient
			ga.Angle += spinRad
			gb.Angle += spinRad
			src, grad := farm.InterpolateGradient(ga, gb, t)
			return src, grad, k0.Mandelbrot, "gradient"
		case "mandelbrot":
			src, mandel := farm.InterpolateMandelbrot(k0.Mandelbrot, k1.Mandelbrot, t)
			return src, k0.Gradient, mandel, "mandelbrot"
		case "image":
			if imgSrc != nil {
				return imgSrc, k0.Gradient, k0.Mandelbrot, "image"
			}
			ga := k0.Gradient
			ga.Angle += spinRad
			return ga, ga, k0.Mandelbrot, "gradient"
		}
	}

	srcA := sourceForKeyframe(k0, spinRad, imgSrc)
	srcB := sourceForKeyframe(k1, spinRad, imgSrc)
	mode := m0
	if t >= 0.5 {
		mode = m1
	}
	grad := k0.Gradient
	grad.Angle += spinRad
	mandel := k0.Mandelbrot
	if t >= 0.5 {
		grad = k1.Gradient
		grad.Angle += spinRad
		mandel = k1.Mandelbrot
	}
	return farm.BlendedSource{A: srcA, B: srcB, Alpha: t}, grad, mandel, mode
}
