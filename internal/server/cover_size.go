package server

import (
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "image/gif" // GIF decoding (first frame)

	_ "golang.org/x/image/bmp" // BMP decoding
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff" // TIFF decoding
	_ "golang.org/x/image/webp" // WebP decoding; output stays JPEG or PNG

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// Sized covers (#231). A request for getCoverArt with a size is rounded up to
// the smallest step that covers it, so a client asking for 512 px never gets
// the full scan. Only steps that are requested are generated, each once per
// album, and kept under sized/ in the covers directory.

// coverSteps are the longer-side sizes in pixels a request is rounded up to.
var coverSteps = []int{128, 256, 512, 1024}

const (
	coverJPEGQuality = 85
	// maxCoverPixels bounds the decoded image, so a huge scan cannot use
	// gigabytes of memory during a resize. Larger covers are served unchanged.
	maxCoverPixels = 25_000_000
	sizedDirName   = "sized"
)

// coverStep returns the step for a requested size: the smallest step at or
// above it. ok is false when the original must be served: no size, a size
// that is not positive, or a size above the largest step.
func coverStep(requested int) (step int, ok bool) {
	if requested <= 0 {
		return 0, false
	}
	for _, s := range coverSteps {
		if requested <= s {
			return s, true
		}
	}
	return 0, false
}

// sizedCover returns the file to serve for filename at step: a resized copy
// under sized/, or the original when no resize applies (the cover is already
// no larger than the step, cannot be decoded, or is too big to resize). The
// cached name carries the source's size and modification time, so a changed
// cover is resized again and the stale copy is removed.
func sizedCover(coversDir, filename string, step int) (string, error) {
	src := filepath.Join(coversDir, filename)
	info, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	cfg, err := decodeConfig(src)
	if err != nil || cfg.Width*cfg.Height > maxCoverPixels {
		return src, nil
	}
	if max(cfg.Width, cfg.Height) <= step {
		return src, nil // never upscale
	}

	dir := filepath.Join(coversDir, sizedDirName)
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	stamp := fmt.Sprintf("%s.%d.%d.%d", base, step, info.Size(), info.ModTime().UnixNano())
	for _, ext := range []string{"jpg", "png"} {
		if p := filepath.Join(dir, stamp+"."+ext); fileExists(p) {
			return p, nil
		}
	}

	err = renderOnce(src+"|"+strconv.Itoa(step), func() error {
		return renderSized(src, dir, base, stamp, step)
	})
	if errors.Is(err, ErrCoverBusy) {
		return "", err
	}
	if err != nil {
		logging.Warnf("cover %s: resize to %d failed, serving the original: %v", filename, step, err)
		return src, nil
	}
	// Another request may have rendered the same cover; either way the file is
	// now on disk under one of the two extensions.
	for _, ext := range []string{"jpg", "png"} {
		if p := filepath.Join(dir, stamp+"."+ext); fileExists(p) {
			return p, nil
		}
	}
	return src, nil
}

// renderSized renders the sized copy of src and writes it under dir.
func renderSized(src, dir, base, stamp string, step int) error {
	img, err := renderCover(src, step)
	if err != nil {
		return err
	}
	ext := "jpg"
	if hasTransparency(img) {
		ext = "png"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	final := filepath.Join(dir, stamp+"."+ext)
	if err := writeSized(dir, final, img, ext); err != nil {
		return err
	}
	removeStaleSized(dir, base, step, filepath.Base(final))
	return nil
}

// Cover renders run at most coverRenderSlots at a time (#252). A render
// decodes the whole image, up to about 200 MiB for a 25-megapixel cover. A
// request that cannot get a slot within coverRenderWait gets ErrCoverBusy. Two
// requests for the same cover and step share one render.
const (
	coverRenderSlots = 2
	coverRenderWait  = 2 * time.Second
)

// ErrCoverBusy means the render slots were full for coverRenderWait.
var ErrCoverBusy = errors.New("cover renders are busy")

type renderFlight struct {
	done chan struct{}
	err  error
}

var (
	renderSlots   = make(chan struct{}, coverRenderSlots)
	renderMu      sync.Mutex
	renderFlights = map[string]*renderFlight{}
)

// renderOnce runs fn for key, unless a render for key is already running: then
// it waits for that render and returns its result.
func renderOnce(key string, fn func() error) error {
	renderMu.Lock()
	if f, ok := renderFlights[key]; ok {
		renderMu.Unlock()
		<-f.done
		return f.err
	}
	f := &renderFlight{done: make(chan struct{})}
	renderFlights[key] = f
	renderMu.Unlock()

	f.err = runInSlot(fn)

	renderMu.Lock()
	delete(renderFlights, key)
	renderMu.Unlock()
	close(f.done)
	return f.err
}

// runInSlot waits for a render slot for at most coverRenderWait and runs fn in it.
func runInSlot(fn func() error) error {
	t := time.NewTimer(coverRenderWait)
	defer t.Stop()
	select {
	case renderSlots <- struct{}{}:
	case <-t.C:
		return ErrCoverBusy
	}
	defer func() { <-renderSlots }()
	return fn()
}

// decodeConfig reads the size and format of an image without decoding it.
func decodeConfig(path string) (image.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return image.Config{}, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	return cfg, err
}

// renderCover decodes the image and scales it so its longer side is step,
// keeping the aspect ratio. The result has alpha, so transparency can be
// checked.
func renderCover(path string, step int) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := step, step
	if b.Dx() >= b.Dy() {
		h = max(1, b.Dy()*step/b.Dx())
	} else {
		w = max(1, b.Dx()*step/b.Dy())
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	return dst, nil
}

// hasTransparency reports whether any pixel is not fully opaque. Only such
// covers are written as PNG; everything else is JPEG, which is smaller.
func hasTransparency(img *image.NRGBA) bool {
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0xFF {
			return true
		}
	}
	return false
}

// writeSized encodes img to a temporary file in dir and renames it to final,
// so a reader never sees half a cover (as writeCover does).
func writeSized(dir, final string, img *image.NRGBA, ext string) error {
	tmp, err := os.CreateTemp(dir, ".sized-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	var encErr error
	if ext == "png" {
		encErr = png.Encode(tmp, img)
	} else {
		encErr = jpeg.Encode(tmp, img, &jpeg.Options{Quality: coverJPEGQuality})
	}
	if cerr := tmp.Close(); encErr == nil {
		encErr = cerr
	}
	if encErr != nil {
		return encErr
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), final)
}

// removeStaleSized deletes earlier copies of one album cover at one step, the
// ones made from a cover that has since changed. keep is the current file.
func removeStaleSized(dir, base string, step int, keep string) {
	prefix := fmt.Sprintf("%s.%d.", base, step)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if name != keep && strings.HasPrefix(name, prefix) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// requestedSize reads the Subsonic size parameter; an absent or invalid one is 0.
func requestedSize(r *http.Request) int {
	n, err := strconv.Atoi(queryFirst(r, "size"))
	if err != nil {
		return 0
	}
	return n
}

// serveCover sends a cover file. Its ETag names the file, its size and its
// modification time, so a client that sends If-None-Match gets 304 and
// keeps the copy it has (#231).
func serveCover(w http.ResponseWriter, r *http.Request, path string) {
	f, err := os.Open(path)
	if err != nil {
		writeErrorStatus(w, http.StatusNotFound, 70, "Cover art not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeErrorStatus(w, http.StatusNotFound, 70, "Cover art not found")
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%s-%d-%d"`, filepath.Base(path), info.Size(), info.ModTime().UnixNano()))
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), f)
}
