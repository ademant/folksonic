package scanner

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestHiddenName(t *testing.T) {
	for name, want := range map[string]bool{
		".Trash-1000": true, ".stversions": true, ".a.mp3": true, "a": false, ".": false, "..": false,
		"...And Justice for All": false, ".38 Special": false, ".5: The Gray Chapter": false,
	} {
		if got := hiddenName(name); got != want {
			t.Errorf("%q: %v", name, got)
		}
	}
}

// library lists the songs by their path from music.
func library(t *testing.T, pool *sql.DB, music string) string {
	t.Helper()
	paths, err := songPathsUnder(pool, music)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range paths {
		rel, _ := filepath.Rel(music, p)
		if rel != "zz-probe.mp3" {
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestExcludedFilesAndFolders(t *testing.T) {
	files := []string{"a.mp3", "._a.mp3", ".b.mp3", ".trash/c.mp3", "samples/d.mp3", "x/samples/e.mp3", "x/f.mp3", "x/live/g.mp3", "y/live/h.mp3", "m/i.mp3", "m/n/j.mp3", "k-demo.mp3"}
	for name, c := range map[string]struct {
		rules Rules
		want  string
	}{
		"default": {Rules{}, "a.mp3 k-demo.mp3 samples/d.mp3 x/f.mp3 x/live/g.mp3 x/samples/e.mp3 y/live/h.mp3"},
		"hidden":  {Rules{Hidden: true}, ".b.mp3 .trash/c.mp3 a.mp3 k-demo.mp3 samples/d.mp3 x/f.mp3 x/live/g.mp3 x/samples/e.mp3 y/live/h.mp3"},
		"exclude": {Rules{Exclude: []string{"samples", "x/live", "*-demo.*"}}, "a.mp3 x/f.mp3 y/live/h.mp3"},
		"path":    {Rules{Exclude: []string{"*/live", "samples/*"}}, "a.mp3 k-demo.mp3 x/f.mp3 x/samples/e.mp3"},
	} {
		for _, watch := range []bool{false, true} {
			pool, music := testPool(t), t.TempDir()
			var p Progress
			p.SetRules(c.rules)
			if watch {
				startWatcher(t, pool, t.TempDir(), &p, music)
			}
			put(t, filepath.Join(music, "m", ignoreMarker), nil)
			for _, f := range files {
				put(t, filepath.Join(music, f), taggedMP3(f, "A", "B", f))
			}
			if watch {
				waitFor(t, name+": the files", func() bool { return library(t, pool, music) == c.want })
				time.Sleep(5 * testDebounce)
			} else {
				mustScan(t, pool, &p, music)
			}
			if got := library(t, pool, music); got != c.want {
				t.Errorf("%s, watch=%v:\n got %s\nwant %s", name, watch, got, c.want)
			}
			if n := count(t, pool, "SELECT COUNT(*) FROM scan_failures"); n != 0 {
				t.Errorf("%s: %d failures recorded", name, n)
			}
		}
	}
}

// A music folder that is itself hidden or excluded was configured on purpose.
func TestConfiguredFolderIsNotExcluded(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	hidden := filepath.Join(music, ".music")
	put(t, filepath.Join(hidden, "a.mp3"), taggedMP3("a", "A", "B", "a"))
	put(t, filepath.Join(music, "b.mp3"), taggedMP3("b", "A", "B", "b"))
	var p Progress
	p.SetRules(Rules{Exclude: []string{".music"}})
	mustScan(t, pool, &p, music, hidden)
	if got := library(t, pool, music); got != ".music/a.mp3 b.mp3" {
		t.Fatal(got)
	}
}

// Marking a folder removes its songs, however many, and only those. Without the
// marker they are back.
func TestMarkerAddedAndRemoved(t *testing.T) {
	for _, watch := range []bool{false, true} {
		pool, music := testPool(t), t.TempDir()
		for _, f := range []string{"a.mp3", "x/b.mp3", "x/c.mp3", "x/y/d.mp3"} {
			put(t, filepath.Join(music, f), taggedMP3(f, "A", "B", f))
		}
		var p Progress
		mustScan(t, pool, &p, music)
		if watch {
			startWatcher(t, pool, t.TempDir(), &p, music)
		}
		notice := func(what, want string) {
			t.Helper()
			if !watch {
				mustScan(t, pool, &p, music)
			}
			waitFor(t, what, func() bool { return library(t, pool, music) == want })
		}
		marker := filepath.Join(music, "x", ignoreMarker)
		put(t, marker, nil)
		notice("the marker", "a.mp3")
		if len(p.BlockedRemovals()) != 0 {
			t.Errorf("watch=%v: removal blocked", watch)
		}
		if watch {
			put(t, filepath.Join(music, "x/new.mp3"), taggedMP3("new", "A", "B", "new"))
			time.Sleep(5 * testDebounce)
			if got := library(t, pool, music); got != "a.mp3" {
				t.Errorf("a file added below the marker is listed: %s", got)
			}
			if err := os.Remove(filepath.Join(music, "x/new.mp3")); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		notice("the marker to go", "a.mp3 x/b.mp3 x/c.mp3 x/y/d.mp3")
	}
}

// mp4With is an MP4 with one track per handler. A codec may carry its sample
// count ("jpeg") or object type.
func mp4With(tracks ...[]byte) []byte {
	return bytes.Join([][]byte{mp4Box("ftyp", []byte("M4A \x00\x00\x00\x00")), mp4Box("moov", bytes.Join(tracks, nil)), mp4Box("mdat", []byte("audio"))}, nil)
}

func mp4Box(kind string, body ...[]byte) []byte {
	b := bytes.Join(body, nil)
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(b))), kind...), b...)
}

func mp4Trak(id byte, handler, codec string, frames byte, extra ...[]byte) []byte {
	stsd := append([]byte{0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 16}, codec...)
	return mp4Box("trak",
		mp4Box("tkhd", []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, id, 0, 0, 0, 0, 0, 0, 0, 0}),
		bytes.Join(extra, nil),
		mp4Box("mdia", mp4Box("hdlr", []byte("\x00\x00\x00\x00\x00\x00\x00\x00"+handler)),
			mp4Box("minf", mp4Box("stbl", mp4Box("stsd", stsd), mp4Box("stsz", []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, frames})))))
}

func TestHasVideoTrack(t *testing.T) {
	audio := mp4Trak(1, "soun", "mp4a", 9)
	chapters := mp4Box("tref", mp4Box("chap", []byte{0, 0, 0, 2}))
	for name, c := range map[string]struct {
		data []byte
		want bool
	}{
		"audio":              {mp4With(audio), false},
		"film":               {mp4With(mp4Trak(1, "vide", "avc1", 9), mp4Trak(2, "soun", "mp4a", 9)), true},
		"film after audio":   {mp4With(audio, mp4Trak(2, "vide", "mp4v", 9)), true},
		"chapter images":     {mp4With(mp4Trak(1, "soun", "mp4a", 9, chapters), mp4Trak(2, "vide", "avc1", 9)), false},
		"jpeg images":        {mp4With(audio, mp4Trak(2, "vide", "jpeg", 9)), false},
		"jpeg as mp4v":       {mp4With(audio, mp4Trak(2, "vide", "mp4v....esds\x00\x00\x00\x00\x03\x80\x80\x80\x19\x00\x02\x00\x04\x11\x6c", 9)), false},
		"one picture":        {mp4With(audio, mp4Trak(2, "vide", "avc1", 1)), false},
		"chapter names":      {mp4With(audio, mp4Trak(2, "text", "text", 9)), false},
		"no header":          {[]byte("\x00\x00\x00\x08ftyp"), false},
		"size over the file": {[]byte("\x00\x00\x00\x08ftyp\x7f\xff\xff\xffmoov"), false},
	} {
		if got := hasVideoTrack(bytes.NewReader(c.data), int64(len(c.data))); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
		for n := range c.data { // cut anywhere: no panic
			cut := c.data[:n]
			if got := hasVideoTrack(bytes.NewReader(cut), int64(n)); got && !c.want {
				t.Errorf("%s cut at %d: video", name, n)
			}
		}
	}
}

// A video is recorded and not read again. One that is in the library already is
// removed (#281).
func TestVideosAreLeftOut(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	clip, song := filepath.Join(music, "clip.mp4"), filepath.Join(music, "song.m4a")
	put(t, clip, mp4With(mp4Trak(1, "soun", "mp4a", 9)))
	put(t, song, mp4With(mp4Trak(1, "soun", "mp4a", 9)))
	numbered(t, music, 3)
	var p Progress
	mustScan(t, pool, &p, music)
	if idAt(t, pool, clip) == "" {
		t.Fatal("audio in an .mp4 is not indexed")
	}
	// As if an earlier version had added the video.
	data := mp4With(mp4Trak(1, "vide", "avc1", 9), mp4Trak(2, "soun", "mp4a", 9))
	put(t, clip, data)
	mustExec(t, pool, "UPDATE songs SET mtime = 0, file_size = ? WHERE path = ?", len(data), clip)
	st := mustScan(t, pool, &p, music)
	if idAt(t, pool, clip) != "" || idAt(t, pool, song) == "" || st.Failed != 1 {
		t.Fatalf("library: %s; %+v", library(t, pool, music), st)
	}
	if r := failureRows(t, pool)[clip]; r != errVideo.Error() {
		t.Fatalf("reason %q", r)
	}
	if st := mustScan(t, pool, &p, music); st.Failed != 1 || st.Skipped != 4 {
		t.Fatalf("second scan: %+v", st)
	}
}

// Real files, as ffmpeg writes them.
func TestVideoTrackOfRealFiles(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(ffmpeg, append([]string{"-v", "error", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("ffmpeg: %v: %s", err, out)
		}
	}
	f := func(n string) string { return filepath.Join(dir, n) }
	run("-f", "lavfi", "-i", "sine=d=1", f("audio.m4a"))
	run("-f", "lavfi", "-i", "color=red:s=64x64", "-frames:v", "1", f("c.jpg"))
	run("-i", f("audio.m4a"), "-i", f("c.jpg"), "-map", "0", "-map", "1", "-c", "copy", "-disposition:v", "attached_pic", f("cover.m4a"))
	run("-f", "lavfi", "-i", "color=red:s=64x64:d=1:r=4", "-i", f("audio.m4a"), "-c:a", "copy", "-c:v", "mjpeg", f("images.mp4"))
	run("-f", "lavfi", "-i", "testsrc=d=1:s=64x64", "-i", f("audio.m4a"), "-c:a", "copy", "-c:v", "mpeg4", f("film.mp4"))
	run("-i", f("film.mp4"), "-c", "copy", "-movflags", "frag_keyframe+empty_moov", f("fragmented.mp4"))
	for name, want := range map[string]bool{"audio.m4a": false, "cover.m4a": false, "images.mp4": false, "film.mp4": true, "fragmented.mp4": true} {
		st, err := os.Stat(f(name))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := isVideo(f(name), st.Size()); got != want || err != nil {
			t.Errorf("%s: %v %v, want %v", name, got, err, want)
		}
	}
}
