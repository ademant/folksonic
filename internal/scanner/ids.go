package scanner

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// idHash is the hex SHA-256 of s, cut to 32 characters (128 bits). IDs are
// identifiers, not secrets, so only collision resistance matters here.
func idHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:32]
}

func ArtistID(name string) string {
	return "ar-" + idHash(strings.ToLower(name))
}

// AlbumID derives the ID of a new album from its key, see setAlbumKeys. Like a
// song, an album keeps its ID when it becomes something else later.
func AlbumID(key string) string {
	return "al-" + idHash(key)
}

// SongID derives the ID of a song when it is added at path. It is not the ID of
// whatever song is at path now: a song keeps its ID when its file moves (#282).
func SongID(path string) string {
	return "so-" + idHash(path)
}
