package config

import (
	"fmt"
	"slices"
)

// Transcoding lets the stream endpoint serve a lower bitrate or another format
// when a client asks for one, for example on mobile data (#245). It needs
// ffmpeg (ffmpeg_path); without it the original file is served as before.
type Transcoding struct {
	// Enabled turns on transcoding. Default true.
	Enabled bool `toml:"enabled"`
	// Formats are the output formats a client may ask for: "opus" and "mp3".
	// Any other format is answered with the original file. Default both.
	Formats []string `toml:"formats"`
	// MaxConcurrent caps the transcodes running at once; more are refused with
	// 503 until one ends. Default 2.
	MaxConcurrent int `toml:"max_concurrent"`
	// CacheMaxMB is the size in MiB up to which finished transcodes are kept, to
	// play them again without ffmpeg (#268). 0, the default, keeps none.
	CacheMaxMB int `toml:"cache_max_mb"`
	// CacheDir is where they are kept. Default "transcodes".
	CacheDir string `toml:"cache_dir"`
}

// Transcoding defaults and limits.
const (
	DefaultTranscodeMaxConcurrent = 2
	maxTranscodeConcurrent        = 16
	maxTranscodeCacheMB           = 1 << 20
)

// TranscodeFormats are the formats the server can produce.
var TranscodeFormats = []string{"opus", "mp3"}

// normalise applies the defaults for keys the file leaves out and checks the
// values. The *Set arguments say whether the file gave each key.
func (t *Transcoding) normalise(enabledSet, formatsSet, concurrentSet bool) error {
	if !enabledSet {
		t.Enabled = true
	}
	if !formatsSet || len(t.Formats) == 0 {
		t.Formats = slices.Clone(TranscodeFormats)
	}
	for _, f := range t.Formats {
		if !slices.Contains(TranscodeFormats, f) {
			return fmt.Errorf("config: transcoding.formats: %q is not one of %v", f, TranscodeFormats)
		}
	}
	if t.CacheMaxMB < 0 || t.CacheMaxMB > maxTranscodeCacheMB {
		return fmt.Errorf("config: transcoding.cache_max_mb must be between 0 and %d", maxTranscodeCacheMB)
	}
	if t.CacheDir == "" {
		t.CacheDir = "transcodes"
	}
	if !concurrentSet {
		t.MaxConcurrent = DefaultTranscodeMaxConcurrent
	}
	if t.MaxConcurrent < 1 || t.MaxConcurrent > maxTranscodeConcurrent {
		return fmt.Errorf("config: transcoding.max_concurrent must be between 1 and %d", maxTranscodeConcurrent)
	}
	return nil
}
