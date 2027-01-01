package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tsirysndr/tinysonic/internal/bpm"
	"github.com/tsirysndr/tinysonic/internal/logging"
)

// The transcode cache (#268) keeps complete transcodes as files, so that a repeat
// play starts at once, can seek and runs no ffmpeg.
//
// A transcode is written by a job of its own, not by the request that started it.
// Requests read the file while it grows, so several for the same transcode share
// one ffmpeg, and the job goes on when the client leaves. A job nobody reads gives
// way as soon as another transcode needs its slot.

// transcodeCache is the cache directory and the jobs writing to it.
type transcodeCache struct {
	ctx      context.Context // ends the jobs
	dir      string
	maxBytes int64
	slots    chan struct{}

	mu      sync.Mutex
	jobs    map[string]*transcodeJob // running, by file name
	serving map[string]int           // files being sent
}

var (
	cachedTranscode = regexp.MustCompile(`^tc-[0-9a-f]{32}\.(ogg|mp3)$`)
	partTranscode   = regexp.MustCompile(`^tc-part-[0-9]+$`)
)

// newTranscodeCache opens the cache at dir and removes what a stopped server left
// unfinished.
func newTranscodeCache(ctx context.Context, dir string, maxBytes int64, slots chan struct{}) (*transcodeCache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if partTranscode.MatchString(e.Name()) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	c := &transcodeCache{ctx: ctx, dir: dir, maxBytes: maxBytes, slots: slots,
		jobs: map[string]*transcodeJob{}, serving: map[string]int{}}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evict()
	return c, nil
}

// transcodeName is the file for a transcode of song id as its file is now. The
// ffmpeg arguments are part of it, so a changed command makes new files.
func transcodeName(id string, st os.FileInfo, spec transcodeSpec) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s", id, st.Size(), st.ModTime().UnixNano(), strings.Join(ffmpegArgs(spec), "\x00"))))
	ext := ".mp3"
	if spec.Format == "opus" {
		ext = ".ogg"
	}
	return "tc-" + hex.EncodeToString(sum[:16]) + ext
}

// transcodeJob is one running ffmpeg and the file it writes.
type transcodeJob struct {
	path    string // temporary until the job ends well
	cancel  context.CancelFunc
	started time.Time
	readers int           // guarded by the cache's mu
	ended   chan struct{} // closed when the slot is free again

	mu      sync.Mutex
	size    int64
	done    bool
	err     error
	changed chan struct{} // closed and replaced at each change
}

// wait returns the state once there is more than have bytes, or the job is done.
func (j *transcodeJob) wait(ctx context.Context, have int64) (size int64, done bool, err error) {
	for {
		j.mu.Lock()
		size, done, err = j.size, j.done, j.err
		changed := j.changed
		j.mu.Unlock()
		if size > have || done {
			return size, done, err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return size, false, ctx.Err()
		}
	}
}

func (j *transcodeJob) update(fn func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	fn()
	close(j.changed)
	j.changed = make(chan struct{})
}

// errTranscodeBusy: every slot is taken by a transcode that somebody hears.
var errTranscodeBusy = errors.New("too many transcodes are running")

// takeSlot takes a transcode slot. When none is free, the oldest job without a
// reader is ended for it.
func (s *State) takeSlot() error {
	select {
	case s.transcodeSem <- struct{}{}:
		return nil
	default:
	}
	c := s.transcodes
	if c == nil {
		return errTranscodeBusy
	}
	c.mu.Lock()
	var idle *transcodeJob
	for _, j := range c.jobs {
		if j.readers == 0 && (idle == nil || j.started.Before(idle.started)) {
			idle = j
		}
	}
	if idle != nil {
		idle.readers = -1 // no request may join it any more
		idle.cancel()
	}
	c.mu.Unlock()
	if idle == nil {
		return errTranscodeBusy
	}
	select {
	case <-idle.ended:
	case <-time.After(5 * time.Second):
	}
	select {
	case s.transcodeSem <- struct{}{}:
		return nil
	default:
		return errTranscodeBusy
	}
}

// serveCached serves a transcode through the cache. It reports false when the
// cache cannot be used, and the caller transcodes without it.
func (s *State) serveCached(w http.ResponseWriter, r *http.Request, f *os.File, id string, spec transcodeSpec, ffmpeg string) bool {
	c := s.transcodes
	st, err := f.Stat()
	if err != nil {
		return false
	}
	name := transcodeName(id, st, spec)
	for range 2 {
		if c.serveFile(w, r, name, spec.ContentType) {
			return true
		}
		if j := c.join(name); j != nil {
			defer c.leave(j)
			// It may end just now; then its file is there.
			return s.serveJob(w, r, j, spec) || c.serveFile(w, r, name, spec.ContentType)
		}
		if err := s.takeSlot(); err != nil {
			w.Header().Set("Retry-After", "5")
			writeErrorStatus(w, http.StatusServiceUnavailable, 0, "Too many transcodes are running; try again shortly")
			return true
		}
		if err := c.start(name, f, st, spec, ffmpeg); err != nil {
			<-s.transcodeSem
			if errors.Is(err, errTranscodeStarted) {
				continue // another request was first
			}
			logging.Warnf("transcode cache: %v", err)
			return false
		}
	}
	// Started and already ended or given up: serve it if it is there.
	return c.serveFile(w, r, name, spec.ContentType)
}

// serveFile sends a finished transcode with its length and byte ranges.
func (c *transcodeCache) serveFile(w http.ResponseWriter, r *http.Request, name, contentType string) bool {
	path := filepath.Join(c.dir, name)
	c.mu.Lock()
	f, err := os.Open(path)
	if err == nil {
		c.serving[name]++
		now := time.Now() // the time of the last use, for evict
		_ = os.Chtimes(path, now, now)
	}
	c.mu.Unlock()
	if err != nil {
		return false
	}
	defer func() {
		f.Close()
		c.mu.Lock()
		if c.serving[name]--; c.serving[name] == 0 {
			delete(c.serving, name)
		}
		c.mu.Unlock()
	}()
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", `"`+name+`"`)
	http.ServeContent(idleWriter{ResponseWriter: w, rc: http.NewResponseController(w)}, r, "", time.Time{}, f)
	return true
}

// join adds a reader to the running job for name.
func (c *transcodeCache) join(name string) *transcodeJob {
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.jobs[name]
	if j == nil || j.readers < 0 {
		return nil
	}
	j.readers++
	return j
}

func (c *transcodeCache) leave(j *transcodeJob) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if j.readers > 0 {
		j.readers--
	}
}

var errTranscodeStarted = errors.New("the transcode is running already")

// start runs ffmpeg for name in the background. The caller holds a slot, which the
// job gives back.
func (c *transcodeCache) start(name string, f *os.File, st os.FileInfo, spec transcodeSpec, ffmpeg string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jobs[name] != nil {
		return errTranscodeStarted
	}
	if _, err := os.Stat(filepath.Join(c.dir, name)); err == nil {
		return errTranscodeStarted
	}
	out, err := os.CreateTemp(c.dir, "tc-part-")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(c.ctx)
	cmd := exec.CommandContext(ctx, ffmpeg, ffmpegArgs(spec)...)
	cmd.ExtraFiles = []*os.File{f}
	stderr := &errorText{}
	cmd.Stderr = stderr
	pipe, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		out.Close()
		os.Remove(out.Name())
		return err
	}
	bpm.LowerPriority(cmd.Process.Pid)
	j := &transcodeJob{path: out.Name(), cancel: cancel, started: time.Now(), ended: make(chan struct{}), changed: make(chan struct{})}
	c.jobs[name] = j
	source := f.Name()
	go func() {
		defer close(j.ended)
		defer func() { <-c.slots }()
		defer cancel()
		err := j.copy(out, pipe)
		if err != nil {
			cancel() // the output cannot be written, so ffmpeg need not go on
		}
		if werr := cmd.Wait(); werr != nil && err == nil {
			err = fmt.Errorf("%w: %s", werr, stderr)
		}
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err == nil && j.size == 0 {
			err = fmt.Errorf("no output: %s", stderr)
		}
		switch {
		case ctx.Err() != nil && err != nil:
			logging.Debugf("transcode of %s ended early", name)
		case err != nil:
			logging.Errorf("transcode: %v", err)
		}
		c.finish(name, j, err, source, st)
	}()
	return nil
}

// copy writes the output to the file and tells the readers.
func (j *transcodeJob) copy(out *os.File, in io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return fmt.Errorf("writing to the cache: %w", werr)
			}
			j.update(func() { j.size += int64(n) })
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// finish keeps a complete transcode and removes any other. One of a file that was
// rewritten meanwhile may hold parts of both, and is not kept either.
func (c *transcodeCache) finish(name string, j *transcodeJob, err error, source string, st os.FileInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.jobs, name)
	now, serr := os.Stat(source)
	if err == nil && serr == nil && now.Size() == st.Size() && now.ModTime().Equal(st.ModTime()) {
		if rerr := os.Rename(j.path, filepath.Join(c.dir, name)); rerr != nil {
			logging.Warnf("transcode cache: %v", rerr)
			os.Remove(j.path)
		}
		c.evict()
	} else {
		os.Remove(j.path) // readers that have it open read on
	}
	j.update(func() { j.done, j.err = true, err })
}

// evict removes the files not used for longest until the rest fits. Files being
// sent stay. The caller holds c.mu.
func (c *transcodeCache) evict() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		logging.Warnf("transcode cache: %v", err)
		return
	}
	var files []os.FileInfo
	var total int64
	for _, e := range entries {
		if !cachedTranscode.MatchString(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			files = append(files, info)
			total += info.Size()
		}
	}
	slices.SortFunc(files, func(a, b os.FileInfo) int {
		return cmp.Or(a.ModTime().Compare(b.ModTime()), strings.Compare(a.Name(), b.Name()))
	})
	for _, info := range files {
		if total <= c.maxBytes {
			return
		}
		if c.serving[info.Name()] > 0 {
			continue
		}
		if err := os.Remove(filepath.Join(c.dir, info.Name())); err != nil {
			logging.Warnf("transcode cache: %v", err)
			continue
		}
		total -= info.Size()
	}
}

// serveJob sends the output of a running job as it grows. Until it is complete
// there is no length and no range. Like serveTranscode it answers with an error
// when nothing came out. When the job fails later, the connection is aborted, so
// that the client does not take the part for the whole.
func (s *State) serveJob(w http.ResponseWriter, r *http.Request, j *transcodeJob, spec transcodeSpec) bool {
	ctx := r.Context()
	f, err := os.Open(j.path)
	if err != nil {
		// The job ended in this moment.
		if _, _, jerr := j.wait(ctx, 0); jerr != nil {
			writeError(w, 0, "transcoding failed")
			return true
		}
		return false
	}
	defer f.Close()
	size, done, err := j.wait(ctx, 0)
	if ctx.Err() != nil {
		return true
	}
	if size == 0 {
		writeError(w, 0, "transcoding failed")
		return true
	}
	w.Header().Set("Content-Type", spec.ContentType)
	out := idleWriter{ResponseWriter: w, rc: http.NewResponseController(w)}
	var sent int64
	for {
		n, cerr := io.Copy(out, io.NewSectionReader(f, sent, size-sent))
		sent += n
		if cerr != nil || ctx.Err() != nil {
			return true
		}
		if done && sent >= size {
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			return true
		}
		if !done {
			// What is there goes out now, not with the next bytes.
			_ = out.rc.Flush()
			size, done, err = j.wait(ctx, sent)
			if ctx.Err() != nil {
				return true
			}
		}
	}
}
