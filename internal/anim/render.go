package anim

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"ffarmgo/internal/farm"
)

// FFmpegAvailable reports whether ffmpeg is present in PATH.
func FFmpegAvailable() bool {
	_, err := exec.LookPath("ffmpeg")
	return err == nil
}

// Runner manages one background animation export job at a time.
type Runner struct {
	mu       sync.Mutex
	cancel   context.CancelFunc
	prog     RenderProgress
	outPath  string
	outType  string
	outName  string
	outReady bool
}

// NewRunner returns a new animation export runner.
func NewRunner() *Runner {
	return &Runner{prog: RenderProgress{State: "idle"}}
}

// Status returns the current export progress snapshot.
func (r *Runner) Status() RenderProgress {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.prog
}

// Cancel stops an active export job if one is running.
func (r *Runner) Cancel() {
	r.mu.Lock()
	cancel := r.cancel
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Output returns the completed output file metadata when available.
func (r *Runner) Output() (path, filename, contentType string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.outReady || r.outPath == "" {
		return "", "", "", false
	}
	return r.outPath, r.outName, r.outType, true
}

// OpenOutput opens the completed output file safely while holding r.mu.
func (r *Runner) OpenOutput() (file *os.File, filename, contentType string, modTime time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.outReady || r.outPath == "" {
		return nil, "", "", time.Time{}, errors.New("no completed animation render available")
	}
	f, err := os.Open(r.outPath)
	if err != nil {
		return nil, "", "", time.Time{}, err
	}
	if st, statErr := f.Stat(); statErr == nil {
		modTime = st.ModTime()
	}
	return f, r.outName, r.outType, modTime, nil
}

// Close cancels any active export and cleans up any temporary output file.
func (r *Runner) Close() {
	r.mu.Lock()
	cancel := r.cancel
	outPath := r.outPath
	r.outPath = ""
	r.outReady = false
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if outPath != "" {
		_ = os.Remove(outPath)
	}
}

// Start launches a background render job for proj on plan.
func (r *Runner) Start(plan *farm.ZoomPlan, proj Project, imgSrc farm.ContinuousSource, req RenderRequest) error {
	if plan == nil {
		return errors.New("no filter loaded")
	}
	proj = proj.Clone()
	proj.Normalize()
	if len(proj.Keyframes) == 0 {
		return errors.New("add at least one keyframe before rendering")
	}

	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "mp4"
	}
	switch format {
	case "mp4", "webm", "gif", "zip":
	default:
		return fmt.Errorf("unsupported format %q (want mp4, webm, gif, or zip)", format)
	}
	if format != "zip" && !FFmpegAvailable() {
		return errors.New("ffmpeg not found in PATH (use zip PNG sequence or install ffmpeg)")
	}

	w := req.Width
	if w <= 0 {
		w = 1280
	}
	h := req.Height
	if h <= 0 {
		h = 720
	}
	w = max(64, min(3840, w))
	h = max(64, min(2160, h))
	if format == "mp4" || format == "webm" {
		w &^= 1
		h &^= 1
	}

	fps := req.FPS
	if fps <= 0 {
		fps = proj.FPS
	}
	fps = max(1, min(60, fps))

	crf := req.CRF
	if crf <= 0 {
		crf = 18
	}
	crf = max(0, min(51, crf))

	smoothLOD := proj.SmoothLOD
	if req.SmoothLOD != nil {
		smoothLOD = *req.SmoothLOD
	}
	ssaa := proj.SSAA
	if req.SSAA != nil {
		ssaa = *req.SSAA
	}

	total := max(1, int(mathRound(proj.Duration*float64(fps))))
	ext := "." + format
	contentType := map[string]string{
		"mp4":  "video/mp4",
		"webm": "video/webm",
		"gif":  "image/gif",
		"zip":  "application/zip",
	}[format]
	filename := "ffarm-zoom-anim" + ext

	r.mu.Lock()
	if r.prog.State == "running" {
		r.mu.Unlock()
		return errors.New("an animation render is already running")
	}
	if r.outPath != "" {
		_ = os.Remove(r.outPath)
		r.outPath = ""
		r.outReady = false
	}
	tmpFile, err := os.CreateTemp("", "ffarm-zoom-anim-*"+ext)
	if err != nil {
		r.mu.Unlock()
		return err
	}
	outPath := tmpFile.Name()
	_ = tmpFile.Close()

	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.outPath = outPath
	r.outName = filename
	r.outType = contentType
	r.outReady = false
	r.prog = RenderProgress{
		State:    "running",
		Frame:    0,
		Total:    total,
		Format:   format,
		Filename: filename,
	}
	r.mu.Unlock()

	go r.run(ctx, plan, proj, imgSrc, outPath, format, w, h, fps, crf, total, smoothLOD, ssaa)
	return nil
}

func mathRound(x float64) float64 {
	if x < 0 {
		return float64(int(x - 0.5))
	}
	return float64(int(x + 0.5))
}

func (r *Runner) run(ctx context.Context, plan *farm.ZoomPlan, proj Project, imgSrc farm.ContinuousSource,
	outPath, format string, w, h, fps, crf, total int, smoothLOD, ssaa bool) {
	start := time.Now()
	finishErr := func(state, errMsg string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.cancel = nil
		r.prog.State = state
		r.prog.ElapsedSec = time.Since(start).Seconds()
		r.prog.ETASec = 0
		r.prog.Error = errMsg
		if state != "done" {
			_ = os.Remove(outPath)
			r.outPath = ""
			r.outReady = false
		}
	}

	var err error
	if format == "zip" {
		err = r.renderZIP(ctx, plan, proj, imgSrc, outPath, w, h, fps, total, smoothLOD, ssaa, start)
	} else {
		err = r.renderFFmpeg(ctx, plan, proj, imgSrc, outPath, format, w, h, fps, crf, total, smoothLOD, ssaa, start)
	}

	if ctx.Err() != nil {
		finishErr("cancelled", "cancelled")
		return
	}
	if err != nil {
		finishErr("error", err.Error())
		return
	}

	var size int64
	if st, statErr := os.Stat(outPath); statErr == nil {
		size = st.Size()
	}
	r.mu.Lock()
	r.cancel = nil
	r.outReady = true
	r.prog.State = "done"
	r.prog.Frame = total
	r.prog.ElapsedSec = time.Since(start).Seconds()
	r.prog.ETASec = 0
	r.prog.SizeBytes = size
	r.mu.Unlock()
}

func (r *Runner) updateProgress(frame, total int, start time.Time) {
	elapsed := time.Since(start).Seconds()
	var eta float64
	if frame > 0 && frame < total {
		eta = elapsed * float64(total-frame) / float64(frame)
	}
	r.mu.Lock()
	r.prog.Frame = frame
	r.prog.ElapsedSec = elapsed
	r.prog.ETASec = eta
	r.mu.Unlock()
}

func evalFrameAt(plan *farm.ZoomPlan, proj Project, imgSrc farm.ContinuousSource, idx, total int,
	w, h int, smoothLOD, ssaa bool) *farm.Frame {
	var tSec float64
	if proj.Loop && total > 0 {
		tSec = proj.Duration * float64(idx) / float64(total)
	} else if total > 1 {
		tSec = proj.Duration * float64(idx) / float64(total-1)
	}
	fs := EvaluateNormalized(proj, tSec, imgSrc)
	fr, _ := plan.RenderFrame(farm.RenderOptions{
		Width:      w,
		Height:     h,
		Viewport:   fs.Viewport,
		Source:     fs.Source,
		Colorizer:  fs.Colorizer,
		ColorizerB: fs.ColorizerB,
		ColorMix:   fs.ColorMix,
		SmoothLOD:  smoothLOD,
		SSAA:       ssaa,
	})
	return fr
}

func startFrameProducer(ctx context.Context, plan *farm.ZoomPlan, proj Project, imgSrc farm.ContinuousSource,
	w, h, total int, smoothLOD, ssaa bool) (<-chan *farm.Frame, <-chan struct{}) {
	frames := make(chan *farm.Frame, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(frames)
		for i := 0; i < total; i++ {
			if ctx.Err() != nil {
				return
			}
			fr := evalFrameAt(plan, proj, imgSrc, i, total, w, h, smoothLOD, ssaa)
			select {
			case frames <- fr:
			case <-ctx.Done():
				return
			}
		}
	}()
	return frames, done
}

func (r *Runner) renderZIP(ctx context.Context, plan *farm.ZoomPlan, proj Project, imgSrc farm.ContinuousSource,
	outPath string, w, h, fps, total int, smoothLOD, ssaa bool, start time.Time) error {
	_ = fps
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	subCtx, subCancel := context.WithCancel(ctx)
	frames, prodDone := startFrameProducer(subCtx, plan, proj, imgSrc, w, h, total, smoothLOD, ssaa)
	defer func() {
		subCancel()
		for range frames {
		}
		<-prodDone
	}()

	var buf bytes.Buffer
	i := 0
	for fr := range frames {
		if ctx.Err() != nil {
			_ = zw.Close()
			_ = f.Close()
			return ctx.Err()
		}
		buf.Reset()
		if err := png.Encode(&buf, fr.Image()); err != nil {
			_ = zw.Close()
			_ = f.Close()
			return err
		}
		entry, err := zw.Create(fmt.Sprintf("frame_%05d.png", i))
		if err != nil {
			_ = zw.Close()
			_ = f.Close()
			return err
		}
		if _, err := entry.Write(buf.Bytes()); err != nil {
			_ = zw.Close()
			_ = f.Close()
			return err
		}
		i++
		r.updateProgress(i, total, start)
	}
	if ctx.Err() != nil {
		_ = zw.Close()
		_ = f.Close()
		return ctx.Err()
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (r *Runner) renderFFmpeg(ctx context.Context, plan *farm.ZoomPlan, proj Project, imgSrc farm.ContinuousSource,
	outPath, format string, w, h, fps, crf, total int, smoothLOD, ssaa bool, start time.Time) error {
	args := []string{
		"-y",
		"-f", "rawvideo",
		"-pix_fmt", "rgb24",
		"-s", fmt.Sprintf("%dx%d", w, h),
		"-r", strconv.Itoa(fps),
		"-i", "-",
	}
	switch format {
	case "webm":
		args = append(args,
			"-c:v", "libvpx-vp9",
			"-crf", strconv.Itoa(crf),
			"-b:v", "0",
			"-pix_fmt", "yuv420p",
			outPath,
		)
	case "gif":
		args = append(args,
			"-vf", "split[s0][s1];[s0]palettegen=stats_mode=diff[p];[s1][p]paletteuse=dither=bayer:bayer_scale=3",
			outPath,
		)
	default: // "mp4"
		args = append(args,
			"-c:v", "libx264",
			"-preset", "medium",
			"-crf", strconv.Itoa(crf),
			"-pix_fmt", "yuv420p",
			"-movflags", "+faststart",
			outPath,
		)
	}

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg (%s): %w", filepath.Base(outPath), err)
	}

	subCtx, subCancel := context.WithCancel(ctx)
	frames, prodDone := startFrameProducer(subCtx, plan, proj, imgSrc, w, h, total, smoothLOD, ssaa)

	var writeErr error
	i := 0
	for fr := range frames {
		if ctx.Err() != nil {
			writeErr = ctx.Err()
			break
		}
		if _, err := stdin.Write(fr.Pix); err != nil {
			writeErr = err
			break
		}
		i++
		r.updateProgress(i, total, start)
	}
	subCancel()
	for range frames {
	}
	<-prodDone
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if writeErr != nil && ctx.Err() == nil {
		return fmt.Errorf("ffmpeg pipe: %w (%s)", writeErr, strings.TrimSpace(errBuf.String()))
	}
	if waitErr != nil && ctx.Err() == nil {
		return fmt.Errorf("ffmpeg: %w (%s)", waitErr, strings.TrimSpace(errBuf.String()))
	}
	return nil
}
