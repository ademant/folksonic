package server

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// cacheServer serves transcodes of files with a stand-in for ffmpeg. It logs each
// start, writes "start", waits for the file go beside it, and writes "end"; with a
// file fail it exits with an error instead.
type cacheServer struct {
	t    *testing.T
	s    *State
	dir  string // of the stand-in
	srv  *httptest.Server
	spec transcodeSpec
}

func newCacheServer(t *testing.T, slots int, maxBytes int64) *cacheServer {
	t.Helper()
	c := &cacheServer{t: t, s: &State{transcodeSem: make(chan struct{}, slots)}, dir: t.TempDir(),
		spec: transcodeSpec{Format: "opus", Kbps: 64, ContentType: "audio/ogg"}}
	script := "#!/bin/sh\ncd " + c.dir + "\necho x >> starts\nprintf start\n" +
		"while [ ! -e go ]; do sleep 0.01; done\n[ -e fail ] && exit 1\nprintf end\n"
	if err := os.WriteFile(filepath.Join(c.dir, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	if c.s.transcodes, err = newTranscodeCache(t.Context(), filepath.Join(t.TempDir(), "cache"), maxBytes, c.s.transcodeSem); err != nil {
		t.Fatal(err)
	}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, err := os.Open(filepath.Join(c.dir, r.URL.Path))
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		c.s.serveWithFFmpeg(w, r, f, r.URL.Path, c.spec, "", filepath.Join(c.dir, "ffmpeg"))
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *cacheServer) put(name, data string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, name), []byte(data), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cacheServer) starts() int {
	b, _ := os.ReadFile(filepath.Join(c.dir, "starts"))
	return bytes.Count(b, []byte("x"))
}

// open requests a song and reads the first bytes, if it gets any.
func (c *cacheServer) open(song, rng string) *http.Response {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), http.MethodGet, c.srv.URL+"/"+song, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	res, err := c.srv.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { res.Body.Close() })
	return res
}

func (c *cacheServer) read(res *http.Response) string {
	c.t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return string(b) + " aborted"
	}
	return string(b)
}

// files lists the cache directory.
func (c *cacheServer) files() []string {
	entries, err := os.ReadDir(c.s.transcodes.dir)
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func (c *cacheServer) eventually(what string, ok func() bool) {
	c.t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.t.Fatalf("timed out waiting for %s; files %v", what, c.files())
}

// idle waits until no job runs.
func (c *cacheServer) idle() {
	c.t.Helper()
	c.eventually("the jobs to end", func() bool {
		c.s.transcodes.mu.Lock()
		defer c.s.transcodes.mu.Unlock()
		return len(c.s.transcodes.jobs) == 0 && len(c.s.transcodeSem) == 0
	})
}

func TestTranscodeIsServedFromTheCache(t *testing.T) {
	c := newCacheServer(t, 1, 1<<20)
	c.put("a", "audio")
	c.put("go", "")
	if got := c.read(c.open("a", "")); got != "startend" {
		t.Fatalf("first: %q", got)
	}
	c.idle()
	res := c.open("a", "bytes=5-")
	if got := c.read(res); got != "end" || res.StatusCode != http.StatusPartialContent || res.Header.Get("Content-Type") != "audio/ogg" {
		t.Errorf("range: %d %q", res.StatusCode, got)
	}
	if res = c.open("a", ""); res.ContentLength != 8 || c.read(res) != "startend" {
		t.Errorf("length %d", res.ContentLength)
	}
	if n := c.starts(); n != 1 {
		t.Errorf("ffmpeg ran %d times", n)
	}
	// Another bitrate and a changed file are other transcodes.
	c.spec.Kbps = 96
	c.read(c.open("a", ""))
	c.put("a", "other audio")
	c.read(c.open("a", ""))
	if n := c.starts(); n != 3 {
		t.Errorf("ffmpeg ran %d times, want 3", n)
	}
	// One with an offset is made for the request only.
	c.idle()
	before := c.files()
	c.spec.Offset = 3
	if got := c.read(c.open("a", "")); got != "startend" || !slices.Equal(c.files(), before) {
		t.Errorf("with an offset: %q, files %v", got, c.files())
	}
}

// Requests for one transcode share its ffmpeg and its slot, and it goes on when
// they leave.
func TestRunningTranscodeIsShared(t *testing.T) {
	c := newCacheServer(t, 1, 1<<20)
	c.put("a", "audio")
	first, second := c.open("a", ""), c.open("a", "")
	for _, res := range []*http.Response{first, second} {
		b := make([]byte, 5)
		if _, err := io.ReadFull(res.Body, b); err != nil || string(b) != "start" || res.ContentLength >= 0 {
			t.Fatalf("%q %v, length %d", b, err, res.ContentLength)
		}
	}
	first.Body.Close()
	c.put("go", "")
	if got := c.read(second); got != "end" {
		t.Errorf("second: %q", got)
	}
	c.idle()
	if c.read(c.open("a", "")) != "startend" || c.starts() != 1 {
		t.Errorf("ffmpeg ran %d times", c.starts())
	}
}

func TestAbandonedTranscode(t *testing.T) {
	c := newCacheServer(t, 1, 1<<20)
	c.put("a", "audio")
	c.put("b", "audio")
	res := c.open("a", "")
	// The slot belongs to somebody who listens.
	if busy := c.open("b", ""); busy.StatusCode != http.StatusServiceUnavailable || busy.Header.Get("Retry-After") == "" {
		t.Errorf("no slot: %d", busy.StatusCode)
	}
	// Alone it would run on, but it gives way to another.
	res.Body.Close()
	c.eventually("the reader to leave", func() bool {
		c.s.transcodes.mu.Lock()
		defer c.s.transcodes.mu.Unlock()
		for _, j := range c.s.transcodes.jobs {
			return j.readers == 0
		}
		return false
	})
	b := c.open("b", "")
	c.put("go", "")
	if got := c.read(b); got != "startend" {
		t.Errorf("the other: %d %q", b.StatusCode, got)
	}
	c.idle()
	if files := c.files(); len(files) != 1 {
		t.Errorf("the ended transcode left something: %v", files)
	}
	// An abandoned one that nobody disturbs is complete in the end.
	os.Remove(filepath.Join(c.dir, "go"))
	c.open("a", "").Body.Close()
	c.put("go", "")
	c.idle()
	if files := c.files(); len(files) != 2 {
		t.Errorf("not completed: %v", files)
	}
}

func TestFailedTranscodeIsNotCached(t *testing.T) {
	c := newCacheServer(t, 2, 1<<20)
	c.put("a", "audio")
	first, second := c.open("a", ""), c.open("a", "")
	c.put("fail", "")
	c.put("go", "")
	for _, res := range []*http.Response{first, second} {
		if got := c.read(res); got != "start aborted" {
			t.Errorf("a failed transcode looks complete: %q", got)
		}
	}
	c.idle()
	if files := c.files(); len(files) != 0 {
		t.Errorf("left: %v", files)
	}
	// Without any output the answer is an error.
	if err := os.WriteFile(filepath.Join(c.dir, "ffmpeg"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := c.read(c.open("a", "")); !strings.Contains(got, `"status":"failed"`) {
		t.Errorf("no output: %q", got)
	}
	c.idle()
}

// A file that is rewritten while it is read is not kept.
func TestChangedSourceIsNotCached(t *testing.T) {
	c := newCacheServer(t, 1, 1<<20)
	c.put("a", "audio")
	res := c.open("a", "")
	c.put("a", "longer audio")
	c.put("go", "")
	c.read(res)
	c.idle()
	if files := c.files(); len(files) != 0 {
		t.Errorf("kept: %v", files)
	}
}

// Over the limit the file not used for longest goes, one being sent stays, and
// files that are not the cache's are not touched.
func TestTranscodeCacheLimit(t *testing.T) {
	c := newCacheServer(t, 1, 17) // two transcodes of 8 bytes
	c.put("go", "")
	byOther := filepath.Join(c.s.transcodes.dir, "notes.txt")
	if err := os.WriteFile(byOther, bytes.Repeat([]byte("n"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
	get := func(song string) {
		t.Helper()
		c.put(song, song)
		if got := c.read(c.open(song, "")); got != "startend" {
			t.Fatalf("%s: %q", song, got)
		}
		c.idle()
		time.Sleep(15 * time.Millisecond) // distinct times of use
	}
	for _, song := range []string{"a", "b"} {
		get(song)
	}
	c.read(c.open("a", "")) // used again, so b is the oldest
	time.Sleep(15 * time.Millisecond)
	get("c")
	n := c.starts()
	c.read(c.open("a", ""))
	if c.starts() != n {
		t.Error("the file used last was removed")
	}
	c.read(c.open("b", ""))
	if c.starts() != n+1 {
		t.Error("the oldest file is still there")
	}
	c.idle()
	tc := c.s.transcodes
	tc.mu.Lock()
	tc.maxBytes = 0
	all := c.files() // notes.txt comes first
	tc.serving[all[len(all)-1]] = 1
	tc.evict()
	tc.mu.Unlock()
	if files := c.files(); len(files) != 2 || !slices.Contains(files, "notes.txt") {
		t.Errorf("want the one being sent and the foreign file: %v", files)
	}
}

// What a stopped server left is removed at the start.
func TestTranscodeCacheRemovesParts(t *testing.T) {
	dir := t.TempDir()
	keep := "tc-" + strings.Repeat("a", 32) + ".ogg"
	for _, n := range []string{"tc-part-123", keep, "tc-part-mine.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, err := newTranscodeCache(t.Context(), dir, 100, make(chan struct{}, 1))
	if err != nil {
		t.Fatal(err)
	}
	if got := (&cacheServer{t: t, s: &State{transcodes: c}}).files(); !slices.Equal(got, []string{keep, "tc-part-mine.txt"}) {
		t.Errorf("%v", got)
	}
}

// With the real ffmpeg, the cached file is what a live transcode sends.
func TestCachedTranscodePlays(t *testing.T) {
	ff, f := makeAudio(t, "in.flac", "sine=d=2")
	s := &State{transcodeSem: make(chan struct{}, 1)}
	var err error
	if s.transcodes, err = newTranscodeCache(t.Context(), t.TempDir(), 1<<20, s.transcodeSem); err != nil {
		t.Fatal(err)
	}
	for _, format := range both {
		spec := transcodeSpec{Format: format, Kbps: 64, ContentType: transcodeContentType(format)}
		var bodies [][]byte
		for range 2 {
			rec := httptest.NewRecorder()
			s.serveWithFFmpeg(rec, httptest.NewRequest(http.MethodGet, "/", nil), f, "so-1", spec, "", ff)
			bodies = append(bodies, rec.Body.Bytes())
		}
		if !bytes.Equal(bodies[0], bodies[1]) || !strings.Contains(ffmpegInfo(t, ff, bodies[1]), "Audio: "+format) {
			t.Errorf("%s: %d and %d bytes", format, len(bodies[0]), len(bodies[1]))
		}
	}
}
