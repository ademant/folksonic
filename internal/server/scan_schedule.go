package server

import (
	"context"
	mrand "math/rand/v2"
	"time"

	"github.com/tsirysndr/tinysonic/internal/logging"
	"github.com/tsirysndr/tinysonic/internal/scanner"
)

// scheduleScans starts a scan whenever interval has passed since the last one
// ended, however that was started (#275). A short random delay keeps several
// servers from reading a shared drive at the same moment. While a scan or an
// analysis job runs it tries again after retry. It returns when ctx is done.
func (s *State) scheduleScans(ctx context.Context, interval, retry time.Duration) {
	logging.Infof("scan: every %s after the last one (scan_interval)", interval)
	started := time.Now()
	for ctx.Err() == nil {
		last := s.Progress.LastEnd()
		if last.IsZero() {
			last = started
		}
		wait := time.Until(last.Add(interval)) + mrand.N(min(interval/10, time.Minute)+1)
		if !sleep(ctx, wait) {
			return
		}
		if s.Progress.LastEnd().After(last) {
			continue // another scan ended meanwhile
		}
		if !s.beginScan() {
			if !sleep(ctx, retry) {
				return
			}
			continue
		}
		if _, err := scanner.Scan(s.Pool, s.MusicDirs, s.CoversDir, s.SongTags, s.Progress); err != nil {
			logging.Errorf("scan: %v", err)
		}
	}
}

// beginScan claims the scan slot unless a scan or an analysis job is running.
func (s *State) beginScan() bool {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	return !s.jobs.active && s.Progress != nil && s.Progress.Begin()
}

// sleep waits for d and reports false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(max(0, d))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
