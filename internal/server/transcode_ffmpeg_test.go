package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/tsirysndr/tinysonic/internal/bpm"
)

// makeAudio encodes an ffmpeg source expression to name, or skips the test
// without ffmpeg.
func makeAudio(t *testing.T, name, source string, args ...string) (ffmpeg string, f *os.File) {
	t.Helper()
	ff, err := bpm.FindFFmpeg("")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	path := filepath.Join(t.TempDir(), name)
	cmd := append([]string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", source}, args...)
	if out, err := exec.Command(ff, append(cmd, path)...).CombinedOutput(); err != nil {
		t.Skipf("this ffmpeg cannot make %s: %v: %s", name, err, out)
	}
	if f, err = os.Open(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return ff, f
}

// serveSpec runs one spec and returns the response.
func serveSpec(f *os.File, spec transcodeSpec, origType, ffmpeg string) (*httptest.ResponseRecorder, bool) {
	s := &State{transcodeSem: make(chan struct{}, 1)}
	rec := httptest.NewRecorder()
	done := s.serveWithFFmpeg(rec, httptest.NewRequest(http.MethodGet, "/rest/stream.view", nil), f, "so-1", spec, origType, ffmpeg)
	return rec, done
}

// ffmpegInfo decodes data and returns what ffmpeg prints about it.
func ffmpegInfo(t *testing.T, ff string, data []byte, args ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(ff, append(append([]string{"-hide_banner", "-nostdin", "-i", path}, args...), "-f", "null", "-")...).CombinedOutput()
	if err != nil {
		t.Fatalf("decoding the output: %v: %s", err, out)
	}
	return string(out)
}

// An ffmpeg that fails before any output is an error answer, not an empty 200.
// A failed cut falls back to the transcode, or to the whole original (#278,
// #284).
func TestFailedTranscodeIsAnError(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	failing := script("failing", "echo broken >&2; exit 1")
	onlyEncodes := script("encodes", `case "$*" in *"-c:a copy"*) exit 1;; *) printf encoded;; esac`)
	f, err := os.Open(failing)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	opus := transcodeSpec{Format: "opus", Kbps: 64, ContentType: "audio/ogg"}

	rec, done := serveSpec(f, opus, "audio/flac", failing)
	if !done || !strings.Contains(rec.Body.String(), `"status":"failed"`) || rec.Header().Get("Content-Type") == "audio/ogg" {
		t.Errorf("failed transcode: done=%v %q %s", done, rec.Header().Get("Content-Type"), rec.Body)
	}
	if rec, done = serveSpec(f, transcodeSpec{Muxer: "flac", Offset: 1}, "audio/flac", failing); done || rec.Body.Len() != 0 {
		t.Errorf("a failed raw cut must leave the response to the original: done=%v %s", done, rec.Body)
	}
	rec, done = serveSpec(f, transcodeSpec{Muxer: "flac", Offset: 1, Fallback: &opus}, "audio/flac", onlyEncodes)
	if !done || rec.Body.String() != "encoded" || rec.Header().Get("Content-Type") != "audio/ogg" {
		t.Errorf("fallback: done=%v %q %s", done, rec.Header().Get("Content-Type"), rec.Body)
	}
}

// Surround with a layout libopus refuses becomes stereo; mono stays mono.
func TestTranscodeChannelLayouts(t *testing.T) {
	for _, c := range []struct{ name, source, want string }{
		{"5.1(side)", "sine=d=1,pan=5.1(side)|c0=c0|c1=c0|c2=c0|c3=c0|c4=c0|c5=c0", "stereo"},
		{"mono", "sine=d=1", "mono"},
	} {
		ff, f := makeAudio(t, "in.flac", c.source)
		for _, format := range both {
			rec, _ := serveSpec(f, transcodeSpec{Format: format, Kbps: 64, ContentType: transcodeContentType(format)}, "", ff)
			info := ffmpegInfo(t, ff, rec.Body.Bytes())
			if !strings.Contains(strings.Split(info, "Stream mapping")[0], ", "+c.want+",") {
				t.Errorf("%s to %s is not %s:\n%s", c.name, format, c.want, info)
			}
		}
	}
}

// A tonal source stays close to the requested Opus bitrate (#277).
func TestOpusBitrateIsALimit(t *testing.T) {
	const seconds = 10
	ff, f := makeAudio(t, "in.flac", "aevalsrc=0.2*sin(2*PI*440*t)+0.2*sin(2*PI*1320*t)+0.1*sin(2*PI*5000*t)|0.3*sin(2*PI*660*t):d=10")
	for _, kbps := range []int{32, 64, 128} {
		rec, _ := serveSpec(f, transcodeSpec{Format: "opus", Kbps: kbps, ContentType: "audio/ogg"}, "", ff)
		got := float64(rec.Body.Len()) * 8 / 1000 / seconds
		if got < 5 || got > float64(kbps)*1.1+2 {
			t.Errorf("%d kbps asked, %.1f sent", kbps, got)
		}
	}
}

var (
	silenceEnd = regexp.MustCompile(`silence_end: ([0-9.]+)`)
	decoded    = regexp.MustCompile(`time=00:00:([0-9.]+)`)
)

// A cut keeps the codec, starts at the offset and ends with the file. The
// source is silent for 6 of 10 seconds, so a cut at 4 is silent for 2 (#284).
func TestCutKeepsCodecAndPosition(t *testing.T) {
	const source = "aevalsrc=if(gte(t\\,6)\\,0.5*sin(2*PI*440*t)\\,0):d=10:s=44100"
	for _, c := range []struct {
		name, codec string
		args        []string
	}{
		{"a.flac", "flac", nil},
		{"a.mp3", "mp3", []string{"-b:a", "192k"}},
		{"a.ogg", "vorbis", []string{"-c:a", "libvorbis"}},
		{"a.opus", "opus", []string{"-c:a", "libopus"}},
		{"a.m4a", "aac", []string{"-c:a", "aac"}},
		{"b.m4a", "alac", []string{"-c:a", "alac"}},
		{"a.wav", "pcm_s16le", nil},
		{"a.aac", "aac", []string{"-c:a", "aac", "-f", "adts"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ff, f := makeAudio(t, c.name, source, c.args...)
			spec, ok := planTranscode("raw", 0, 4, 900, strings.TrimPrefix(filepath.Ext(c.name), "."), both)
			if !ok {
				t.Fatal("not planned as a cut")
			}
			rec, done := serveSpec(f, spec, "audio/x-original", ff)
			if !done || rec.Header().Get("Content-Type") != "audio/x-original" {
				t.Fatalf("done=%v type=%q", done, rec.Header().Get("Content-Type"))
			}
			info := ffmpegInfo(t, ff, rec.Body.Bytes(), "-af", "silencedetect=n=-40dB:d=0.3")
			if !strings.Contains(info, "Audio: "+c.codec) {
				t.Errorf("codec is not %s:\n%s", c.codec, info)
			}
			for what, want := range map[*regexp.Regexp]float64{silenceEnd: 2, decoded: 6} {
				all := what.FindAllStringSubmatch(info, -1)
				if len(all) == 0 {
					t.Fatalf("no %v in:\n%s", what, info)
				}
				if got, _ := strconv.ParseFloat(all[len(all)-1][1], 64); got < want-0.15 || got > want+0.15 {
					t.Errorf("%v = %.2f, want %.1f", what, got, want)
				}
			}
			if c.codec == "flac" && strings.Contains(info, "Duration: 00:00:10") {
				t.Error("the cut still claims the length of the whole file")
			}
		})
	}
}
