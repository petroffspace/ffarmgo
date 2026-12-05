package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"ffarmgo/internal/farm"
)

func TestZoomServerEndpoints(t *testing.T) {
	s, err := newZoomServer("", -1)
	if err != nil {
		t.Fatalf("newZoomServer: %v", err)
	}
	h := s.routes()

	// GET /
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("Filter Farm Zoom")) {
		t.Fatalf("GET / code=%d", rec.Code)
	}

	// GET /api/state
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state code=%d", rec.Code)
	}
	var st stateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if len(st.Palette) != 9 || len(st.Styles) != 5 {
		t.Fatalf("palette=%d styles=%d", len(st.Palette), len(st.Styles))
	}

	// GET /api/source/preview.png
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/source/preview.png", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview code=%d", rec.Code)
	}
	if img, err := png.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil || img.Bounds().Dx() != 240 {
		t.Fatalf("invalid source preview png: %v", err)
	}

	// GET /api/render.png at zoom=1 and zoom=1e6
	for _, tc := range []struct {
		url      string
		minLevel int
	}{
		{"/api/render.png?cx=0.5&cy=0.5&zoom=1&w=128&h=96", 8},
		{"/api/render.png?cx=0.4321&cy=0.6789&zoom=1000000&w=128&h=96", 24},
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", tc.url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s code=%d: %s", tc.url, rec.Code, rec.Body.String())
		}
		img, err := png.Decode(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("%s decode png: %v", tc.url, err)
		}
		if img.Bounds().Dx() != 128 || img.Bounds().Dy() != 96 {
			t.Fatalf("%s dims=%v", tc.url, img.Bounds())
		}
		lvl, err := strconv.Atoi(rec.Header().Get("X-Fractal-Level"))
		if err != nil || lvl < tc.minLevel {
			t.Fatalf("%s level=%q (< %d), err=%v", tc.url, rec.Header().Get("X-Fractal-Level"), tc.minLevel, err)
		}
	}

	// POST /api/source/gradient across all 5 styles
	for _, style := range farm.GradientStyles {
		body, _ := json.Marshal(map[string]any{
			"randomize": true,
			"style":     style,
			"colors":    []string{"red", "yellow", "cyan", "black", "white"},
		})
		req := httptest.NewRequest("POST", "/api/source/gradient", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("gradient style %s code=%d: %s", style, rec.Code, rec.Body.String())
		}
		var gs stateResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &gs); err != nil {
			t.Fatalf("decode gradient state: %v", err)
		}
		if gs.Gradient.Style != style {
			t.Fatalf("got style %q, want %q", gs.Gradient.Style, style)
		}
	}

	// POST /api/filter with render.gdo
	gdoBytes, err := os.ReadFile(filepath.Join("..", "..", "internal", "gdo", "testdata", "render.gdo"))
	if err != nil {
		t.Fatalf("read render.gdo: %v", err)
	}
	rec = postMultipart(t, h, "/api/filter", "render.gdo", gdoBytes)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/filter code=%d: %s", rec.Code, rec.Body.String())
	}

	// POST /api/source/image
	srcImg := image.NewRGBA(image.Rect(0, 0, 16, 16))
	srcImg.SetRGBA(0, 0, color.RGBA{255, 10, 20, 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, srcImg); err != nil {
		t.Fatal(err)
	}
	rec = postMultipart(t, h, "/api/source/image", "sample.png", pngBuf.Bytes())
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/source/image code=%d: %s", rec.Code, rec.Body.String())
	}

	// POST /api/source/mandelbrot + GET /api/source/preview.png
	mandelBody, _ := json.Marshal(map[string]any{
		"kind":     "julia",
		"coloring": "orbit_stalks",
		"palette":  "electric",
		"juliaRe":  -0.74543,
		"juliaIm":  0.11301,
		"scale":    2.8,
		"maxIter":  128,
		"cycles":   2.0,
		"phase":    0.1,
	})
	req := httptest.NewRequest("POST", "/api/source/mandelbrot", bytes.NewReader(mandelBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/source/mandelbrot code=%d: %s", rec.Code, rec.Body.String())
	}
	var ms stateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &ms); err != nil {
		t.Fatalf("decode mandelbrot state: %v", err)
	}
	if ms.SourceMode != "mandelbrot" || ms.Mandelbrot.Kind != "julia" {
		t.Fatalf("unexpected mandelbrot state: mode=%q kind=%q", ms.SourceMode, ms.Mandelbrot.Kind)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/source/preview.png", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("mandelbrot preview code=%d", rec.Code)
	}
	if img, err := png.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil || img.Bounds().Dx() != 240 {
		t.Fatalf("invalid mandelbrot preview png: %v", err)
	}

	// POST /api/colorizer across modes and render PNG
	for _, mode := range []string{"palette", "cosine", "domain", "stripes", "bump"} {
		colBody, _ := json.Marshal(map[string]any{
			"mode":    mode,
			"palette": "fire",
			"cycles":  4.0,
			"phase":   0.2,
			"relief":  1.5,
		})
		creq := httptest.NewRequest("POST", "/api/colorizer", bytes.NewReader(colBody))
		creq.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, creq)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/colorizer %s code=%d: %s", mode, rec.Code, rec.Body.String())
		}
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/render.png?cx=0.5&cy=0.5&zoom=1&w=128&h=96", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("colored mandelbrot render code=%d: %s", rec.Code, rec.Body.String())
	}
	if img, err := png.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil || img.Bounds().Dx() != 128 {
		t.Fatalf("invalid colored mandelbrot render png: %v", err)
	}
}

func postMultipart(t *testing.T, h http.Handler, url, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", url, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
