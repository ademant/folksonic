package scanner

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// Removing a song deletes its stars, playlist entries and analysis, and only a
// backup brings those back. Two rules keep a file that is merely away for a
// while from costing them:
//
//   - A removal that would take a large part of a music folder is refused until
//     a librarian confirms it (#270). An unmounted disk leaves an empty,
//     readable mount point, which looks like a folder whose files were deleted.
//   - The watcher waits before it removes a song, and looks again (#260).
//     Programs that save by moving the old file away and writing a new one
//     cause a removal event for a file that is back a moment later.

const (
	// massRemovalMin is the number of missing songs below which a removal is
	// never refused for its share alone, so small folders can be cleaned up.
	massRemovalMin = 20
	// massRemovalPercent is the share of a folder's songs above which their
	// removal needs a confirmation.
	massRemovalPercent = 50
)

// massRemoval reports whether removing missing of a folder's known songs needs
// a confirmation: none of them is left, or more than the allowed share is gone.
func massRemoval(known, missing int) bool {
	if missing == 0 {
		return false
	}
	return missing >= known || missing >= massRemovalMin && missing*100 > known*massRemovalPercent
}

// BlockedRemoval is a music folder whose missing songs were kept because too
// many were missing at once.
type BlockedRemoval struct {
	Folder  string `json:"folder"`
	Missing int    `json:"missing"`
	Known   int    `json:"known"`
}

// removalGuard is the part of Progress that tracks refused removals.
type removalGuard struct {
	mu        sync.Mutex
	confirmed bool
	blocked   []BlockedRemoval
}

// ConfirmRemovals lets the next scan remove missing songs however many there
// are. It counts for one scan; the one after it is protected again.
func (p *Progress) ConfirmRemovals() {
	p.removals.mu.Lock()
	defer p.removals.mu.Unlock()
	p.removals.confirmed = true
}

// takeConfirmation reports whether removals were confirmed, and uses it up.
func (p *Progress) takeConfirmation() bool {
	p.removals.mu.Lock()
	defer p.removals.mu.Unlock()
	c := p.removals.confirmed
	p.removals.confirmed = false
	return c
}

// BlockedRemovals lists the folders whose missing songs were kept by the last
// scan, or by the watcher since then.
func (p *Progress) BlockedRemovals() []BlockedRemoval {
	p.removals.mu.Lock()
	defer p.removals.mu.Unlock()
	return append([]BlockedRemoval{}, p.removals.blocked...)
}

// setBlocked replaces the list after a scan.
func (p *Progress) setBlocked(list []BlockedRemoval) {
	p.removals.mu.Lock()
	defer p.removals.mu.Unlock()
	p.removals.blocked = list
}

// addBlocked records what the watcher refused, replacing the folder's entry.
func (p *Progress) addBlocked(b BlockedRemoval) {
	p.removals.mu.Lock()
	defer p.removals.mu.Unlock()
	for i := range p.removals.blocked {
		if p.removals.blocked[i].Folder == b.Folder {
			p.removals.blocked[i] = b
			return
		}
	}
	p.removals.blocked = append(p.removals.blocked, b)
}

func logBlocked(b BlockedRemoval) {
	logging.Errorf("%s: %d of %d songs are missing; they are kept, since the folder may not be mounted. "+
		"If the files were deleted on purpose, confirm it on the library page or start once with --confirm-removals",
		b.Folder, b.Missing, b.Known)
}

// fileGone reports whether nothing is at path. Any other error, such as a
// permission or I/O error, does not count: the file may still be there.
func fileGone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// underAny reports whether path is one of dirs or lies below one.
func underAny(dirs []string, path string) bool {
	for _, d := range dirs {
		if within(filepath.Clean(d), path) {
			return true
		}
	}
	return false
}

// nestedIn returns the dirs that lie below root, root itself excluded.
func nestedIn(root string, dirs []string) []string {
	root = filepath.Clean(root)
	var out []string
	for _, d := range dirs {
		if d = filepath.Clean(d); d != root && within(root, d) {
			out = append(out, d)
		}
	}
	return out
}

// planPrune decides per root which songs a scan removes. roots were read
// completely, unread were not. A root with too many missing songs is blocked
// unless confirmed. Songs in an unread or blocked folder are also kept when
// that folder lies inside another, healthy root.
//
// A song whose file is still there but was left out by the walk, such as a link
// that leads outside, is no sign of a missing disk: it is removed and does not
// count. One whose file cannot be looked at is kept.
func planPrune(pool *sql.DB, roots, unread []string, seen map[string]bool, confirmed bool) (gone, pruned []string, blocked []BlockedRemoval, err error) {
	missing := make(map[string][]string, len(roots))
	leftOut := make(map[string][]string, len(roots))
	keep := append([]string{}, unread...)
	for _, root := range roots {
		paths, err := songPathsUnder(pool, root)
		if err != nil {
			return nil, nil, nil, err
		}
		// Songs in an unread folder below this root say nothing about it.
		skip := nestedIn(root, unread)
		known := 0
		for _, p := range paths {
			if underAny(skip, p) {
				continue
			}
			if !seen[p] {
				if _, err := os.Stat(p); err == nil {
					leftOut[root] = append(leftOut[root], p)
					continue
				}
				if fileGone(p) {
					missing[root] = append(missing[root], p)
				}
			}
			known++
		}
		if n := len(missing[root]); !confirmed && massRemoval(known, n) {
			blocked = append(blocked, BlockedRemoval{Folder: root, Missing: n, Known: known})
			keep = append(keep, root)
			continue
		}
		pruned = append(pruned, root)
	}
	done := map[string]bool{}
	for _, root := range pruned {
		skip := nestedIn(root, keep)
		for _, p := range append(missing[root], leftOut[root]...) {
			if !done[p] && !underAny(skip, p) {
				done[p] = true
				gone = append(gone, p)
			}
		}
	}
	return gone, pruned, blocked, nil
}

// removeGrace is how long the watcher waits after the last removal event
// before it looks whether the files are really gone.
const removeGrace = 10 * time.Second

// removalQueue collects removed paths and hands them over together once no
// further removal arrived for the grace period, at the latest after six of
// them. Handling them together lets a deleted tree be judged as a whole.
type removalQueue struct {
	mu      sync.Mutex
	grace   time.Duration
	pending map[string]struct{}
	first   time.Time
	timer   *time.Timer
	run     func(paths []string)
}

func newRemovalQueue(grace time.Duration, run func(paths []string)) *removalQueue {
	return &removalQueue{grace: grace, pending: map[string]struct{}{}, run: run}
}

func (q *removalQueue) add(path string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	if len(q.pending) == 0 {
		q.first = now
	}
	q.pending[path] = struct{}{}
	wait := min(q.grace, max(0, q.first.Add(6*q.grace).Sub(now)))
	if q.timer != nil {
		q.timer.Stop()
	}
	q.timer = time.AfterFunc(wait, q.fire)
}

// cancel forgets a path that is back. The files below a directory are looked
// at one by one when the queue runs, so directories are not cancelled.
func (q *removalQueue) cancel(path string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.pending, path)
}

// paths lists what is waiting.
func (q *removalQueue) paths() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, 0, len(q.pending))
	for p := range q.pending {
		out = append(out, p)
	}
	return out
}

func (q *removalQueue) stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.timer != nil {
		q.timer.Stop()
	}
	clear(q.pending)
}

func (q *removalQueue) fire() {
	q.mu.Lock()
	paths := make([]string, 0, len(q.pending))
	for p := range q.pending {
		paths = append(paths, p)
	}
	clear(q.pending)
	q.mu.Unlock()
	if len(paths) > 0 {
		q.run(paths)
	}
}
