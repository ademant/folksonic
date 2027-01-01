package server

import (
	"net/http"
	"strconv"

	"github.com/tsirysndr/tinysonic/internal/db"
)

// folderFilter limits a list to one music folder (#267); nil does not limit it.
// Its conditions contain the ID as a number, never the caller's text.
type folderFilter struct{ id int64 }

// folderParam reads musicFolderId. An ID that no folder has finds nothing; so
// does text that is no ID.
func folderParam(r *http.Request) *folderFilter {
	v := queryFirst(r, "musicFolderId")
	if v == "" {
		return nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		id = -1
	}
	return &folderFilter{id}
}

// songs is the condition, with a leading AND, for the songs row ref.
func (f *folderFilter) songs(ref string) string {
	if f == nil {
		return ""
	}
	return " AND " + ref + ".folder_id = " + strconv.FormatInt(f.id, 10)
}

// albums is the condition for albums whose ID is the SQL expression id. An album
// with songs in two folders is in both.
func (f *folderFilter) albums(id string) string {
	if f == nil {
		return ""
	}
	return " AND EXISTS (SELECT 1 FROM songs fs WHERE fs.album_id = " + id + f.songs("fs") + ")"
}

// artists is the condition for artists with a song or an album in the folder.
func (f *folderFilter) artists(id string) string {
	if f == nil {
		return ""
	}
	return " AND (EXISTS (SELECT 1 FROM song_artists fl JOIN songs fs ON fs.id = fl.song_id WHERE fl.artist_id = " + id + f.songs("fs") + ")" +
		" OR EXISTS (SELECT 1 FROM album_artists fl JOIN songs fs ON fs.album_id = fl.album_id WHERE fl.artist_id = " + id + f.songs("fs") + "))"
}

func (s *State) GetMusicFolders(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuth(w, r) {
		return
	}
	folders, err := db.MusicFolders(r.Context(), s.Pool)
	if err != nil {
		s.dbFailed(w, "getMusicFolders", err)
		return
	}
	out := make([]J, 0, len(folders))
	for _, f := range folders {
		out = append(out, J{"id": f.ID, "name": f.Name})
	}
	writeOK(w, J{"musicFolders": J{"musicFolder": out}})
}
