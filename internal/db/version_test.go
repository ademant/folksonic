package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTemp(t *testing.T) (string, func()) {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db"), func() {}
}

// A fresh database and one that was stamped before (an old fixture: the
// probe steps run again on the same schema) end at the same version (#115).
func TestFreshAndOldDatabasesReachTheSameVersion(t *testing.T) {
	path, _ := openTemp(t)
	d, err := Init(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	fresh, err := userVersion(d)
	if err != nil {
		t.Fatal(err)
	}
	want := schemaBaseline + len(migrations)
	if fresh != want {
		t.Fatalf("fresh database at version %d, want %d", fresh, want)
	}
	// Simulate a database from before the version existed.
	if _, err := d.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(d); err != nil {
		t.Fatalf("migrating an unstamped database: %v", err)
	}
	old, _ := userVersion(d)
	if old != fresh {
		t.Fatalf("old database at version %d, fresh at %d", old, fresh)
	}
}

// An old personal BPM gains a nullable spread, and a second run of the step
// leaves it alone (#226).
func TestUserBpmDeviationMigration(t *testing.T) {
	d, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`CREATE TABLE user_bpms (
		user_id INTEGER, song_id TEXT NOT NULL, bpm INTEGER NOT NULL,
		PRIMARY KEY (user_id, song_id)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("INSERT INTO user_bpms (user_id, song_id, bpm) VALUES (1, 'so-1', 124)"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateUserBpmDeviations(tx); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var bpm int
	var deviation sql.NullFloat64
	if err := d.QueryRow("SELECT bpm, deviation FROM user_bpms WHERE song_id = 'so-1'").Scan(&bpm, &deviation); err != nil {
		t.Fatal(err)
	}
	if bpm != 124 || deviation.Valid {
		t.Fatalf("old BPM after migration: bpm=%d deviation=%v", bpm, deviation)
	}
	if _, err := d.Exec("INSERT INTO user_bpms (user_id, song_id, bpm, deviation) VALUES (1, 'so-2', 124, 301)"); err == nil {
		t.Fatal("out-of-range deviation was accepted")
	}
}

// A step that fails midway leaves the previous version and none of its
// changes (#115).
func TestFailedMigrationLeavesPreviousVersion(t *testing.T) {
	path, _ := openTemp(t)
	d, err := Init(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// Start at the baseline, so the test steps are the next versions
	// whatever the real migrations are.
	if _, err := d.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBaseline)); err != nil {
		t.Fatal(err)
	}
	before := schemaBaseline
	steps := []migration{
		{name: "ok", up: func(tx *sql.Tx) error {
			_, err := tx.Exec("CREATE TABLE step_one (x INTEGER)")
			return err
		}},
		{name: "broken", up: func(tx *sql.Tx) error {
			if _, err := tx.Exec("CREATE TABLE step_two (x INTEGER)"); err != nil {
				return err
			}
			return errors.New("interrupted")
		}},
	}
	if err := applyMigrations(d, steps); err == nil {
		t.Fatal("a failing step did not return an error")
	}
	after, _ := userVersion(d)
	if after != before+1 {
		t.Fatalf("version %d after the first step, want %d", after, before+1)
	}
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name = 'step_two'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("the failed step left its table behind")
	}
}

// Two transactions that each read and then write run at the same time: both
// succeed, the second waiting for the first (#115).
func TestConcurrentReadThenWriteBothSucceed(t *testing.T) {
	path, _ := openTemp(t)
	d, err := Init(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec("CREATE TABLE tx_probe (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := d.BeginTx(context.Background(), nil)
			if err != nil {
				errs[i] = err
				return
			}
			defer func() { _ = tx.Rollback() }()
			var n int
			if err := tx.QueryRow("SELECT COUNT(*) FROM tx_probe").Scan(&n); err != nil {
				errs[i] = err
				return
			}
			time.Sleep(50 * time.Millisecond)
			if _, err := tx.Exec("INSERT INTO tx_probe (x) VALUES (?)", n); err != nil {
				errs[i] = err
				return
			}
			errs[i] = tx.Commit()
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("transaction %d: %v", i, err)
		}
	}
}

// The configured page cache is applied to pooled connections (#116).
func TestCacheSizeIsApplied(t *testing.T) {
	path, _ := openTemp(t)
	d, err := InitCache(path, 6)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	conn, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var v int
	if err := conn.QueryRowContext(context.Background(), "PRAGMA cache_size").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != -6*1024 {
		t.Fatalf("cache_size %d, want %d (6 MiB in KiB)", v, -6*1024)
	}
}

// An old personal BPM gains four nullable pattern columns, a second run of the
// step leaves them alone, and a stored pattern is checked by SQLite (#228).
func TestUserBpmPatternMigration(t *testing.T) {
	d, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`CREATE TABLE user_bpms (
		user_id INTEGER, song_id TEXT NOT NULL, bpm INTEGER NOT NULL, deviation REAL,
		PRIMARY KEY (user_id, song_id)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("INSERT INTO user_bpms (user_id, song_id, bpm, deviation) VALUES (1, 'so-1', 124, 3.5)"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateUserBpmPatterns(tx); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var bpm int
	var beats sql.NullInt64
	var tapped sql.NullString
	if err := d.QueryRow("SELECT bpm, beats_per_bar, tapped FROM user_bpms WHERE song_id = 'so-1'").Scan(&bpm, &beats, &tapped); err != nil {
		t.Fatal(err)
	}
	if bpm != 124 || beats.Valid || tapped.Valid {
		t.Fatalf("old BPM after migration: bpm=%d beats=%v tapped=%v", bpm, beats, tapped)
	}
	if _, err := d.Exec("INSERT INTO user_bpms (user_id, song_id, bpm, beats_per_bar) VALUES (1, 'so-2', 124, 13)"); err == nil {
		t.Fatal("out-of-range beats_per_bar was accepted")
	}
}

// A pattern stored before half-beat steps keeps its meaning: the new column is
// NULL, the step runs twice without harm, and the CHECK accepts only 1 or 2 (#230).
func TestUserBpmStepsMigration(t *testing.T) {
	d, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`CREATE TABLE user_bpms (
		user_id INTEGER, song_id TEXT NOT NULL, bpm INTEGER NOT NULL,
		beats_per_bar INTEGER, tapped TEXT, positions TEXT, position_deviations TEXT,
		PRIMARY KEY (user_id, song_id)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO user_bpms VALUES (1, 'so-1', 124, 3, '1,3', '0.62', '0.02')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateUserBpmSteps(tx); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var steps sql.NullInt64
	if err := d.QueryRow("SELECT steps_per_beat FROM user_bpms WHERE song_id = 'so-1'").Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if steps.Valid {
		t.Fatalf("old pattern got steps_per_beat=%d, want NULL", steps.Int64)
	}
	if _, err := d.Exec("INSERT INTO user_bpms (user_id, song_id, bpm, steps_per_beat) VALUES (1, 'so-2', 124, 3)"); err == nil {
		t.Fatal("steps_per_beat 3 was accepted")
	}
}
