package db

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// schemaBaseline is the user_version stamped once the probe-based steps in
// migrateLegacy have run. Databases below it run those steps, databases at or
// above it skip them.
const schemaBaseline = 1

// migration is one numbered schema step. It runs in one transaction with its
// user_version bump, so a failed step leaves the previous version and no partial
// change (#115). A step that cannot run inside a transaction must be idempotent
// and say so here.
type migration struct {
	name string
	up   func(tx *sql.Tx) error
}

// migrations are the numbered steps after the baseline, applied in order. Add
// new ones at the end; never change or reorder one that has shipped.
var migrations = []migration{
	{"song tempo in the change feed", migrateTempoChanges},
	{"play counts per user and song", migratePlayCounts},
	{"bookmarks per user and song", migrateBookmarks},
	{"play queue per user", migratePlayQueue},
	{"lyrics from tags", migrateLyrics},
	{"device authorization grant and tokens", migrateDeviceGrants},
	{"personal song ratings", migrateUserRatings},
	{"remote playback control", migrateRemotePlayback},
	{"device registry for remote control", migrateRelayDevices},
	{"analysis import grant on api keys", migrateAnalysisImportGrant},
	{"re-read Ogg durations", migrateOggDurations},
	{"session activity and labels", migrateSessionActivity},
	{"covering index for album figures", migrateAlbumStatsIndex},
	{"files the scanner could not read", migrateScanFailures},
	{"personal song BPM", migrateUserBpms},
	{"tap spread with personal song BPM", migrateUserBpmDeviations},
	{"tap pattern with personal song BPM", migrateUserBpmPatterns},
	{"half-beat steps in tap patterns", migrateUserBpmSteps},
	{"client-reported skips", migrateSkipEvents},
	{"play history per user", migratePlayHistory},
	{"re-read AIFF, WavPack, AAC and WMA durations", migrateMoreDurations},
	{"music hash and change time of files", migrateMusicHash},
	{"cover and lyrics files beside songs", migrateSidecars},
	{"look for videos among the songs", migrateVideos},
	{"several artists and genres per song, albums without the year", migrateAlbums},
	{"Latin spellings for the search", migrateSearchLatin},
	{"music folders with stable IDs", migrateMusicFolders},
	{"version of analysis results, gain from the measured loudness", migrateResultVersion},
	{"hidden copies of songs", migrateHiddenSongs},
	{"playlists filled by rules", migrateSmartPlaylists},
}

// migrateScanFailures adds the files the scanner could not index: no audio
// content, or a parser that failed on them (#219). The size and mtime say
// which version of the file failed, so a changed file is tried again.
func migrateScanFailures(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS scan_failures (
		path           TEXT PRIMARY KEY,
		file_size      INTEGER NOT NULL,
		file_mtime_ms  INTEGER NOT NULL,
		reason         TEXT NOT NULL,
		failed_at      TEXT NOT NULL
	)`)
	return err
}

// migrateBookmarks (version 4, #139) adds one bookmark per user and song. The
// table is created only when missing, so the step is idempotent.
func migrateBookmarks(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS bookmarks (
		user_id      INTEGER REFERENCES users(id) ON DELETE CASCADE,
		song_id      TEXT NOT NULL,
		position_ms  INTEGER NOT NULL,
		comment      TEXT NOT NULL DEFAULT '',
		created_ms   INTEGER NOT NULL,
		changed_ms   INTEGER NOT NULL,
		PRIMARY KEY (user_id, song_id)
	)`)
	return err
}

// migratePlayQueue (version 5, #138) adds the saved play queue per user: the
// state row and its songs in order. Both are created only when missing.
func migratePlayQueue(tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS play_queues (
			user_id        INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			current_song   TEXT NOT NULL DEFAULT '',
			current_index  INTEGER NOT NULL DEFAULT 0,
			position_ms    INTEGER NOT NULL DEFAULT 0,
			changed_ms     INTEGER NOT NULL,
			changed_by     TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS play_queue_items (
			user_id  INTEGER REFERENCES users(id) ON DELETE CASCADE,
			pos      INTEGER NOT NULL,
			song_id  TEXT NOT NULL,
			PRIMARY KEY (user_id, pos)
		)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// migratePlayCounts (version 3, #136) adds the per-user play counts written by
// scrobble and the short-lived keys that make a retried submission harmless.
// Both tables reference users and are created only when missing, so the step
// is idempotent.
func migratePlayCounts(tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS play_counts (
			user_id         INTEGER REFERENCES users(id) ON DELETE CASCADE,
			song_id         TEXT NOT NULL,
			play_count      INTEGER NOT NULL,
			last_played_ms  INTEGER NOT NULL,
			PRIMARY KEY (user_id, song_id)
		)`,
		`CREATE TABLE IF NOT EXISTS play_keys (
			user_id     INTEGER REFERENCES users(id) ON DELETE CASCADE,
			song_id     TEXT NOT NULL,
			played_ms   INTEGER NOT NULL,
			seen_ms     INTEGER NOT NULL,
			PRIMARY KEY (user_id, song_id, played_ms)
		)`,
		`CREATE INDEX IF NOT EXISTS play_keys_seen ON play_keys(seen_ms)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// migrateTempoChanges (version 2, #127) marks the songs that gain
// tinysonicTempo as changed, so clients that sync incrementally fetch them
// again. Albums and artists are unchanged.
func migrateTempoChanges(tx *sql.Tx) error {
	_, err := tx.Exec("UPDATE songs SET updated_ms = " + nowMsSQL + `
		WHERE bpm_confidence IS NOT NULL
		   OR id IN (SELECT song_id FROM song_values WHERE name IN ` + sqlNameList(SongObjectValues) + ")")
	return err
}

// userVersion reads PRAGMA user_version, which is 0 on a database that has not
// been stamped.
func userVersion(d *sql.DB) (int, error) {
	var v int
	err := d.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

// applyMigrations stamps the baseline when it is missing, then runs each step
// whose version is above the current one.
func applyMigrations(d *sql.DB, steps []migration) error {
	cur, err := userVersion(d)
	if err != nil {
		return err
	}
	if cur < schemaBaseline {
		if _, err := d.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBaseline)); err != nil {
			return fmt.Errorf("stamping schema baseline: %w", err)
		}
		cur = schemaBaseline
	}
	for i, m := range steps {
		want := schemaBaseline + i + 1
		if cur >= want {
			continue
		}
		if err := runMigration(d, m, want); err != nil {
			return fmt.Errorf("migration %d (%s): %w", want, m.name, err)
		}
		cur = want
	}
	return nil
}

// runMigration applies one step and its version bump in a single transaction.
func runMigration(d *sql.DB, m migration, version int) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := m.up(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateLyrics (version 6, #142) adds the lyrics of each song. Every mtime is
// reset to 0, so the next scan reads the tags again and fills the table; the
// audio itself is not reanalysed. The rows go with their song.
func migrateLyrics(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS song_lyrics (
		song_id  TEXT PRIMARY KEY REFERENCES songs(id) ON DELETE CASCADE,
		text     TEXT NOT NULL
	)`); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE songs SET mtime = 0")
	return err
}

// migrateDeviceGrants (version 7, #93) adds the device authorization grant: the
// pending device codes, the grants an approved code creates, the refresh tokens
// already rotated away (kept to recognise a reuse) and the access tokens. Each
// table is created only when missing.
func migrateDeviceGrants(tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS oauth_device_codes (
			device_hash   TEXT PRIMARY KEY,
			user_code     TEXT NOT NULL UNIQUE,
			label         TEXT NOT NULL DEFAULT '',
			user_id       INTEGER REFERENCES users(id) ON DELETE CASCADE,
			expires_ms    INTEGER NOT NULL,
			interval_ms   INTEGER NOT NULL,
			last_poll_ms  INTEGER NOT NULL DEFAULT 0,
			created_ms    INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS oauth_grants (
			id            INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			label         TEXT NOT NULL DEFAULT '',
			jkt           TEXT NOT NULL,
			refresh_hash  TEXT NOT NULL UNIQUE,
			created_ms    INTEGER NOT NULL,
			last_used_ms  INTEGER NOT NULL,
			revoked_ms    INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS oauth_refresh_used (
			refresh_hash  TEXT PRIMARY KEY,
			grant_id      INTEGER NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
			used_ms       INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS oauth_refresh_used_age ON oauth_refresh_used(used_ms)`,
		`CREATE TABLE IF NOT EXISTS oauth_access_tokens (
			token_hash    TEXT PRIMARY KEY,
			grant_id      INTEGER NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
			expires_ms    INTEGER NOT NULL
		)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// migrateUserRatings (version 8, #140) adds the personal star rating of a song,
// 1 to 5 per user. It is not the dancing shoes value, which stays on
// DanceBrainz. The table is created only when missing, so the step is idempotent.
func migrateUserRatings(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS user_ratings (
		user_id   INTEGER REFERENCES users(id) ON DELETE CASCADE,
		song_id   TEXT NOT NULL,
		rating    INTEGER NOT NULL CHECK (rating BETWEEN 1 AND 5),
		PRIMARY KEY (user_id, song_id)
	)`)
	return err
}

// migrateRemotePlayback (version 9, #157) adds the state of each player and the
// commands controllers send to it. Players are per user. A command has a global
// sequence number, which players use to acknowledge what they applied. Both
// tables are created only when missing, so the step is idempotent.
func migrateRemotePlayback(tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS remote_players (
			user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			player_id    TEXT NOT NULL,
			name         TEXT NOT NULL DEFAULT '',
			status       TEXT NOT NULL,
			song_id      TEXT NOT NULL DEFAULT '',
			position_ms  INTEGER NOT NULL DEFAULT 0,
			reported_ms  INTEGER NOT NULL,
			applied_seq  INTEGER NOT NULL DEFAULT 0,
			controller   TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (user_id, player_id)
		)`,
		`CREATE TABLE IF NOT EXISTS remote_commands (
			seq          INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			player_id    TEXT NOT NULL,
			command      TEXT NOT NULL,
			position_ms  INTEGER NOT NULL DEFAULT 0,
			song_id      TEXT NOT NULL DEFAULT '',
			controller   TEXT NOT NULL,
			created_ms   INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS remote_commands_player ON remote_commands(user_id, player_id, seq)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// migrateRelayDevices (version 10, #159) adds the device registry: each device of
// a user publishes a public record (kind, name and public key material). The
// relay only rendezvouses on it; trust comes from the devices. The table is
// created only when missing, so the step is idempotent.
func migrateRelayDevices(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS relay_devices (
		user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		device_id   TEXT NOT NULL,
		kind        TEXT NOT NULL,
		name        TEXT NOT NULL DEFAULT '',
		public_key  TEXT NOT NULL,
		updated_ms  INTEGER NOT NULL,
		PRIMARY KEY (user_id, device_id)
	)`)
	return err
}

// migrateAnalysisImportGrant (version 11, #163) records on an API key when a
// librarian allowed it to fetch analysis jobs and upload results. NULL means
// not allowed. The column is added only when missing, so the step is
// idempotent.
func migrateAnalysisImportGrant(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('api_keys') WHERE name = 'analysis_import_at'").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := tx.Exec("ALTER TABLE api_keys ADD COLUMN analysis_import_at TEXT")
	return err
}

// migrateOggDurations (version 11, #165) resets the mtime of songs without a
// duration, so the next scan probes them again with the corrected Ogg reader.
// Songs with a duration keep theirs; IDs come from tags and do not change.
func migrateOggDurations(tx *sql.Tx) error {
	_, err := tx.Exec("UPDATE songs SET mtime = 0 WHERE duration_ms = 0")
	return err
}

// migrateMoreDurations (#274) does the same for the formats that had no working
// duration reader until then.
func migrateMoreDurations(tx *sql.Tx) error {
	_, err := tx.Exec("UPDATE songs SET mtime = 0 WHERE duration_ms = 0 AND suffix IN ('aiff', 'aif', 'wv', 'aac', 'wma')")
	return err
}

// migrateSessionActivity (version 13, #189) records when each session was
// created and last used, and a label naming the client, for the session list
// and the idle timeout. Existing sessions count as used now, so the upgrade
// does not sign anyone out. Columns are added only when missing.
func migrateSessionActivity(tx *sql.Tx) error {
	for _, col := range []string{"created_at TEXT", "last_used_at TEXT", "label TEXT NOT NULL DEFAULT ''"} {
		name := col[:strings.IndexByte(col, ' ')]
		var n int
		if err := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('sessions') WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := tx.Exec("ALTER TABLE sessions ADD COLUMN " + col); err != nil {
			return err
		}
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	_, err := tx.Exec("UPDATE sessions SET created_at = COALESCE(created_at, ?), last_used_at = COALESCE(last_used_at, ?)", now, now)
	return err
}

// migrateAlbumStatsIndex (version 14, #200) adds a covering index for the
// song count, duration and created date of an album, so the three subqueries
// in the server's albumCols read the index only, not the song rows.
func migrateAlbumStatsIndex(tx *sql.Tx) error {
	_, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_songs_album_stats ON songs(album_id, duration_ms, created_at)")
	return err
}

// migrateUserBpms adds one caller-owned BPM override per song. It is separate
// from songs.bpm, which belongs to the scan and to analysis, so a rescan or a
// recalculation cannot replace a value the listener tapped. The table is
// created only when missing, so the step is idempotent.
func migrateUserBpms(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS user_bpms (
		user_id   INTEGER REFERENCES users(id) ON DELETE CASCADE,
		song_id   TEXT NOT NULL,
		bpm       INTEGER NOT NULL CHECK (bpm BETWEEN 20 AND 300),
		PRIMARY KEY (user_id, song_id)
	)`)
	return err
}

// migrateUserBpmDeviations adds the spread of the taps behind a personal BPM
// (#226). It is nullable because older values have no recorded spread, and the
// column is added only when missing so the step is idempotent.
func migrateUserBpmDeviations(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('user_bpms') WHERE name = 'deviation'").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := tx.Exec("ALTER TABLE user_bpms ADD COLUMN deviation REAL CHECK (deviation IS NULL OR deviation BETWEEN 0 AND 300)")
	return err
}

// migrateUserBpmPatterns adds the bar shape of the taps behind a personal BPM
// (#228): the beats in the bar, the tapped beats and where each one falls. The
// three lists are comma-separated text. SQLite cannot add a table-level CHECK
// through ALTER, so the rule that the four columns are set together is kept by
// the server, which writes them in one statement. Each column is added only
// when missing, so the step is idempotent.
func migrateUserBpmPatterns(tx *sql.Tx) error {
	columns := []string{
		"beats_per_bar INTEGER CHECK (beats_per_bar IS NULL OR beats_per_bar BETWEEN 2 AND 12)",
		"tapped TEXT",
		"positions TEXT",
		"position_deviations TEXT",
	}
	for _, def := range columns {
		name := strings.Fields(def)[0]
		var n int
		if err := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('user_bpms') WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := tx.Exec("ALTER TABLE user_bpms ADD COLUMN " + def); err != nil {
			return err
		}
	}
	return nil
}

// migrateUserBpmSteps adds the steps per beat of a tap pattern (#230): 1 for
// whole beats, 2 for half beats. NULL means 1, so patterns stored before this
// step keep their meaning. The column is added only when missing.
func migrateUserBpmSteps(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('user_bpms') WHERE name = 'steps_per_beat'").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := tx.Exec("ALTER TABLE user_bpms ADD COLUMN steps_per_beat INTEGER CHECK (steps_per_beat IS NULL OR steps_per_beat IN (1, 2))")
	return err
}

// migrateSkipEvents (#250) adds the skips the client reports with
// tinysonicSkip: one row per report, keyed by the time the client sent, so a
// retried report is not counted twice. Skips are kept apart from plays.
func migrateSkipEvents(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS skip_events (
		user_id    INTEGER REFERENCES users(id) ON DELETE CASCADE,
		song_id    TEXT NOT NULL,
		skipped_ms INTEGER NOT NULL,
		PRIMARY KEY (user_id, song_id, skipped_ms)
	)`)
	return err
}

// migrateResultVersion (#276) gives the results so far version 1, so that nothing
// is calculated again. Songs without a gain tag now get one from their loudness
// (#285), which clients learn from the change feed.
func migrateResultVersion(tx *sql.Tx) error {
	if err := addColumn(tx, "analysis", "result_version INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE songs SET updated_ms = " + nowMsSQL + `
		WHERE rg_track_gain IS NULL AND id IN (SELECT song_id FROM song_values WHERE name = 'loudness')`)
	return err
}
