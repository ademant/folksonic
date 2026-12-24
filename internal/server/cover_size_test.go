package server

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// solidJPEG writes a w×h JPEG of one colour to path.
func solidJPEG(t *testing.T, path string, w, h int, c color.RGBA) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 0
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The request is rounded up to the smallest step that covers it (#231).
func TestCoverStepRounding(t *testing.T) {
	for req, want := range map[int]struct {
		step int
		ok   bool
	}{
		-5: {0, false}, 0: {0, false}, 1: {128, true}, 50: {128, true},
		128: {128, true}, 129: {256, true}, 300: {512, true}, 510: {512, true},
		512: {512, true}, 513: {1024, true}, 1024: {1024, true}, 1025: {0, false}, 2000: {0, false},
	} {
		step, ok := coverStep(req)
		if step != want.step || ok != want.ok {
			t.Errorf("coverStep(%d) = %d,%v, want %d,%v", req, step, ok, want.step, want.ok)
		}
	}
}

// A cover is scaled so its longer side is the step, and the aspect ratio holds.
func TestSizedCoverKeepsAspectRatio(t *testing.T) {
	dir := t.TempDir()
	solidJPEG(t, filepath.Join(dir, "c.jpg"), 2000, 1000, color.RGBA{200, 40, 40, 255})
	p, err := sizedCover(dir, "c.jpg", 512)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p) != filepath.Join(dir, sizedDirName) || filepath.Ext(p) != ".jpg" {
		t.Fatalf("sized copy at %s", p)
	}
	cfg, err := decodeConfig(p)
	if err != nil || cfg.Width != 512 || cfg.Height != 256 {
		t.Fatalf("size %dx%d, err %v; want 512x256", cfg.Width, cfg.Height, err)
	}
}

// A cover no larger than the step is served unchanged, never enlarged.
func TestSizedCoverNeverUpscales(t *testing.T) {
	dir := t.TempDir()
	solidJPEG(t, filepath.Join(dir, "small.jpg"), 200, 100, color.RGBA{1, 2, 3, 255})
	p, err := sizedCover(dir, "small.jpg", 512)
	if err != nil {
		t.Fatal(err)
	}
	if p != filepath.Join(dir, "small.jpg") {
		t.Fatalf("small cover resized to %s", p)
	}
}

// Opaque covers are JPEG; covers with any transparent pixel are PNG.
func TestSizedCoverFormatFollowsTransparency(t *testing.T) {
	dir := t.TempDir()
	solidJPEG(t, filepath.Join(dir, "opaque.jpg"), 1000, 1000, color.RGBA{9, 9, 9, 255})
	img := image.NewNRGBA(image.Rect(0, 0, 1000, 1000))
	for y := 0; y < 1000; y++ {
		for x := 0; x < 1000; x++ {
			img.SetNRGBA(x, y, color.NRGBA{50, 90, 200, 255})
		}
	}
	img.SetNRGBA(0, 0, color.NRGBA{0, 0, 0, 0})
	f, err := os.Create(filepath.Join(dir, "clear.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if p, err := sizedCover(dir, "opaque.jpg", 512); err != nil || filepath.Ext(p) != ".jpg" {
		t.Fatalf("opaque cover: %s, %v", p, err)
	}
	if p, err := sizedCover(dir, "clear.png", 512); err != nil || filepath.Ext(p) != ".png" {
		t.Fatalf("transparent cover: %s, %v", p, err)
	}
}

// A second request reuses the file; a changed cover is resized again and the
// stale copy is removed.
func TestSizedCoverCacheAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "c.jpg")
	solidJPEG(t, src, 1000, 1000, color.RGBA{10, 10, 10, 255})
	p1, err := sizedCover(dir, "c.jpg", 256)
	if err != nil {
		t.Fatal(err)
	}
	info1, _ := os.Stat(p1)
	p2, err := sizedCover(dir, "c.jpg", 256)
	if err != nil {
		t.Fatal(err)
	}
	info2, _ := os.Stat(p2)
	if p2 != p1 || !info2.ModTime().Equal(info1.ModTime()) {
		t.Fatalf("cache miss: %s then %s", p1, p2)
	}

	solidJPEG(t, src, 1000, 1000, color.RGBA{240, 240, 240, 255})
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(src, later, later); err != nil {
		t.Fatal(err)
	}
	p3, err := sizedCover(dir, "c.jpg", 256)
	if err != nil {
		t.Fatal(err)
	}
	if p3 == p1 {
		t.Fatal("changed cover served the old copy")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, sizedDirName))
	if len(entries) != 1 || fileExists(p1) {
		t.Fatalf("stale copies left: %d entries", len(entries))
	}
}

// A file that is not an image is served as it is, not as an error.
func TestSizedCoverFallsBackOnBadData(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.jpg"), []byte("not an image at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := sizedCover(dir, "bad.jpg", 512)
	if err != nil || p != filepath.Join(dir, "bad.jpg") {
		t.Fatalf("bad cover: %s, %v", p, err)
	}
}

// getCoverArt honours size, keeps the original without it, and answers 304
// to a matching If-None-Match (#231).
func TestGetCoverArtSizeAndETag(t *testing.T) {
	s, _, key := keyFixture(t)
	s.CoversDir = t.TempDir()
	solidJPEG(t, filepath.Join(s.CoversDir, "cov.jpg"), 2000, 1000, color.RGBA{30, 60, 90, 255})
	if _, err := s.Pool.Exec("UPDATE albums SET cover_art = 'cov.jpg' WHERE id = 'al-1'"); err != nil {
		t.Fatal(err)
	}
	get := func(path, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Api-Key", key)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		fullChain(s).ServeHTTP(rec, req)
		return rec
	}

	orig := get("/rest/getCoverArt.view?id=al-1", "")
	if orig.Code != http.StatusOK || orig.Header().Get("ETag") == "" {
		t.Fatalf("original: %d, ETag %q", orig.Code, orig.Header().Get("ETag"))
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(orig.Body.Bytes())); err != nil || cfg.Width != 2000 {
		t.Fatalf("no size should send the original, got %dx%d: %v", cfg.Width, cfg.Height, err)
	}

	sized := get("/rest/getCoverArt.view?id=al-1&size=512", "")
	if sized.Code != http.StatusOK {
		t.Fatalf("sized: %d %s", sized.Code, sized.Body.String())
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(sized.Body.Bytes())); err != nil || cfg.Width != 512 || cfg.Height != 256 {
		t.Fatalf("size=512 sent %dx%d: %v", cfg.Width, cfg.Height, err)
	}
	if sized.Header().Get("Cache-Control") != "private, max-age=86400" {
		t.Errorf("Cache-Control %q", sized.Header().Get("Cache-Control"))
	}

	etag := sized.Header().Get("ETag")
	if again := get("/rest/getCoverArt.view?id=al-1&size=512", etag); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Fatalf("matching If-None-Match: %d, %d bytes", again.Code, again.Body.Len())
	}
	if other := get("/rest/getCoverArt.view?id=al-1&size=512", `"stale"`); other.Code != http.StatusOK {
		t.Fatalf("stale If-None-Match: %d", other.Code)
	}
}
