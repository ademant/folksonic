package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsirysndr/tinysonic/internal/bpm"
)

var both = []string{"opus", "mp3"}

// Without any transcode parameter, or for raw, the original is served.
func TestPlanTranscodeKeepsOriginal(t *testing.T) {
	for _, c := range []struct {
		name   string
		format string
		maxK   int
		offset float64
		orig   int64
	}{
		{"nothing asked", "", 0, 0, 320},
		{"raw", "raw", 0, 0, 320},
		{"max above original", "", 320, 0, 128},
		{"raw at the original bitrate", "raw", 128, 0, 128},
	} {
		if _, ok := planTranscode(c.format, c.maxK, c.offset, c.orig, both); ok {
			t.Errorf("%s: transcoded, want the original", c.name)
		}
	}
}

// A lower maxBitRate transcodes to Opus, at that bitrate, unless the file is
// already below it. An unknown bitrate is transcoded.
func TestPlanTranscodeLowerBitrate(t *testing.T) {
	spec, ok := planTranscode("", 96, 0, 900, both)
	if !ok || spec.Format != "opus" || spec.Kbps != 96 || spec.ContentType != "audio/ogg" {
		t.Fatalf("lower bitrate: %+v ok=%v", spec, ok)
	}
	if _, ok := planTranscode("", 96, 0, 64, both); ok {
		t.Error("a 64 kbps file was transcoded for maxBitRate=96")
	}
	spec, ok = planTranscode("", 96, 0, 0, both)
	if !ok || spec.Kbps != 96 {
		t.Errorf("unknown bitrate: %+v ok=%v", spec, ok)
	}
}

// The requested format wins, and mp3 gets its own content type.
func TestPlanTranscodeFormat(t *testing.T) {
	spec, ok := planTranscode("mp3", 0, 0, 320, both)
	if !ok || spec.Format != "mp3" || spec.Kbps != 128 || spec.ContentType != "audio/mpeg" {
		t.Fatalf("mp3: %+v ok=%v", spec, ok)
	}
}

// A bitrate is clamped to 32..320 and never raised above the original.
func TestPlanTranscodeClampsBitrate(t *testing.T) {
	if spec, _ := planTranscode("opus", 1, 0, 0, both); spec.Kbps != 32 {
		t.Errorf("below the minimum: %d", spec.Kbps)
	}
	if spec, _ := planTranscode("opus", 9999, 0, 0, both); spec.Kbps != 320 {
		t.Errorf("above the maximum: %d", spec.Kbps)
	}
	if spec, _ := planTranscode("opus", 0, 0, 80, both); spec.Kbps != 80 {
		t.Errorf("format only, original 80: %d", spec.Kbps)
	}
}

// A format the server does not offer is answered with the original.
func TestPlanTranscodeRefusesOtherFormats(t *testing.T) {
	for _, f := range []string{"flac", "aac", "ogg", "../../x", "opus;rm"} {
		if _, ok := planTranscode(f, 96, 0, 900, both); ok {
			t.Errorf("format %q was transcoded", f)
		}
	}
	if _, ok := planTranscode("opus", 96, 0, 900, []string{"mp3"}); ok {
		t.Error("opus was transcoded although only mp3 is allowed")
	}
}

// timeOffset asks for a transcode; a bad offset is ignored.
func TestPlanTranscodeOffset(t *testing.T) {
	spec, ok := planTranscode("", 0, 42.5, 320, both)
	if !ok || spec.Offset != 42.5 {
		t.Fatalf("offset: %+v ok=%v", spec, ok)
	}
	for _, bad := range []float64{-1, 1e9} {
		if spec, _ := planTranscode("", 0, bad, 320, both); spec.Offset != 0 {
			t.Errorf("offset %v kept as %v", bad, spec.Offset)
		}
	}
}

// The ffmpeg command takes only the fixed input descriptor, and the bitrate and
// offset as numbers.
func TestFFmpegArgs(t *testing.T) {
	args := ffmpegArgs(transcodeSpec{Format: "opus", Kbps: 96, Offset: 12.3456})
	joined := strings.Join(args, " ")
	for _, want := range []string{"-ss 12.346", "-i /dev/fd/3", "-c:a libopus", "-b:a 96k", "-f ogg pipe:1", "-vn"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q lack %q", joined, want)
		}
	}
	mp3 := strings.Join(ffmpegArgs(transcodeSpec{Format: "mp3", Kbps: 128}), " ")
	if !strings.Contains(mp3, "-c:a libmp3lame") || strings.Contains(mp3, "-ss") {
		t.Errorf("mp3 args: %q", mp3)
	}
}

// makeWAV writes a three second tone, or skips the test without ffmpeg.
func makeWAV(t *testing.T) (string, *os.File) {
	t.Helper()
	ff, err := bpm.FindFFmpeg("")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "tone.wav")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi",
		"-i", "sine=frequency=440:duration=3", src).CombinedOutput(); err != nil {
		t.Fatalf("make test audio: %v: %s", err, out)
	}
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return ff, f
}

// A real Opus transcode is served as audio/ogg with the Ogg magic and no
// byte ranges.
func TestServeTranscodeOpus(t *testing.T) {
	ff, f := makeWAV(t)
	s := &State{transcodeSem: make(chan struct{}, 1)}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/rest/stream.view", nil)
	s.serveTranscode(rec, req, f, transcodeSpec{Format: "opus", Kbps: 64, ContentType: "audio/ogg"}, ff)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/ogg" {
		t.Fatalf("status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte("OggS")) {
		t.Fatalf("body does not start with an Ogg page: %d bytes", rec.Body.Len())
	}
	if rec.Header().Get("Accept-Ranges") != "" {
		t.Error("a transcode advertises byte ranges")
	}
}

// A transcode with timeOffset is shorter than the full file, and MP3 output is
// served as audio/mpeg.
func TestServeTranscodeMP3Offset(t *testing.T) {
	ff, f := makeWAV(t)
	s := &State{transcodeSem: make(chan struct{}, 1)}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/rest/stream.view", nil)
	s.serveTranscode(rec, req, f, transcodeSpec{Format: "mp3", Kbps: 64, Offset: 2, ContentType: "audio/mpeg"}, ff)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec.Body.Len() == 0 {
		t.Fatal("empty transcode")
	}
	full := transcodeAll(t, ff, f, transcodeSpec{Format: "mp3", Kbps: 64, ContentType: "audio/mpeg"})
	if rec.Body.Len() >= full {
		t.Errorf("offset output %d bytes is not shorter than the full %d", rec.Body.Len(), full)
	}
}

func transcodeAll(t *testing.T, ff string, f *os.File, spec transcodeSpec) int {
	t.Helper()
	s := &State{transcodeSem: make(chan struct{}, 1)}
	rec := httptest.NewRecorder()
	s.serveTranscode(rec, httptest.NewRequest(http.MethodGet, "/", nil), f, spec, ff)
	return rec.Body.Len()
}

// When the limit is reached the request is refused with 503 and a retry hint.
func TestServeTranscodeBusy(t *testing.T) {
	ff, f := makeWAV(t)
	s := &State{transcodeSem: make(chan struct{}, 1)}
	s.transcodeSem <- struct{}{}
	rec := httptest.NewRecorder()
	s.serveTranscode(rec, httptest.NewRequest(http.MethodGet, "/", nil), f, transcodeSpec{Format: "opus", Kbps: 64}, ff)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("status %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

// A client that goes away stops the transcode: the context is cancelled and the
// call returns instead of waiting for the full output.
func TestServeTranscodeStopsOnCancel(t *testing.T) {
	ff, f := makeWAV(t)
	s := &State{transcodeSem: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
		s.serveTranscode(rec, req, f, transcodeSpec{Format: "mp3", Kbps: 64, ContentType: "audio/mpeg"}, ff)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("transcode did not stop after the client went away")
	}
}
