package server

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"

	"github.com/tsirysndr/tinysonic/internal/bpm"
	"github.com/tsirysndr/tinysonic/internal/config"
	"github.com/tsirysndr/tinysonic/internal/logging"
)

// On-request transcoding for stream (#245). Planning and the ffmpeg arguments
// are pure functions so they can be tested. The ffmpeg input is the file that
// stream already opened (through the music folder's root), passed as an
// inherited descriptor, so no path from the request reaches the command line.

const (
	transcodeDefaultKbps = 128
	transcodeMinKbps     = 32
	transcodeMaxKbps     = 320
	transcodeMaxOffset   = 86400 // seconds
)

// transcodeSpec is one transcode: the output format, its bitrate in kbps, and
// the start position in seconds.
type transcodeSpec struct {
	Format      string
	Kbps        int
	Offset      float64
	ContentType string
}

// planTranscode decides whether a stream request needs a transcode and what it
// is. format is the client's format parameter, maxKbps its maxBitRate (0 when
// absent), offset its timeOffset in seconds, origKbps the file's bitrate (0 when
// unknown). It reports false when the original file should be served: nothing
// was asked for, or the format is not one the server may produce.
func planTranscode(format string, maxKbps int, offset float64, origKbps int64, allowed []string) (transcodeSpec, bool) {
	wantFormat := format != "" && format != "raw"
	if wantFormat && !slices.Contains(allowed, format) {
		return transcodeSpec{}, false
	}
	lowerBitrate := maxKbps > 0 && (origKbps == 0 || origKbps > int64(maxKbps))
	if !wantFormat && !lowerBitrate && offset <= 0 {
		return transcodeSpec{}, false
	}
	out := format
	if !wantFormat {
		// Opus is the better default when the client only asks for less data.
		out = ""
		for _, f := range []string{"opus", "mp3"} {
			if slices.Contains(allowed, f) {
				out = f
				break
			}
		}
		if out == "" {
			return transcodeSpec{}, false
		}
	}
	kbps := maxKbps
	if kbps <= 0 {
		kbps = transcodeDefaultKbps
	}
	if origKbps > 0 && int64(kbps) > origKbps {
		kbps = int(origKbps)
	}
	kbps = min(max(kbps, transcodeMinKbps), transcodeMaxKbps)
	if offset < 0 || offset > transcodeMaxOffset || math.IsNaN(offset) {
		offset = 0
	}
	return transcodeSpec{Format: out, Kbps: kbps, Offset: offset, ContentType: transcodeContentType(out)}, true
}

// transcodeContentType is the type of a transcode's output.
func transcodeContentType(format string) string {
	if format == "opus" {
		return "audio/ogg"
	}
	return "audio/mpeg"
}

// ffmpegArgs builds the ffmpeg command for spec. The input is the inherited
// file descriptor 3; output goes to stdout. Only audio is kept.
func ffmpegArgs(spec transcodeSpec) []string {
	codec, muxer := "libmp3lame", "mp3"
	if spec.Format == "opus" {
		codec, muxer = "libopus", "ogg"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error"}
	if spec.Offset > 0 {
		args = append(args, "-ss", strconv.FormatFloat(spec.Offset, 'f', 3, 64))
	}
	return append(args,
		"-i", "/dev/fd/3",
		"-map", "0:a:0", "-vn",
		"-c:a", codec, "-b:a", fmt.Sprintf("%dk", spec.Kbps),
		"-f", muxer, "pipe:1",
	)
}

// transcodeFor reads the transcode parameters of a stream request. It returns
// false when the original should be served, including when transcoding is off
// or ffmpeg is missing. The bitrate is read from the database only when a
// request asks for something that may need it.
func (s *State) transcodeFor(r *http.Request, id string) (transcodeSpec, bool) {
	format := queryFirst(r, "format")
	maxKbps, _ := strconv.Atoi(queryFirst(r, "maxBitRate"))
	offset, _ := strconv.ParseFloat(queryFirst(r, "timeOffset"), 64)
	if !s.transcodeEnabled || (format == "" || format == "raw") && maxKbps <= 0 && offset <= 0 {
		return transcodeSpec{}, false
	}
	var orig int64
	if song, err := repoFindSong(r.Context(), s.Pool, id); err == nil && song != nil {
		orig = song.Bitrate
	}
	spec, ok := planTranscode(format, maxKbps, offset, orig, s.transcodeFormats)
	if !ok {
		return transcodeSpec{}, false
	}
	return spec, true
}

// serveTranscode runs ffmpeg on the opened file and streams its output. The
// process ends when the client disconnects or the output ends.
func (s *State) serveTranscode(w http.ResponseWriter, r *http.Request, f *os.File, spec transcodeSpec, ffmpeg string) {
	select {
	case s.transcodeSem <- struct{}{}:
		defer func() { <-s.transcodeSem }()
	default:
		w.Header().Set("Retry-After", "5")
		writeErrorStatus(w, http.StatusServiceUnavailable, 0, "Too many transcodes are running; try again shortly")
		return
	}
	cmd := exec.CommandContext(r.Context(), ffmpeg, ffmpegArgs(spec)...)
	cmd.ExtraFiles = []*os.File{f}
	out, err := cmd.StdoutPipe()
	if err != nil {
		logging.Errorf("transcode pipe: %v", err)
		writeError(w, 0, "transcoding failed")
		return
	}
	if err := cmd.Start(); err != nil {
		logging.Errorf("transcode start: %v", err)
		writeError(w, 0, "transcoding failed")
		return
	}
	bpm.LowerPriority(cmd.Process.Pid)
	// The output has no length and no byte ranges, so the response says so by
	// its type alone and the original's metadata is left as it is.
	w.Header().Set("Content-Type", spec.ContentType)
	_, copyErr := io.Copy(idleWriter{ResponseWriter: w, rc: http.NewResponseController(w)}, out)
	if waitErr := cmd.Wait(); waitErr != nil && copyErr == nil && r.Context().Err() == nil {
		logging.Errorf("transcode: %v", waitErr)
	}
}

// transcodeLimit is the number of transcodes that may run at once.
func transcodeLimit(cfg config.Transcoding) int {
	if cfg.MaxConcurrent < 1 {
		return config.DefaultTranscodeMaxConcurrent
	}
	return cfg.MaxConcurrent
}

// ffmpegFor resolves ffmpeg for a transcode, or reports false so the original
// is served.
func (s *State) ffmpegFor() (string, bool) {
	p, err := bpm.FindFFmpeg(s.FFmpegPath)
	if err != nil {
		logging.Debugf("transcode unavailable: %v", err)
		return "", false
	}
	return p, true
}
