package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/tsirysndr/tinysonic/internal/models"
)

// badParam is a request error: the parameters do not describe a list. It is
// answered with Subsonic error 10.
type badParam string

func (b badParam) Error() string { return string(b) }

// albumQuery is one getAlbumList2 list: where it reads from, its filter, the
// arguments of both, and its order. The count and the page use the same parts.
type albumQuery struct {
	from  string
	where string
	args  []any
	order string
}

// albumListQuery builds the list for listType. frequent and recent use the
// caller's own play counts (#137); byYear and byGenre filter albums (#144).
// starred lists the albums the caller starred, newest star first; highest the
// albums with songs the caller rated, by their average rating (setRating
// rates songs), as Subsonic describes them (#190).
func albumListQuery(listType string, userID int64, fromYear, toYear *int64, genre string) (albumQuery, error) {
	switch listType {
	case "frequent", "recent":
		order := "ORDER BY p.plays DESC, a.id"
		if listType == "recent" {
			order = "ORDER BY p.last_ms DESC, a.id"
		}
		return albumQuery{
			from: "albums a JOIN (SELECT s.album_id AS album_id, SUM(pc.play_count) AS plays, " +
				"MAX(pc.last_played_ms) AS last_ms FROM play_counts pc JOIN songs s ON s.id = pc.song_id " +
				"WHERE pc.user_id = ? GROUP BY s.album_id) p ON p.album_id = a.id",
			args:  []any{userID},
			order: order,
		}, nil
	case "byYear":
		if fromYear == nil || toYear == nil {
			return albumQuery{}, badParam("Required parameter is missing: fromYear and toYear")
		}
		lo, hi, dir := *fromYear, *toYear, "ASC"
		if lo > hi {
			// A reversed range is a reverse chronological list (Subsonic).
			lo, hi, dir = hi, lo, "DESC"
		}
		return albumQuery{
			from:  "albums a",
			where: " WHERE a.year > 0 AND a.year BETWEEN ? AND ?",
			args:  []any{lo, hi},
			order: "ORDER BY a.year " + dir + ", a.title COLLATE NOCASE, a.id",
		}, nil
	case "byGenre":
		if genre == "" {
			return albumQuery{}, badParam("Required parameter is missing: genre")
		}
		return albumQuery{
			from:  "albums a",
			where: " WHERE a.id IN (SELECT s.album_id FROM song_genres g JOIN songs s ON s.id = g.song_id WHERE g.genre = ?)",
			args:  []any{genre},
			order: "ORDER BY a.title COLLATE NOCASE, a.id",
		}, nil
	case "starred":
		return albumQuery{
			from:  "albums a JOIN starred st ON st.id = a.id AND st.user_id = ?",
			args:  []any{userID},
			order: "ORDER BY st.starred_at DESC, a.id",
		}, nil
	case "highest":
		return albumQuery{
			from: "albums a JOIN (SELECT s.album_id AS album_id, AVG(ur.rating) AS avg_rating " +
				"FROM user_ratings ur JOIN songs s ON s.id = ur.song_id " +
				"WHERE ur.user_id = ? GROUP BY s.album_id) rt ON rt.album_id = a.id",
			args:  []any{userID},
			order: "ORDER BY rt.avg_rating DESC, a.title COLLATE NOCASE, a.id",
		}, nil
	case "alphabeticalByName", "alphabeticalByArtist", "newest", "random":
		order := "ORDER BY a.title COLLATE NOCASE, a.id"
		switch listType {
		case "alphabeticalByArtist":
			order = "ORDER BY a.artist COLLATE NOCASE, a.title COLLATE NOCASE, a.id"
		case "newest":
			// Subsonic "newest" means recently added, not release year.
			order = "ORDER BY a_created DESC, a.id"
		case "random":
			order = "ORDER BY RANDOM()"
		}
		return albumQuery{from: "albums a", order: order}, nil
	}
	return albumQuery{}, badParam("Unknown album list type: " + listType)
}

// repoAlbumListCount counts every album in the list.
func repoAlbumListCount(ctx context.Context, db *sql.DB, q albumQuery) (int64, error) {
	var n int64
	err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+q.from+q.where, q.args...).Scan(&n)
	return n, err
}

// repoAlbumListPage reads one page of the list.
func repoAlbumListPage(ctx context.Context, db *sql.DB, q albumQuery, size, offset int64) ([]models.Album, error) {
	args := append(append([]any{}, q.args...), size, offset)
	rows, err := db.QueryContext(ctx,
		"SELECT "+albumCols+" FROM "+q.from+q.where+" "+q.order+" LIMIT ? OFFSET ?", args...)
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

// albumList answers getAlbumList and getAlbumList2; wrap is the envelope key.
func (s *State) albumList(w http.ResponseWriter, r *http.Request, wrap string) {
	caller, ok := s.requireCaller(w, r)
	if !ok {
		return
	}
	listType := queryFirst(r, "type")
	if listType == "" {
		listType = "alphabeticalByName"
	}
	size := clamp(intParam(r, "size", 10), 0, 500) // size=0 is an empty page, not 1 (#190)
	offset := max0(intParam(r, "offset", 0))
	seed, ok := seedParam(w, r)
	if !ok {
		return
	}
	q, err := albumListQuery(listType, caller.ID, intParamPtr(r, "fromYear"), intParamPtr(r, "toYear"), queryFirst(r, "genre"))
	var bp badParam
	if errors.As(err, &bp) {
		writeError(w, 10, string(bp))
		return
	}
	if f := folderParam(r); f != nil {
		if q.where == "" {
			q.where = " WHERE 1=1"
		}
		q.where += f.albums("a.id")
	}
	ctx := r.Context()
	total, err := repoAlbumListCount(ctx, s.Pool, q)
	if err != nil {
		s.dbFailed(w, "albumList", err)
		return
	}
	setTotal(w, int(total))
	if headDone(w, r) {
		return
	}
	if seed != "" && listType == "random" {
		ids, err := repoStrings(ctx, s.Pool, "SELECT a.id FROM "+q.from+q.where, q.args...)
		if err != nil {
			s.dbFailed(w, "albumList", err)
			return
		}
		q = albumQuery{from: "json_each(?) j JOIN albums a ON a.id = j.value", args: []any{shuffled(ids, seed, size, offset)}, order: "ORDER BY j.key"}
		offset = 0
	}
	albums, err := repoAlbumListPage(ctx, s.Pool, q, size, offset)
	if err != nil {
		s.dbFailed(w, "albumList", err)
		return
	}
	out := make([]J, 0, len(albums))
	for _, a := range albums {
		out = append(out, albumToChild(a))
	}
	writeOK(w, J{wrap: J{"album": out}})
}
