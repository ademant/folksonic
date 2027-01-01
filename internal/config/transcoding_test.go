package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// loadWithTranscoding writes a minimal config plus extra and loads it.
func loadWithTranscoding(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tinysonic.toml")
	if err := os.WriteFile(path, []byte("music_dirs = [\"/srv/music\"]\n"+extra), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// Transcoding is on by default, with both formats and two transcodes at once.
func TestTranscodingDefaults(t *testing.T) {
	c, err := loadWithTranscoding(t, "")
	if err != nil {
		t.Fatal(err)
	}
	want := Transcoding{Enabled: true, Formats: []string{"opus", "mp3"}, MaxConcurrent: 2, CacheDir: filepath.Join(filepath.Dir(c.DatabasePath), "transcodes")}
	if !reflect.DeepEqual(c.Transcoding, want) {
		t.Fatalf("defaults = %+v, want %+v", c.Transcoding, want)
	}
}

// A file can switch transcoding off, and narrow the formats and the limit.
func TestTranscodingSettings(t *testing.T) {
	c, err := loadWithTranscoding(t, "[transcoding]\nenabled = false\nformats = [\"mp3\"]\nmax_concurrent = 4\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Transcoding.Enabled || !reflect.DeepEqual(c.Transcoding.Formats, []string{"mp3"}) || c.Transcoding.MaxConcurrent != 4 {
		t.Fatalf("settings = %+v", c.Transcoding)
	}
}

// Unknown formats and out-of-range limits stop the server from starting.
func TestTranscodingRejectsBadValues(t *testing.T) {
	for _, extra := range []string{
		"[transcoding]\nformats = [\"flac\"]\n",
		"[transcoding]\nformats = [\"opus;rm\"]\n",
		"[transcoding]\nmax_concurrent = 0\n",
		"[transcoding]\nmax_concurrent = 99\n",
		"[transcoding]\ncache_max_mb = -1\n",
	} {
		_, err := loadWithTranscoding(t, extra)
		if err == nil {
			t.Errorf("accepted %q", extra)
			continue
		}
		if !strings.Contains(err.Error(), "transcoding") {
			t.Errorf("%q: error does not name the setting: %v", extra, err)
		}
	}
}
