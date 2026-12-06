// Command ffarm-zoom serves an interactive fractal zoom explorer for
// Filter Farm (.gdo/.gds) filters with infinite fractal diamond-square
// plasma and resolution-independent procedural gradient sources.
//
//	ffarm-zoom [-addr 127.0.0.1:7890] [-gdo filter.gdo]
package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ffarmgo/internal/anim"
	"ffarmgo/internal/farm"
	"ffarmgo/internal/gdo"
)

//go:embed index.html default.gdo
var embedded embed.FS

func main() {
	addr := flag.String("addr", "127.0.0.1:7890", "HTTP listen address")
	gdoPath := flag.String("gdo", "", "optional initial .gdo or .gds filter file")
	cell := flag.Int("cell", -1, "initial cell index 0-8 when -gdo points to a .gds session")
	flag.Parse()

	s, err := newZoomServer(*gdoPath, *cell)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ffarm-zoom:", err)
		os.Exit(1)
	}
	log.Printf("Filter Farm Zoom listening on http://%s/", *addr)
	log.Fatal(http.ListenAndServe(*addr, s.routes()))
}

type zoomServer struct {
	mu         sync.RWMutex
	filter     *gdo.File
	filterName string
	session    *gdo.Session
	cell       int
	srcMode    string // "gradient", "mandelbrot", or "image"
	grad       farm.GradientSpec
	mandel     farm.MandelbrotSpec
	colorizer  farm.ColorizerSpec
	imgFrame   *farm.Frame
	imgName    string
	plan       *farm.ZoomPlan
	rev        int
	sem        chan struct{}
	seedSeq    atomic.Int64
	animProj   anim.Project
	animRun    *anim.Runner
}

func newZoomServer(gdoPath string, cell int) (*zoomServer, error) {
	workers := max(2, runtime.GOMAXPROCS(0)/2)
	s := &zoomServer{
		srcMode:   "gradient",
		grad:      farm.RandomGradient(20261205, "random", nil),
		mandel:    farm.DefaultMandelbrot(),
		colorizer: farm.DefaultColorizer(),
		sem:       make(chan struct{}, workers),
		cell:      -1,
		animProj:  anim.DefaultProject(),
		animRun:   anim.NewRunner(),
	}
	s.seedSeq.Store(time.Now().UnixNano())

	if gdoPath != "" {
		data, err := os.ReadFile(gdoPath)
		if err != nil {
			return nil, err
		}
		if err := s.loadFilterBytes(data, filepath.Base(gdoPath), cell); err != nil {
			return nil, err
		}
	} else {
		data, err := embedded.ReadFile("default.gdo")
		if err != nil {
			return nil, err
		}
		if err := s.loadFilterBytes(data, "render.gdo", -1); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *zoomServer) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /", s.handleIndex)
	m.HandleFunc("GET /api/state", s.handleState)
	m.HandleFunc("POST /api/filter", s.handleUploadFilter)
	m.HandleFunc("POST /api/cell", s.handleSelectCell)
	m.HandleFunc("POST /api/source/gradient", s.handleSetGradient)
	m.HandleFunc("POST /api/source/mandelbrot", s.handleSetMandelbrot)
	m.HandleFunc("POST /api/source/image", s.handleUploadImage)
	m.HandleFunc("POST /api/source/mode", s.handleSetSourceMode)
	m.HandleFunc("POST /api/colorizer", s.handleSetColorizer)
	m.HandleFunc("GET /api/source/preview.png", s.handleSourcePreview)
	m.HandleFunc("GET /api/render.png", s.handleRender)
	m.HandleFunc("GET /api/anim/project", s.handleAnimGetProject)
	m.HandleFunc("POST /api/anim/project", s.handleAnimSetProject)
	m.HandleFunc("POST /api/anim/autofocus", s.handleAnimAutoFocus)
	m.HandleFunc("GET /api/anim/frame.png", s.handleAnimFrame)
	m.HandleFunc("POST /api/anim/render", s.handleAnimStartRender)
	m.HandleFunc("GET /api/anim/render/status", s.handleAnimRenderStatus)
	m.HandleFunc("POST /api/anim/render/cancel", s.handleAnimRenderCancel)
	m.HandleFunc("GET /api/anim/render/download", s.handleAnimRenderDownload)
	return m
}

func (s *zoomServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := embedded.ReadFile("index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(data)
}

func (s *zoomServer) currentSourceLocked() farm.ContinuousSource {
	switch s.srcMode {
	case "image":
		if s.imgFrame != nil {
			return farm.BilinearFrameSource{Frame: s.imgFrame}
		}
	case "mandelbrot":
		return s.mandel
	}
	return s.grad
}

func (s *zoomServer) rebuildPlanLocked() {
	s.plan = farm.NewZoomPlan(s.filter, s.currentSourceLocked())
	s.rev++
}

func (s *zoomServer) loadFilterBytes(data []byte, name string, cell int) error {
	isGDS := strings.HasSuffix(strings.ToLower(name), ".gds")
	if isGDS {
		return s.loadSessionBytes(data, name, cell)
	}
	f, err := gdo.Parse(bytes.NewReader(data))
	if err == nil && (f.TagB == farm.TImage || f.TagB == farm.TScalar) {
		s.filter = f
		s.filterName = filepath.Base(name)
		s.session = nil
		s.cell = -1
		s.rebuildPlanLocked()
		return nil
	}
	if sess, serr := gdo.ParseSession(data); serr == nil {
		return s.applySessionLocked(sess, name, cell)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return fmt.Errorf("%s: unsupported root type %d", name, f.TagB)
}

func (s *zoomServer) loadSessionBytes(data []byte, name string, cell int) error {
	sess, err := gdo.ParseSession(data)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return s.applySessionLocked(sess, name, cell)
}

func (s *zoomServer) applySessionLocked(sess *gdo.Session, name string, cell int) error {
	if cell < 0 || cell >= gdo.SessionCells {
		if sess.Selected >= 0 && int(sess.Selected) < gdo.SessionCells {
			cell = int(sess.Selected)
		} else {
			cell = 0
		}
	}
	f := sess.Cells[cell]
	if f == nil {
		return errors.New("session cell is empty")
	}
	s.session = sess
	s.cell = cell
	s.filter = f
	s.filterName = filepath.Base(name)
	s.rebuildPlanLocked()
	return nil
}

type sessionCellInfo struct {
	Index    int    `json:"index"`
	Seed     string `json:"seed"`
	RootType int    `json:"rootType"`
}

type stateResponse struct {
	Rev                int                 `json:"rev"`
	FilterName         string              `json:"filterName"`
	Seed               string              `json:"seed"`
	Summary            farm.FilterSummary  `json:"summary"`
	IsSession          bool                `json:"isSession"`
	Cell               int                 `json:"cell"`
	Cells              []sessionCellInfo   `json:"cells,omitempty"`
	SourceMode         string              `json:"sourceMode"`
	Gradient           farm.GradientSpec   `json:"gradient"`
	Mandelbrot         farm.MandelbrotSpec `json:"mandelbrot"`
	Colorizer          farm.ColorizerSpec  `json:"colorizer"`
	Palette            []farm.NamedColor   `json:"palette"`
	Styles             []string            `json:"styles"`
	ColorizerModes     []string            `json:"colorizerModes"`
	ColorPalettes      []string            `json:"colorPalettes"`
	MandelbrotKinds    []string            `json:"mandelbrotKinds"`
	MandelbrotColoring []string            `json:"mandelbrotColorings"`
	ImageName          string              `json:"imageName,omitempty"`
	ImageW             int                 `json:"imageW,omitempty"`
	ImageH             int                 `json:"imageH,omitempty"`
	FFmpegAvailable    bool                `json:"ffmpegAvailable"`
}

func (s *zoomServer) stateLocked() stateResponse {
	resp := stateResponse{
		Rev:                s.rev,
		FilterName:         s.filterName,
		Seed:               fmt.Sprintf("%012X", s.filter.Context.RNG()),
		Summary:            s.plan.Summary(),
		IsSession:          s.session != nil,
		Cell:               s.cell,
		SourceMode:         s.srcMode,
		Gradient:           s.grad,
		Mandelbrot:         s.mandel,
		Colorizer:          s.colorizer,
		Palette:            farm.Palette,
		Styles:             farm.GradientStyles,
		ColorizerModes:     farm.ColorizerModes,
		ColorPalettes:      farm.ColorPalettes,
		MandelbrotKinds:    farm.MandelbrotKinds,
		MandelbrotColoring: farm.MandelbrotColorings,
		ImageName:          s.imgName,
		FFmpegAvailable:    anim.FFmpegAvailable(),
	}
	if s.imgFrame != nil {
		resp.ImageW = s.imgFrame.W
		resp.ImageH = s.imgFrame.H
	}
	if s.session != nil {
		resp.Cells = make([]sessionCellInfo, gdo.SessionCells)
		for i, c := range s.session.Cells {
			resp.Cells[i] = sessionCellInfo{
				Index:    i,
				Seed:     fmt.Sprintf("%012X", c.Context.RNG()),
				RootType: int(c.TagB),
			}
		}
	}
	return resp
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *zoomServer) handleState(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	writeJSON(w, s.stateLocked())
}

func (s *zoomServer) handleUploadFilter(w http.ResponseWriter, r *http.Request) {
	file, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cell := -1
	if cs := r.URL.Query().Get("cell"); cs != "" {
		if v, err := strconv.Atoi(cs); err == nil {
			cell = v
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadFilterBytes(data, hdr.Filename, cell); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, s.stateLocked())
}

func (s *zoomServer) handleSelectCell(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Cell int `json:"cell"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == nil {
		http.Error(w, "no .gds session loaded", http.StatusBadRequest)
		return
	}
	if req.Cell < 0 || req.Cell >= gdo.SessionCells {
		http.Error(w, "cell must be 0-8", http.StatusBadRequest)
		return
	}
	s.cell = req.Cell
	s.filter = s.session.Cells[req.Cell]
	s.rebuildPlanLocked()
	writeJSON(w, s.stateLocked())
}

func (s *zoomServer) handleSetGradient(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Randomize bool                `json:"randomize"`
		Style     string              `json:"style"`
		Colors    []string            `json:"colors"`
		Stops     []farm.GradientStop `json:"stops"`
		Angle     *float64            `json:"angle"`
		AngleDeg  *float64            `json:"angleDeg"`
		Scale     *float64            `json:"scale"`
		CenterX   *float64            `json:"cx"`
		CenterY   *float64            `json:"cy"`
		Seed      *int64              `json:"seed"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	colors := req.Colors
	if colors == nil {
		colors = s.grad.Colors
	}

	if len(req.Stops) >= 2 {
		s.grad.Stops = append([]farm.GradientStop(nil), req.Stops...)
		if req.Colors != nil {
			s.grad.Colors = append([]string(nil), req.Colors...)
		}
		if req.Seed != nil {
			s.grad.Seed = *req.Seed
		}
		if req.Style != "" && req.Style != "random" {
			for _, st := range farm.GradientStyles {
				if st == req.Style {
					s.grad.Style = st
					break
				}
			}
		}
	} else if req.Randomize || req.Seed != nil || req.Colors != nil {
		seed := s.grad.Seed
		if req.Randomize {
			seed = s.seedSeq.Add(0x9e3779b9)
		}
		if req.Seed != nil {
			seed = *req.Seed
		}
		style := req.Style
		if style == "" {
			style = s.grad.Style
		}
		s.grad = farm.RandomGradient(seed, style, colors)
	} else if req.Style != "" && req.Style != "random" {
		for _, st := range farm.GradientStyles {
			if st == req.Style {
				s.grad.Style = st
				break
			}
		}
	}

	if req.Angle != nil && !math.IsNaN(*req.Angle) && !math.IsInf(*req.Angle, 0) {
		s.grad.Angle = *req.Angle
	}
	if req.AngleDeg != nil && !math.IsNaN(*req.AngleDeg) && !math.IsInf(*req.AngleDeg, 0) {
		s.grad.Angle = *req.AngleDeg * math.Pi / 180.0
	}
	if req.Scale != nil && !math.IsNaN(*req.Scale) && !math.IsInf(*req.Scale, 0) {
		s.grad.Scale = clampRange(*req.Scale, 0.1, 4.0)
	}
	if req.CenterX != nil && !math.IsNaN(*req.CenterX) && !math.IsInf(*req.CenterX, 0) {
		s.grad.CenterX = clampRange(*req.CenterX, 0, 1)
	}
	if req.CenterY != nil && !math.IsNaN(*req.CenterY) && !math.IsInf(*req.CenterY, 0) {
		s.grad.CenterY = clampRange(*req.CenterY, 0, 1)
	}

	s.srcMode = "gradient"
	s.rebuildPlanLocked()
	writeJSON(w, s.stateLocked())
}

func (s *zoomServer) handleUploadImage(w http.ResponseWriter, r *http.Request) {
	file, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 128<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		http.Error(w, fmt.Sprintf("%s: %v", hdr.Filename, err), http.StatusBadRequest)
		return
	}
	frame := farm.FrameFromImage(img)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.imgFrame = frame
	s.imgName = filepath.Base(hdr.Filename)
	s.srcMode = "image"
	s.rebuildPlanLocked()
	writeJSON(w, s.stateLocked())
}

func (s *zoomServer) handleSetSourceMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req.Mode {
	case "gradient":
		s.srcMode = "gradient"
	case "mandelbrot":
		s.srcMode = "mandelbrot"
	case "image":
		if s.imgFrame == nil {
			http.Error(w, "no image uploaded yet", http.StatusBadRequest)
			return
		}
		s.srcMode = "image"
	default:
		http.Error(w, "mode must be gradient, mandelbrot, or image", http.StatusBadRequest)
		return
	}
	s.rebuildPlanLocked()
	writeJSON(w, s.stateLocked())
}

func inSlice(list []string, val string) bool {
	for _, x := range list {
		if x == val {
			return true
		}
	}
	return false
}

func (s *zoomServer) handleSetMandelbrot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind     string   `json:"kind"`
		Coloring string   `json:"coloring"`
		Palette  string   `json:"palette"`
		CenterX  *float64 `json:"cx"`
		CenterY  *float64 `json:"cy"`
		Scale    *float64 `json:"scale"`
		JuliaRe  *float64 `json:"juliaRe"`
		JuliaIm  *float64 `json:"juliaIm"`
		MaxIter  *int     `json:"maxIter"`
		Cycles   *float64 `json:"cycles"`
		Phase    *float64 `json:"phase"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if inSlice(farm.MandelbrotKinds, req.Kind) {
		s.mandel.Kind = req.Kind
	}
	if inSlice(farm.MandelbrotColorings, req.Coloring) {
		s.mandel.Coloring = req.Coloring
	}
	if inSlice(farm.ColorPalettes, req.Palette) {
		s.mandel.Palette = req.Palette
	}
	if req.CenterX != nil && !math.IsNaN(*req.CenterX) && !math.IsInf(*req.CenterX, 0) {
		s.mandel.CenterX = *req.CenterX
	}
	if req.CenterY != nil && !math.IsNaN(*req.CenterY) && !math.IsInf(*req.CenterY, 0) {
		s.mandel.CenterY = *req.CenterY
	}
	if req.Scale != nil && !math.IsNaN(*req.Scale) && !math.IsInf(*req.Scale, 0) {
		s.mandel.Scale = clampRange(*req.Scale, 1e-13, 8.0)
	}
	if req.JuliaRe != nil && !math.IsNaN(*req.JuliaRe) && !math.IsInf(*req.JuliaRe, 0) {
		s.mandel.JuliaRe = clampRange(*req.JuliaRe, -2.5, 2.5)
	}
	if req.JuliaIm != nil && !math.IsNaN(*req.JuliaIm) && !math.IsInf(*req.JuliaIm, 0) {
		s.mandel.JuliaIm = clampRange(*req.JuliaIm, -2.5, 2.5)
	}
	if req.MaxIter != nil {
		s.mandel.MaxIter = int(clampRange(float64(*req.MaxIter), 16, 1024))
	}
	if req.Cycles != nil && !math.IsNaN(*req.Cycles) && !math.IsInf(*req.Cycles, 0) {
		s.mandel.Cycles = clampRange(*req.Cycles, 0.1, 20.0)
	}
	if req.Phase != nil && !math.IsNaN(*req.Phase) && !math.IsInf(*req.Phase, 0) {
		s.mandel.Phase = *req.Phase
	}

	s.srcMode = "mandelbrot"
	s.rebuildPlanLocked()
	writeJSON(w, s.stateLocked())
}

func (s *zoomServer) handleSetColorizer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Randomize bool     `json:"randomize"`
		Mode      string   `json:"mode"`
		Palette   string   `json:"palette"`
		Cycles    *float64 `json:"cycles"`
		Phase     *float64 `json:"phase"`
		Relief    *float64 `json:"relief"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if req.Randomize {
		seed := uint64(s.seedSeq.Add(0x9e3779b9))
		activeModes := farm.ColorizerModes[1:]
		s.colorizer.Mode = activeModes[int(seed%uint64(len(activeModes)))]
		s.colorizer.Palette = farm.ColorPalettes[int((seed>>8)%uint64(len(farm.ColorPalettes)))]
		s.colorizer.Cycles = 1.5 + float64((seed>>16)%35)*0.25
		s.colorizer.Phase = float64((seed>>24)%100) / 100.0
		s.colorizer.Relief = 0.8 + float64((seed>>32)%13)*0.1
	} else {
		if inSlice(farm.ColorizerModes, req.Mode) {
			s.colorizer.Mode = req.Mode
		}
		if inSlice(farm.ColorPalettes, req.Palette) {
			s.colorizer.Palette = req.Palette
		}
		if req.Cycles != nil && !math.IsNaN(*req.Cycles) && !math.IsInf(*req.Cycles, 0) {
			s.colorizer.Cycles = clampRange(*req.Cycles, 0.25, 32.0)
		}
		if req.Phase != nil && !math.IsNaN(*req.Phase) && !math.IsInf(*req.Phase, 0) {
			s.colorizer.Phase = *req.Phase
		}
		if req.Relief != nil && !math.IsNaN(*req.Relief) && !math.IsInf(*req.Relief, 0) {
			s.colorizer.Relief = clampRange(*req.Relief, 0.0, 4.0)
		}
	}

	s.rev++
	writeJSON(w, s.stateLocked())
}

var fastPNGEncoder = png.Encoder{CompressionLevel: png.BestSpeed}

func encodeFastPNG(w io.Writer, img image.Image) error {
	return fastPNGEncoder.Encode(w, img)
}

func (s *zoomServer) handleSourcePreview(w http.ResponseWriter, _ *http.Request) {
	const pw, ph = 240, 150
	s.mu.RLock()
	mode := s.srcMode
	grad := s.grad
	mandel := s.mandel
	imgFrame := s.imgFrame
	s.mu.RUnlock()

	var frame *farm.Frame
	switch mode {
	case "image":
		if imgFrame != nil {
			src := farm.BilinearFrameSource{Frame: imgFrame}
			frame = &farm.Frame{W: pw, H: ph, Planes: 3, Channels: 3, Pix: make([]byte, pw*ph*3)}
			for y := 0; y < ph; y++ {
				v := float64(y) / float64(ph)
				for x := 0; x < pw; x++ {
					u := float64(x) / float64(pw)
					r, g, b := src.RGBAtUV(u, v)
					i := (y*pw + x) * 3
					frame.Pix[i] = uint8(clampRange(r, 0, 1)*255 + 0.5)
					frame.Pix[i+1] = uint8(clampRange(g, 0, 1)*255 + 0.5)
					frame.Pix[i+2] = uint8(clampRange(b, 0, 1)*255 + 0.5)
				}
			}
		} else {
			frame = grad.PreviewFrame(pw, ph)
		}
	case "mandelbrot":
		frame = mandel.PreviewFrame(pw, ph)
	default:
		frame = grad.PreviewFrame(pw, ph)
	}

	var buf bytes.Buffer
	if err := encodeFastPNG(&buf, frame.Image()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(buf.Bytes())
}

func (s *zoomServer) handleRender(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cx := parseFloat(q.Get("cx"), 0.5)
	cy := parseFloat(q.Get("cy"), 0.5)
	zoom := clampRange(parseFloat(q.Get("zoom"), 1), 0.25, 1e12)
	width := int(clampRange(float64(parseInt(q.Get("w"), 800)), 64, 4096))
	height := int(clampRange(float64(parseInt(q.Get("h"), 600)), 64, 4096))

	vp := farm.ViewportFromCenter(cx, cy, zoom)

	s.mu.RLock()
	plan := s.plan
	col := s.colorizer
	s.mu.RUnlock()

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-r.Context().Done():
		return
	}

	start := time.Now()
	frame, level := plan.RenderColored(width, height, vp, col)
	var buf bytes.Buffer
	var encErr error
	if q.Has("download") {
		encErr = png.Encode(&buf, frame.Image())
	} else {
		encErr = encodeFastPNG(&buf, frame.Image())
	}
	if encErr != nil {
		http.Error(w, encErr.Error(), http.StatusInternalServerError)
		return
	}
	elapsed := time.Since(start)

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Fractal-Level", strconv.Itoa(level))
	w.Header().Set("X-Render-Ms", fmt.Sprintf("%.1f", float64(elapsed.Microseconds())/1000.0))
	if q.Has("download") {
		w.Header().Set("Content-Disposition", `attachment; filename="ffarm-zoom.png"`)
	}
	w.Write(buf.Bytes())
}

// ---- Animation Studio endpoints ----

func (s *zoomServer) handleAnimGetProject(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	proj := s.animProj.Clone()
	s.mu.RUnlock()
	writeJSON(w, proj)
}

func (s *zoomServer) handleAnimSetProject(w http.ResponseWriter, r *http.Request) {
	var proj anim.Project
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&proj); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	proj.Normalize()
	s.mu.Lock()
	s.animProj = proj.Clone()
	s.mu.Unlock()
	writeJSON(w, proj)
}

func (s *zoomServer) handleAnimAutoFocus(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CX   float64 `json:"cx"`
		CY   float64 `json:"cy"`
		Zoom float64 `json:"zoom"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	zoom := clampRange(req.Zoom, 0.25, 1e12)
	vp := farm.ViewportFromCenter(req.CX, req.CY, zoom)

	s.mu.RLock()
	plan := s.plan
	src := s.currentSourceLocked()
	col := s.colorizer
	s.mu.RUnlock()

	cx, cy := plan.FindFocusPoint(vp, 32, src, col)
	writeJSON(w, map[string]float64{"cx": cx, "cy": cy})
}

func (s *zoomServer) handleAnimFrame(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tSec := parseFloat(q.Get("t"), 0)
	width := int(clampRange(float64(parseInt(q.Get("w"), 800)), 64, 4096))
	height := int(clampRange(float64(parseInt(q.Get("h"), 600)), 64, 4096))
	draft := q.Has("draft")

	s.mu.RLock()
	plan := s.plan
	proj := s.animProj.Clone()
	var imgSrc farm.ContinuousSource
	if s.imgFrame != nil {
		imgSrc = farm.BilinearFrameSource{Frame: s.imgFrame}
	}
	s.mu.RUnlock()

	fs := anim.Evaluate(proj, tSec, imgSrc)

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-r.Context().Done():
		return
	}

	start := time.Now()
	frame, lod := plan.RenderFrame(farm.RenderOptions{
		Width:      width,
		Height:     height,
		Viewport:   fs.Viewport,
		Source:     fs.Source,
		Colorizer:  fs.Colorizer,
		ColorizerB: fs.ColorizerB,
		ColorMix:   fs.ColorMix,
		SmoothLOD:  proj.SmoothLOD,
		SSAA:       proj.SSAA && !draft,
	})
	var buf bytes.Buffer
	if err := encodeFastPNG(&buf, frame.Image()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	elapsed := time.Since(start)

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Fractal-Level", strconv.Itoa(int(math.Ceil(lod))))
	w.Header().Set("X-Render-Ms", fmt.Sprintf("%.1f", float64(elapsed.Microseconds())/1000.0))
	w.Header().Set("X-Anim-CX", fmt.Sprintf("%.10g", fs.CX))
	w.Header().Set("X-Anim-CY", fmt.Sprintf("%.10g", fs.CY))
	w.Header().Set("X-Anim-Zoom", fmt.Sprintf("%.10g", fs.Zoom))
	w.Write(buf.Bytes())
}

func (s *zoomServer) handleAnimStartRender(w http.ResponseWriter, r *http.Request) {
	var req anim.RenderRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	if req.Project != nil {
		req.Project.Normalize()
		s.animProj = req.Project.Clone()
	}
	proj := s.animProj.Clone()
	plan := s.plan
	var imgSrc farm.ContinuousSource
	if s.imgFrame != nil {
		imgSrc = farm.BilinearFrameSource{Frame: s.imgFrame}
	}
	s.mu.Unlock()

	if err := s.animRun.Start(plan, proj, imgSrc, req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, s.animRun.Status())
}

func (s *zoomServer) handleAnimRenderStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.animRun.Status())
}

func (s *zoomServer) handleAnimRenderCancel(w http.ResponseWriter, _ *http.Request) {
	s.animRun.Cancel()
	writeJSON(w, s.animRun.Status())
}

func (s *zoomServer) handleAnimRenderDownload(w http.ResponseWriter, r *http.Request) {
	f, filename, ctype, modTime, err := s.animRun.OpenOutput()
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeContent(w, r, filename, modTime, f)
}

func parseFloat(s string, def float64) float64 {
	if s == "" {
		return def
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return v
}

func parseInt(s string, def int) int {
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return v
}

func clampRange(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
