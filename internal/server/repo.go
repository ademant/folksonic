package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"unicode"

	"github.com/tsirysndr/tinysonic/internal/models"
	"github.com/tsirysndr/tinysonic/internal/translit"
)

// ── Artists ──────────────────────────────────────────────────────────────────

// repoAlbumArtists returns the artists that albums are by. Those who appear only
// on albums of others are not listed (#263).
func repoAlbumArtists(ctx context.Context, db *sql.DB, folder *folderFilter) ([]models.Artist, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT id, name, mbid FROM artists a WHERE EXISTS (SELECT 1 FROM album_artists l WHERE l.artist_id = a.id"+folder.albums("l.album_id")+") "+
			"ORDER BY name COLLATE NOCASE, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Artist
	for rows.Next() {
		var a models.Artist
		if err := rows.Scan(&a.ID, &a.Name, &a.MBID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func repoFindArtist(ctx context.Context, db *sql.DB, id string) (*models.Artist, error) {
	var a models.Artist
	err := db.QueryRowContext(ctx, "SELECT id, name, mbid FROM artists WHERE id = ?", id).Scan(&a.ID, &a.Name, &a.MBID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// artistAlbums selects the album ids of an artist, whose id is the SQL expression
// id: the albums by them, or for one without any the albums they appear on (#263).
func artistAlbums(id string) string {
	return "SELECT album_id FROM album_artists WHERE artist_id = " + id +
		" UNION SELECT s.album_id FROM song_artists sa JOIN songs s ON s.id = sa.song_id WHERE sa.artist_id = " + id +
		" AND NOT EXISTS (SELECT 1 FROM album_artists WHERE artist_id = " + id + ")"
}

// repoAlbumCountsByArtist counts the albums of the given artists only, so a
// page of the artist index does not count the whole library (#200).
func repoAlbumCountsByArtist(ctx context.Context, db *sql.DB, ids []string, folder *folderFilter) (map[string]int64, error) {
	out := make(map[string]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx,
		"SELECT j.value, (SELECT COUNT(*) FROM ("+artistAlbums("j.value")+") WHERE 1=1"+folder.albums("album_id")+") FROM json_each(?) j",
		string(b))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ── Albums ───────────────────────────────────────────────────────────────────

// albumArtistsJSON selects the artists of an album in order; the album's id and a
// closing parenthesis follow.
const albumArtistsJSON = "(SELECT json_group_array(json_object('id', ar.id, 'name', ar.name) ORDER BY l.position) " +
	"FROM album_artists l JOIN artists ar ON ar.id = l.artist_id WHERE l.album_id = "

// albumCols selects an album (aliased a) with the figures derived from its
// songs, so every endpoint reports the same song count, duration and created
// date. Duration is summed in milliseconds and divided once by the caller.
// The covering index idx_songs_album_stats answers all three subqueries from
// the index (#200).
const albumCols = "a.id, a.title, a.artist, a.artist_id, a.year, a.cover_art, a.mbid, " +
	albumArtistsJSON + "a.id), " +
	"(SELECT json_group_array(genre) FROM (SELECT g.genre FROM songs s JOIN song_genres g ON g.song_id = s.id " +
	"WHERE s.album_id = a.id GROUP BY g.genre ORDER BY COUNT(*) DESC, g.genre)), " +
	"(SELECT COUNT(*) FROM songs WHERE album_id = a.id), " +
	"(SELECT COALESCE(SUM(duration_ms), 0) FROM songs WHERE album_id = a.id), " +
	"(SELECT MIN(created_at) FROM songs WHERE album_id = a.id) AS a_created"

func scanAlbum(s rowScanner) (models.Album, error) {
	var a models.Album
	err := s.Scan(&a.ID, &a.Title, &a.Artist, &a.ArtistID, &a.Year, &a.CoverArt, &a.MBID, &a.Artists, &a.Genres,
		&a.SongCount, &a.DurationMs, &a.Created)
	return a, err
}

func repoAlbumsByArtist(ctx context.Context, db *sql.DB, artistID string) ([]models.Album, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT "+albumCols+" FROM albums a WHERE a.id IN ("+artistAlbums("?1")+") ORDER BY a.year, a.title COLLATE NOCASE, a.id",
		artistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Album
	for rows.Next() {
		a, err := scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func repoFindAlbum(ctx context.Context, db *sql.DB, id string) (*models.Album, error) {
	a, err := scanAlbum(db.QueryRowContext(ctx,
		"SELECT "+albumCols+" FROM albums a WHERE a.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// ── Songs ────────────────────────────────────────────────────────────────────

// songCols selects a song aliased s.
const songCols = "s.id, s.path, s.title, s.artist, s.artist_id, s.album, s.album_id, s.genre, s.track_number, " +
	"s.disc_number, s.year, s.duration_ms, s.bitrate, s.filesize, s.suffix, s.content_type, s.cover_art, s.mbid, s.tags, s.created_at, " +
	"s.rg_track_gain, s.rg_album_gain, s.rg_track_peak, s.rg_album_peak, s.rg_base_gain, s.meter, s.bpm, s.bpm_confidence, " +
	"(SELECT json_group_array(json_object('id', ar.id, 'name', ar.name) ORDER BY l.position) " +
	"FROM song_artists l JOIN artists ar ON ar.id = l.artist_id WHERE l.song_id = s.id), " +
	albumArtistsJSON + "s.album_id), " +
	"(SELECT json_group_array(genre ORDER BY position) FROM song_genres WHERE song_id = s.id), " +
	// The rhythm analysis for tinysonicTempo, found through the song_values
	// primary key inside the same query.
	"(SELECT sv.value FROM song_values sv WHERE sv.song_id = s.id AND sv.name = 'rhythm'), " +
	// The loudness for replayGain.
	"(SELECT sv.value FROM song_values sv WHERE sv.song_id = s.id AND sv.name = 'loudness')"

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSong(s rowScanner) (models.Song, error) {
	var v models.Song
	err := s.Scan(
		&v.ID, &v.Path, &v.Title, &v.Artist, &v.ArtistID, &v.Album, &v.AlbumID,
		&v.Genre, &v.TrackNumber, &v.DiscNumber, &v.Year,
		&v.DurationMs, &v.Bitrate, &v.Filesize, &v.Suffix, &v.ContentType, &v.CoverArt, &v.MBID, &v.Tags, &v.Created,
		&v.TrackGain, &v.AlbumGain, &v.TrackPeak, &v.AlbumPeak, &v.BaseGain, &v.Meter, &v.BPM,
		&v.BPMConfidence, &v.Artists, &v.AlbumArtists, &v.Genres, &v.Rhythm, &v.Loudness,
	)
	return v, err
}

func repoSongsByAlbum(ctx context.Context, db *sql.DB, albumID string) ([]models.Song, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT "+songCols+" FROM songs s WHERE s.album_id = ? "+
			"ORDER BY s.disc_number, s.track_number, s.title COLLATE NOCASE, s.id",
		albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Song
	for rows.Next() {
		s, err := scanSong(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func repoFindSong(ctx context.Context, db *sql.DB, id string) (*models.Song, error) {
	s, err := scanSong(db.QueryRowContext(ctx,
		"SELECT "+songCols+" FROM songs s WHERE s.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// repoRandomSongs draws size songs. With a seed the order is fixed, and offset
// counts from its start (#286); without one, offset has no meaning.
func repoRandomSongs(ctx context.Context, db *sql.DB, size, offset int64, seed string, fromYear, toYear *int64, genre string, folder *folderFilter) ([]models.Song, error) {
	where, args := randomFilter(fromYear, toYear, genre, folder)
	if seed != "" {
		ids, err := repoStrings(ctx, db, "SELECT id FROM songs WHERE "+where, args...)
		if err != nil {
			return nil, err
		}
		return queryManySongs(ctx, db, "SELECT "+songCols+" FROM json_each(?) j JOIN songs s ON s.id = j.value ORDER BY j.key",
			shuffled(ids, seed, size, offset))
	}
	// Only rowids are shuffled (#200): the full song columns, with their
	// subquery, are read for the size rows picked, not for every song.
	inner := "SELECT rowid FROM songs WHERE " + where + " ORDER BY RANDOM() LIMIT ?"
	songs, err := queryManySongs(ctx, db, "SELECT "+songCols+" FROM songs s WHERE s.rowid IN ("+inner+")", append(args, size)...)
	if err != nil {
		return nil, err
	}
	// IN returns rowid order; shuffle again so the answer is random too.
	rand.Shuffle(len(songs), func(i, j int) { songs[i], songs[j] = songs[j], songs[i] })
	return songs, nil
}

// randomFilter is the condition of getRandomSongs on the songs table.
func randomFilter(fromYear, toYear *int64, genre string, folder *folderFilter) (string, []any) {
	where := "1=1" + folder.songs("songs")
	var args []any
	if fromYear != nil {
		where += " AND year >= ?"
		args = append(args, *fromYear)
	}
	if toYear != nil {
		where += " AND year <= ?"
		args = append(args, *toYear)
	}
	if genre != "" {
		where += " AND id IN (SELECT song_id FROM song_genres WHERE genre = ?)"
		args = append(args, genre)
	}
	return where, args
}

func repoDistinctGenres(ctx context.Context, db *sql.DB) ([]genreRow, error) {
	rows, err := db.QueryContext(ctx,
		// Names that differ only in case are one genre, as in getSongsByGenre.
		"SELECT MIN(g.genre), COUNT(*), COUNT(DISTINCT s.album_id) FROM song_genres g JOIN songs s ON s.id = g.song_id "+
			"GROUP BY g.genre ORDER BY g.genre")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []genreRow
	for rows.Next() {
		var g genreRow
		if err := rows.Scan(&g.Name, &g.SongCount, &g.AlbumCount); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

type genreRow struct {
	Name       string
	SongCount  int64
	AlbumCount int64
}

func repoSongsByGenre(ctx context.Context, db *sql.DB, genre string, count, offset int64, folder *folderFilter) ([]models.Song, error) {
	return queryManySongs(ctx, db,
		"SELECT "+songCols+" FROM songs s WHERE s.id IN (SELECT song_id FROM song_genres WHERE genre = ?)"+folder.songs("s")+" "+
			"ORDER BY s.artist COLLATE NOCASE, s.album COLLATE NOCASE, s.track_number, s.id "+
			"LIMIT ? OFFSET ?", genre, count, offset)
}

func queryManySongs(ctx context.Context, db *sql.DB, q string, args ...any) ([]models.Song, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Song
	for rows.Next() {
		s, err := scanSong(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ── FTS search ───────────────────────────────────────────────────────────────

// fts5Match converts user input into an FTS5 MATCH expression: each word
// becomes a quoted prefix term, ANDed together. Words end where the index's
// unicode61 tokenizer ends them, at every character that is no letter, number
// or combining mark, so "AC/DC" finds what is indexed as "ac" and "dc" (#261).
// Nothing but those characters reaches the expression, which keeps FTS5
// operators in the input harmless. A word in another script is also looked for
// in its Latin spelling, which is indexed with every name (#266). Returns "" if no
// word remains.
func fts5Match(term string) string {
	words := strings.FieldsFunc(term, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
	clean := make([]string, 0, len(words))
	and := " "
	for _, w := range words {
		// A combining mark on its own is no word to the tokenizer.
		if strings.ContainsFunc(w, func(r rune) bool { return !unicode.IsMark(r) }) {
			term := `"` + w + `"*`
			if l := translit.Latin(w); l != "" {
				term = `(` + term + ` OR "` + l + `"*)`
				and = " AND " // FTS5 needs it beside parentheses
			}
			clean = append(clean, term)
		}
	}
	return strings.Join(clean, and)
}

func repoSearchArtists(ctx context.Context, db *sql.DB, term string, limit, offset int64, folder *folderFilter) ([]models.Artist, error) {
	q := fts5Match(term)
	if q == "" {
		rows, err := db.QueryContext(ctx,
			"SELECT id, name, mbid FROM artists a WHERE 1=1"+folder.artists("a.id")+" ORDER BY name COLLATE NOCASE, id LIMIT ? OFFSET ?",
			limit, offset)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []models.Artist
		for rows.Next() {
			var a models.Artist
			if err := rows.Scan(&a.ID, &a.Name, &a.MBID); err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}
	rows, err := db.QueryContext(ctx,
		"SELECT a.id, a.name, a.mbid FROM artists_fts f INNER JOIN artists a ON a.id = f.id "+
			"WHERE f.artists_fts MATCH ?"+folder.artists("a.id")+" ORDER BY f.rank LIMIT ? OFFSET ?",
		q, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Artist
	for rows.Next() {
		var a models.Artist
		if err := rows.Scan(&a.ID, &a.Name, &a.MBID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func repoSearchAlbums(ctx context.Context, db *sql.DB, term string, limit, offset int64, folder *folderFilter) ([]models.Album, error) {
	q := fts5Match(term)
	if q == "" {
		return queryManyAlbums(ctx, db,
			"SELECT "+albumCols+" FROM albums a WHERE 1=1"+folder.albums("a.id")+" ORDER BY a.title COLLATE NOCASE, a.id LIMIT ? OFFSET ?",
			limit, offset)
	}
	return queryManyAlbums(ctx, db,
		"SELECT "+albumCols+" "+
			"FROM albums_fts f INNER JOIN albums a ON a.id = f.id "+
			"WHERE f.albums_fts MATCH ?"+folder.albums("a.id")+" ORDER BY f.rank LIMIT ? OFFSET ?",
		q, limit, offset)
}

func queryManyAlbums(ctx context.Context, db *sql.DB, q string, args ...any) ([]models.Album, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Album
	for rows.Next() {
		a, err := scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func repoSearchSongs(ctx context.Context, db *sql.DB, term string, limit, offset int64, folder *folderFilter) ([]models.Song, error) {
	q := fts5Match(term)
	if q == "" {
		return queryManySongs(ctx, db,
			"SELECT "+songCols+" FROM songs s WHERE 1=1"+folder.songs("s")+" ORDER BY s.title COLLATE NOCASE, s.id LIMIT ? OFFSET ?",
			limit, offset)
	}
	return queryManySongs(ctx, db,
		"SELECT "+songCols+" "+
			"FROM songs_fts f INNER JOIN songs s ON s.id = f.id "+
			"WHERE f.songs_fts MATCH ?"+folder.songs("s")+" ORDER BY f.rank LIMIT ? OFFSET ?",
		q, limit, offset)
}

// ── Starred ─────────────────────────────────────────────────────────────────

func repoStar(ctx context.Context, db *sql.DB, userID int64, id, when string) error {
	_, err := db.ExecContext(ctx,
		"INSERT INTO starred (user_id, id, starred_at) VALUES (?, ?, ?) "+
			"ON CONFLICT(user_id, id) DO UPDATE SET starred_at = excluded.starred_at",
		userID, id, when)
	return err
}

func repoUnstar(ctx context.Context, db *sql.DB, userID int64, id string) error {
	_, err := db.ExecContext(ctx, "DELETE FROM starred WHERE user_id = ? AND id = ?", userID, id)
	return err
}

type starredSong struct {
	Song models.Song
	When string
}
type starredAlbum struct {
	Album models.Album
	When  string
}
type starredArtist struct {
	Artist models.Artist
	When   string
}

// The starred lists are one joined query each, not one lookup per row (#200).
// Ties in starred_at are broken by id, so the order is stable.

func repoStarredSongs(ctx context.Context, db *sql.DB, userID int64, folder *folderFilter) ([]starredSong, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT "+songCols+", st.starred_at FROM starred st INNER JOIN songs s ON s.id = st.id "+
			"WHERE st.user_id = ?"+folder.songs("s")+" ORDER BY st.starred_at DESC, st.id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []starredSong
	for rows.Next() {
		var v starredSong
		song, err := scanSong(withExtra(rows, &v.When))
		if err != nil {
			return nil, err
		}
		v.Song = song
		out = append(out, v)
	}
	return out, rows.Err()
}

func repoStarredAlbums(ctx context.Context, db *sql.DB, userID int64, folder *folderFilter) ([]starredAlbum, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT "+albumCols+", st.starred_at FROM starred st INNER JOIN albums a ON a.id = st.id "+
			"WHERE st.user_id = ?"+folder.albums("a.id")+" ORDER BY st.starred_at DESC, st.id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []starredAlbum
	for rows.Next() {
		var v starredAlbum
		a, err := scanAlbum(withExtra(rows, &v.When))
		if err != nil {
			return nil, err
		}
		v.Album = a
		out = append(out, v)
	}
	return out, rows.Err()
}

func repoStarredArtists(ctx context.Context, db *sql.DB, userID int64, folder *folderFilter) ([]starredArtist, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT ar.id, ar.name, ar.mbid, st.starred_at FROM starred st INNER JOIN artists ar ON ar.id = st.id "+
			"WHERE st.user_id = ?"+folder.artists("ar.id")+" ORDER BY st.starred_at DESC, st.id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []starredArtist
	for rows.Next() {
		var v starredArtist
		if err := rows.Scan(&v.Artist.ID, &v.Artist.Name, &v.Artist.MBID, &v.When); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// extraScanner appends destinations for columns after a row type's own.
type extraScanner struct {
	rowScanner
	extra []any
}

func (e extraScanner) Scan(dest ...any) error { return e.rowScanner.Scan(append(dest, e.extra...)...) }

// withExtra lets scanSong or scanAlbum read a row that has more columns
// after theirs, into extra.
func withExtra(r rowScanner, extra ...any) rowScanner { return extraScanner{r, extra} }

// ── Playlists ───────────────────────────────────────────────────────────────

func repoAllPlaylists(ctx context.Context, db *sql.DB, ownerID int64) ([]models.Playlist, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT id, name, comment, public, created_at, updated_at FROM playlists "+
			"WHERE owner_id = ? ORDER BY name COLLATE NOCASE", ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Playlist
	for rows.Next() {
		var p models.Playlist
		if err := rows.Scan(&p.ID, &p.Name, &p.Comment, &p.Public, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// repoFindPlaylist returns the playlist only if it belongs to ownerID, so a
// playlist id from another account reads as not found.
func repoFindPlaylist(ctx context.Context, db sqlExec, ownerID int64, id string) (*models.Playlist, error) {
	var p models.Playlist
	err := db.QueryRowContext(ctx,
		"SELECT id, name, comment, public, created_at, updated_at FROM playlists WHERE id = ? AND owner_id = ?",
		id, ownerID).
		Scan(&p.ID, &p.Name, &p.Comment, &p.Public, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// sqlExec is a *sql.DB or a *sql.Tx, so a multi-step playlist edit can run
// in one transaction (#173).
type sqlExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// repoCreatePlaylist stores a new playlist. It is private (public = 0):
// playlists are read by their owner only, so a public flag would promise
// sharing that does not exist (#190).
func repoCreatePlaylist(ctx context.Context, db sqlExec, ownerID int64, id, name, now string) error {
	_, err := db.ExecContext(ctx,
		"INSERT INTO playlists (id, name, comment, public, created_at, updated_at, owner_id) "+
			"VALUES (?, ?, NULL, 0, ?, ?, ?)",
		id, name, now, now, ownerID)
	return err
}

// repoRenamePlaylist and repoSetPlaylistComment change a playlist of
// ownerID only, like every other playlist write here (#184).
func repoRenamePlaylist(ctx context.Context, db sqlExec, ownerID int64, id, name, now string) error {
	_, err := db.ExecContext(ctx,
		"UPDATE playlists SET name = ?, updated_at = ? WHERE id = ? AND owner_id = ?", name, now, id, ownerID)
	return err
}

func repoSetPlaylistComment(ctx context.Context, db sqlExec, ownerID int64, id, comment, now string) error {
	_, err := db.ExecContext(ctx,
		"UPDATE playlists SET comment = ?, updated_at = ? WHERE id = ? AND owner_id = ?", comment, now, id, ownerID)
	return err
}

// repoDeletePlaylist removes a playlist of ownerID and its songs in one
// transaction, so a failure between the two cannot orphan song rows (#184).
func repoDeletePlaylist(ctx context.Context, db *sql.DB, ownerID int64, id string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, "DELETE FROM playlists WHERE id = ? AND owner_id = ?", id, ownerID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM playlist_songs WHERE playlist_id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func repoPlaylistSongIDs(ctx context.Context, db sqlExec, playlistID string) ([]string, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT song_id FROM playlist_songs WHERE playlist_id = ? ORDER BY position", playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func repoPlaylistSongs(ctx context.Context, db *sql.DB, playlistID string) ([]models.Song, error) {
	return queryManySongs(ctx, db,
		"SELECT "+songCols+" "+
			"FROM playlist_songs ps INNER JOIN songs s ON s.id = ps.song_id "+
			"WHERE ps.playlist_id = ? ORDER BY ps.position", playlistID)
}

// repoAppendPlaylistSongs and repoReplacePlaylistSongs run inside the
// caller's transaction (#173).
func repoAppendPlaylistSongs(ctx context.Context, tx sqlExec, playlistID string, songIDs []string) error {
	if len(songIDs) == 0 {
		return nil
	}
	var next int64
	if err := tx.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(position), -1) + 1 FROM playlist_songs WHERE playlist_id = ?",
		playlistID).Scan(&next); err != nil {
		return err
	}
	for i, sid := range songIDs {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO playlist_songs (playlist_id, position, song_id) VALUES (?, ?, ?)",
			playlistID, next+int64(i), sid); err != nil {
			return err
		}
	}
	return nil
}

func repoReplacePlaylistSongs(ctx context.Context, tx sqlExec, playlistID string, songIDs []string) error {
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM playlist_songs WHERE playlist_id = ?", playlistID); err != nil {
		return err
	}
	for i, sid := range songIDs {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO playlist_songs (playlist_id, position, song_id) VALUES (?, ?, ?)",
			playlistID, int64(i), sid); err != nil {
			return err
		}
	}
	return nil
}

// ── Counts (tinysonicPaging) ────────────────────────────────────────────────

func repoCount(ctx context.Context, db *sql.DB, q string, args ...any) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// repoCountRandomSongs counts the songs getRandomSongs draws from.
func repoCountRandomSongs(ctx context.Context, db *sql.DB, fromYear, toYear *int64, genre string, folder *folderFilter) (int, error) {
	where, args := randomFilter(fromYear, toYear, genre, folder)
	return repoCount(ctx, db, "SELECT COUNT(*) FROM songs WHERE "+where, args...)
}

// repoCountSearch counts the matches of a search term in table (artists,
// albums or songs), the same set the repoSearch* functions page through.
// searchTables are the tables repoCountSearch may name; the name goes into
// the SQL, so it must never come from a caller's input (#188).
var searchTables = map[string]bool{"artists": true, "albums": true, "songs": true}

func repoCountSearch(ctx context.Context, db *sql.DB, table, term string, folder *folderFilter) (int, error) {
	if !searchTables[table] {
		return 0, fmt.Errorf("repoCountSearch: unknown table %q", table)
	}
	in := folder.songs("t")
	switch table {
	case "artists":
		in = folder.artists("t.id")
	case "albums":
		in = folder.albums("t.id")
	}
	q := fts5Match(term)
	if q == "" {
		return repoCount(ctx, db, "SELECT COUNT(*) FROM "+table+" t WHERE 1=1"+in)
	}
	fts := table + "_fts"
	return repoCount(ctx, db, "SELECT COUNT(*) FROM "+fts+" f JOIN "+table+" t ON t.id = f.id WHERE f."+fts+" MATCH ?"+in, q)
}

// repoLibraryItemExists reports whether id names a song, album or artist,
// by its prefix.
func repoLibraryItemExists(ctx context.Context, db *sql.DB, id string) (bool, error) {
	var table string
	switch {
	case strings.HasPrefix(id, "so-"):
		table = "songs"
	case strings.HasPrefix(id, "al-"):
		table = "albums"
	case strings.HasPrefix(id, "ar-"):
		table = "artists"
	default:
		return false, nil
	}
	var one int
	err := db.QueryRowContext(ctx, "SELECT 1 FROM "+table+" WHERE id = ?", id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// playlistTotals is the song count and duration of a playlist.
type playlistTotals struct {
	songs, durationMs int64
}

// repoPlaylistTotals sums the songs of every playlist of ownerID in one
// query, for getPlaylists (#200). Songs no longer in the library are not
// counted, as in getPlaylist.
func repoPlaylistTotals(ctx context.Context, db *sql.DB, ownerID int64) (map[string]playlistTotals, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT ps.playlist_id, COUNT(*), COALESCE(SUM(s.duration_ms), 0) "+
			"FROM playlists p INNER JOIN playlist_songs ps ON ps.playlist_id = p.id INNER JOIN songs s ON s.id = ps.song_id "+
			"WHERE p.owner_id = ? GROUP BY ps.playlist_id", ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]playlistTotals{}
	for rows.Next() {
		var id string
		var t playlistTotals
		if err := rows.Scan(&id, &t.songs, &t.durationMs); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}
