package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsirysndr/tinysonic/internal/scanner"
)

// A file that no watcher reported is found after the interval. Nothing starts
// beside another scan or an analysis job (#275).
func TestScheduledScan(t *testing.T) {
	s := newTestState(t)
	music := t.TempDir()
	s.MusicDirs, s.CoversDir, s.Progress = []string{music}, t.TempDir(), &scanner.Progress{}
	if err := os.WriteFile(filepath.Join(music, "a.mp3"), []byte("ID3\x04\x00\x00\x00\x00\x00\x00x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	setBusy := func(v bool) { s.jobs.mu.Lock(); s.jobs.active = v; s.jobs.mu.Unlock() }
	setBusy(true)
	go func() { s.scheduleScans(ctx, 50*time.Millisecond, 10*time.Millisecond); close(done) }()
	time.Sleep(250 * time.Millisecond)
	if !s.Progress.LastEnd().IsZero() {
		t.Fatal("scanned beside an analysis job")
	}
	if !s.Progress.Begin() {
		t.Fatal("the scan slot is taken")
	}
	setBusy(false)
	time.Sleep(150 * time.Millisecond)
	if !s.Progress.LastEnd().IsZero() {
		t.Fatal("scanned beside another scan")
	}
	// The other scan ends, and with it the interval starts again.
	if _, err := scanner.Scan(s.Pool, nil, s.CoversDir, nil, s.Progress); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var n int
		if err := s.Pool.QueryRow("SELECT COUNT(*) FROM songs").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the file was not found")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("does not stop with the server")
	}
}
