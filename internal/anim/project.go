package anim

import (
	"math"
	"sort"

	"ffarmgo/internal/farm"
)

// CameraMode constants control how (cx, cy, zoom) moves between keyframes.
const (
	CameraAutoFocus = "autofocus"
	CameraSpline    = "spline"
	CameraLinear    = "linear"
)

// Easing constants control segment time curves.
const (
	EasingEaseInOut  = "easeInOut"
	EasingLinear     = "linear"
	EasingCatmullRom = "catmullRom"
)

// Keyframe captures camera, coloring, and source state at a timestamp.
type Keyframe struct {
	ID         string              `json:"id"`
	Time       float64             `json:"time"`
	CX         float64             `json:"cx"`
	CY         float64             `json:"cy"`
	Zoom       float64             `json:"zoom"`
	Colorizer  farm.ColorizerSpec  `json:"colorizer"`
	SourceMode string              `json:"sourceMode"`
	Gradient   farm.GradientSpec   `json:"gradient"`
	Mandelbrot farm.MandelbrotSpec `json:"mandelbrot"`
}

// Project defines a complete keyframed animation timeline.
type Project struct {
	Version     int        `json:"version"`
	FPS         int        `json:"fps"`
	Duration    float64    `json:"duration"`
	Loop        bool       `json:"loop"`
	CameraMode  string     `json:"cameraMode"`
	Easing      string     `json:"easing"`
	PhaseDrift  float64    `json:"phaseDrift"`
	GradSpinDeg float64    `json:"gradSpinDeg"`
	SmoothLOD   bool       `json:"smoothLOD"`
	SSAA        bool       `json:"ssaa"`
	Keyframes   []Keyframe `json:"keyframes"`
}

// DefaultProject returns a ready-to-edit empty Animation Studio project.
func DefaultProject() Project {
	return Project{
		Version:    1,
		FPS:        30,
		Duration:   6.0,
		Loop:       false,
		CameraMode: CameraAutoFocus,
		Easing:     EasingEaseInOut,
		SmoothLOD:  true,
		SSAA:       false,
		Keyframes:  nil,
	}
}

// Clone returns an independent deep copy of p including all keyframe slices.
func (p Project) Clone() Project {
	if len(p.Keyframes) == 0 {
		p.Keyframes = nil
		return p
	}
	kfs := make([]Keyframe, len(p.Keyframes))
	for i, k := range p.Keyframes {
		if len(k.Gradient.Stops) > 0 {
			k.Gradient.Stops = append([]farm.GradientStop(nil), k.Gradient.Stops...)
		}
		if len(k.Gradient.Colors) > 0 {
			k.Gradient.Colors = append([]string(nil), k.Gradient.Colors...)
		}
		kfs[i] = k
	}
	p.Keyframes = kfs
	return p
}

// Normalize clamps fields to valid ranges and sorts keyframes by timestamp.
func (p *Project) Normalize() {
	if p.Version <= 0 {
		p.Version = 1
	}
	if p.FPS < 1 {
		p.FPS = 30
	} else if p.FPS > 60 {
		p.FPS = 60
	}
	if math.IsNaN(p.Duration) || math.IsInf(p.Duration, 0) || p.Duration < 0.1 {
		p.Duration = 6.0
	} else if p.Duration > 600 {
		p.Duration = 600
	}
	switch p.CameraMode {
	case CameraAutoFocus, CameraSpline, CameraLinear:
	default:
		p.CameraMode = CameraAutoFocus
	}
	switch p.Easing {
	case EasingEaseInOut, EasingLinear, EasingCatmullRom:
	default:
		p.Easing = EasingEaseInOut
	}
	if math.IsNaN(p.PhaseDrift) || math.IsInf(p.PhaseDrift, 0) {
		p.PhaseDrift = 0
	}
	if math.IsNaN(p.GradSpinDeg) || math.IsInf(p.GradSpinDeg, 0) {
		p.GradSpinDeg = 0
	}

	for i := range p.Keyframes {
		kf := &p.Keyframes[i]
		if math.IsNaN(kf.Time) || math.IsInf(kf.Time, 0) || kf.Time < 0 {
			kf.Time = 0
		}
		if math.IsNaN(kf.CX) || math.IsInf(kf.CX, 0) {
			kf.CX = 0.5
		}
		if math.IsNaN(kf.CY) || math.IsInf(kf.CY, 0) {
			kf.CY = 0.5
		}
		if math.IsNaN(kf.Zoom) || math.IsInf(kf.Zoom, 0) || kf.Zoom < 0.25 {
			kf.Zoom = 1
		} else if kf.Zoom > 1e12 {
			kf.Zoom = 1e12
		}
		if kf.Colorizer.Mode == "" {
			kf.Colorizer.Mode = "none"
		}
		if kf.Colorizer.Palette == "" {
			kf.Colorizer.Palette = "ultra"
		}
		if kf.Colorizer.Cycles <= 0 || math.IsNaN(kf.Colorizer.Cycles) {
			kf.Colorizer.Cycles = 3.0
		}
		if math.IsNaN(kf.Colorizer.Phase) || math.IsInf(kf.Colorizer.Phase, 0) {
			kf.Colorizer.Phase = 0
		}
		if math.IsNaN(kf.Colorizer.Relief) || math.IsInf(kf.Colorizer.Relief, 0) || kf.Colorizer.Relief < 0 {
			kf.Colorizer.Relief = 1.0
		}
		if kf.SourceMode == "" {
			kf.SourceMode = "gradient"
		}
	}

	sort.SliceStable(p.Keyframes, func(i, j int) bool {
		return p.Keyframes[i].Time < p.Keyframes[j].Time
	})
}

// FrameState is the interpolated render state at a given timestamp.
type FrameState struct {
	Time       float64
	CX, CY     float64
	Zoom       float64
	Viewport   farm.Viewport
	Colorizer  farm.ColorizerSpec
	ColorizerB farm.ColorizerSpec
	ColorMix   float64
	Source     farm.ContinuousSource
	Gradient   farm.GradientSpec
	Mandelbrot farm.MandelbrotSpec
	SourceMode string
}

// RenderRequest configures a video or frame-sequence export job.
type RenderRequest struct {
	Width     int      `json:"width"`
	Height    int      `json:"height"`
	FPS       int      `json:"fps"`
	Format    string   `json:"format"` // "mp4", "webm", "gif", "zip"
	CRF       int      `json:"crf"`
	SmoothLOD *bool    `json:"smoothLOD"`
	SSAA      *bool    `json:"ssaa"`
	Project   *Project `json:"project,omitempty"`
}

// RenderProgress reports live status of a background export job.
type RenderProgress struct {
	State      string  `json:"state"` // "idle", "running", "done", "cancelled", "error"
	Frame      int     `json:"frame"`
	Total      int     `json:"total"`
	ElapsedSec float64 `json:"elapsedSec"`
	ETASec     float64 `json:"etaSec"`
	Format     string  `json:"format"`
	Filename   string  `json:"filename"`
	SizeBytes  int64   `json:"sizeBytes"`
	Error      string  `json:"error,omitempty"`
}
