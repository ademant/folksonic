package server

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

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
	// Muxer is set for a cut: the original audio from Offset on, copied into
	// its own container without encoding (#284). Format and Kbps are unused.
	Muxer string
	// Fallback is the transcode to serve when the cut fails. Without one the
	// client asked for raw and gets the whole original.
	Fallback *transcodeSpec
}

// cutMuxers are the ffmpeg muxers that write a cut of a file to a pipe, by the
// file's suffix. Left out are AIFF, which needs a seekable output, WavPack,
// whose cut starts at the beginning again, and Musepack and Monkey's Audio,
// which ffmpeg cannot write.
var cutMuxers = map[string]string{
	"flac": "flac", "mp3": "mp3", "ogg": "ogg", "opus": "opus",
	"m4a": "mp4", "mp4": "mp4", "alac": "mp4", "aac": "adts",
	"wav": "wav", "wma": "asf",
}

// planTranscode decides whether a stream request needs ffmpeg and for what.
// format is the client's format parameter, maxKbps its maxBitRate (0 when
// absent), offset its timeOffset in seconds, origKbps the file's bitrate (0 when
// unknown), suffix its format. It reports false when the original file should
// be served: nothing was asked for, or the format is not one the server may
// produce.
//
// A file is encoded only when the client asked for a format or a lower bitrate.
// With only an offset, the original is cut there (#284). Where that is not
// possible, raw gets the whole original and anything else a transcode.
func planTranscode(format string, maxKbps int, offset float64, origKbps int64, suffix string, allowed []string) (transcodeSpec, bool) {
	raw := format == "raw"
	wantFormat := format != "" && !raw
	if wantFormat && !slices.Contains(allowed, format) {
		return transcodeSpec{}, false
	}
	if offset < 0 || offset > transcodeMaxOffset || math.IsNaN(offset) {
		offset = 0
	}
	lowerBitrate := !raw && maxKbps > 0 && (origKbps == 0 || origKbps > int64(maxKbps))
	if !wantFormat && !lowerBitrate {
		if offset == 0 {
			return transcodeSpec{}, false
		}
		var encoded *transcodeSpec
		if !raw {
			if spec, ok := planEncode("", maxKbps, offset, origKbps, allowed); ok {
				encoded = &spec
			}
		}
		if muxer, ok := cutMuxers[suffix]; ok {
			return transcodeSpec{Offset: offset, Muxer: muxer, Fallback: encoded}, true
		}
		if encoded == nil {
			return transcodeSpec{}, false
		}
		return *encoded, true
	}
	if !wantFormat {
		format = ""
	}
	return planEncode(format, maxKbps, offset, origKbps, allowed)
}

// planEncode picks the format and bitrate of a transcode. An empty format means
// that the client did not ask for one.
func planEncode(format string, maxKbps int, offset float64, origKbps int64, allowed []string) (transcodeSpec, bool) {
	if format == "" {
		// Opus is the better default when the client only asks for less data.
		i := slices.IndexFunc([]string{"opus", "mp3"}, func(f string) bool { return slices.Contains(allowed, f) })
		if i < 0 {
			return transcodeSpec{}, false
		}
		format = []string{"opus", "mp3"}[i]
	}
	kbps := maxKbps
	if kbps <= 0 {
		kbps = transcodeDefaultKbps
	}
	if origKbps > 0 && int64(kbps) > origKbps {
		kbps = int(origKbps)
	}
	kbps = min(max(kbps, transcodeMinKbps), transcodeMaxKbps)
	if format == "mp3" {
		kbps = mp3Bitrate(kbps)
	}
	return transcodeSpec{Format: format, Kbps: kbps, Offset: offset, ContentType: transcodeContentType(format)}, true
}

// mp3Bitrates are the bitrates of MPEG-1 layer III. Up to 160, the highest one
// MPEG-2 has for low sample rates, MPEG-2 knows all of them too.
var mp3Bitrates = []int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}

// mp3Bitrate rounds kbps down to a bitrate MP3 has. LAME would take the nearest
// one, which can be above what the client asked for (#277).
func mp3Bitrate(kbps int) int {
	best := mp3Bitrates[0]
	for _, b := range mp3Bitrates {
		if b <= kbps {
			best = b
		}
	}
	return best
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
	args = append(args, "-i", "/dev/fd/3", "-map", "0:a:0", "-vn")
	if spec.Muxer != "" {
		args = append(args, "-c:a", "copy")
		if spec.Muxer == "mp4" {
			// A normal MP4 is completed by going back to its start.
			args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof")
		}
		return append(args, "-f", spec.Muxer, "pipe:1")
	}
	// Surround is mixed down to stereo: a transcode is meant for mobile data,
	// and libopus refuses some layouts, such as 5.1(side) (#278).
	args = append(args, "-af", "aformat=channel_layouts=stereo|mono",
		"-c:a", codec, "-b:a", fmt.Sprintf("%dk", spec.Kbps))
	if spec.Format == "opus" {
		// The default, unconstrained VBR, goes far above the bitrate on tonal
		// music (#277).
		args = append(args, "-vbr", "constrained")
	}
	return append(args, "-f", muxer, "pipe:1")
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
	var suffix string
	if song, err := repoFindSong(r.Context(), s.Pool, id); err == nil && song != nil {
		orig, suffix = song.Bitrate, song.Suffix
	}
	return planTranscode(format, maxKbps, offset, orig, suffix, s.transcodeFormats)
}

// serveWithFFmpeg serves spec, or its fallback when the original cannot be cut.
// origType is the content type of the original. It reports false when nothing
// was sent and the caller should serve the whole original.
func (s *State) serveWithFFmpeg(w http.ResponseWriter, r *http.Request, f *os.File, id string, spec transcodeSpec, origType, ffmpeg string) bool {
	if spec.Muxer != "" {
		spec.ContentType = origType
	}
	// Only whole encodes are kept: a start position is hardly asked for twice.
	if s.transcodes != nil && spec.Muxer == "" && spec.Offset == 0 && s.serveCached(w, r, f, id, spec, ffmpeg) {
		return true
	}
	if s.serveTranscode(w, r, f, spec, ffmpeg) {
		return true
	}
	return spec.Fallback != nil && s.serveTranscode(w, r, f, *spec.Fallback, ffmpeg)
}

// serveTranscode runs ffmpeg on the opened file and streams its output. The
// process ends when the client disconnects or the output ends.
//
// The response starts with the first output, so an ffmpeg that fails before it
// gets an error answer instead of an empty 200 (#278). A failed cut (#284)
// sends nothing and reports false, so the caller can serve something else. A
// failure later in the stream is only logged.
func (s *State) serveTranscode(w http.ResponseWriter, r *http.Request, f *os.File, spec transcodeSpec, ffmpeg string) bool {
	if err := s.takeSlot(); err != nil {
		w.Header().Set("Retry-After", "5")
		writeErrorStatus(w, http.StatusServiceUnavailable, 0, "Too many transcodes are running; try again shortly")
		return true
	}
	defer func() { <-s.transcodeSem }()
	cmd := exec.CommandContext(r.Context(), ffmpeg, ffmpegArgs(spec)...)
	cmd.ExtraFiles = []*os.File{f}
	var stderr errorText
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		logging.Errorf("transcode pipe: %v", err)
		writeError(w, 0, "transcoding failed")
		return true
	}
	if err := cmd.Start(); err != nil {
		logging.Errorf("transcode start: %v", err)
		writeError(w, 0, "transcoding failed")
		return true
	}
	bpm.LowerPriority(cmd.Process.Pid)
	br := bufio.NewReaderSize(out, 32<<10)
	// A cut FLAC needs its whole header, see unknownLength.
	head, _ := br.Peek(flacHeadLen)
	if len(head) == 0 {
		waitErr := cmd.Wait()
		if r.Context().Err() != nil {
			return true
		}
		if waitErr != nil && spec.Muxer != "" {
			logging.Warnf("transcode: cannot cut %s: %v: %s", spec.Muxer, waitErr, &stderr)
			return false
		}
		logging.Errorf("transcode: no output: %v: %s", waitErr, &stderr)
		writeError(w, 0, "transcoding failed")
		return true
	}
	if spec.Muxer == "flac" {
		unknownLength(head)
	}
	// The output has no length and no byte ranges, so the response says so by
	// its type alone and the original's metadata is left as it is.
	w.Header().Set("Content-Type", spec.ContentType)
	_, copyErr := io.Copy(idleWriter{ResponseWriter: w, rc: http.NewResponseController(w)}, br)
	if waitErr := cmd.Wait(); waitErr != nil && copyErr == nil && r.Context().Err() == nil {
		logging.Errorf("transcode: %v: %s", waitErr, &stderr)
	}
	return true
}

// flacHeadLen is the FLAC marker, a block header and the STREAMINFO block.
const flacHeadLen = 4 + 4 + 34

// unknownLength clears the number of samples and the MD5 in the STREAMINFO of a
// cut FLAC, in place. Both describe the whole file; zero means unknown.
func unknownLength(head []byte) {
	if len(head) < flacHeadLen || string(head[:4]) != "fLaC" || head[4]&0x7f != 0 {
		return
	}
	info := head[8:]
	info[13] &= 0xf0 // the upper 4 of 36 bits share a byte with the sample size
	clear(info[14:34])
}

// errorText keeps the first part of what ffmpeg writes to stderr, for the log.
type errorText struct{ b []byte }

func (e *errorText) Write(p []byte) (int, error) {
	e.b = append(e.b, p[:min(len(p), max(0, 1000-len(e.b)))]...)
	return len(p), nil
}

func (e *errorText) String() string { return strings.Join(strings.Fields(string(e.b)), " ") }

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
