package models

import "database/sql"

type Artist struct {
	ID   string
	Name string
	MBID sql.NullString
}

type Album struct {
	ID       string
	Title    string
	Artist   string
	ArtistID string
	Year     int64
	CoverArt sql.NullString
	MBID     sql.NullString
	// JSON arrays: the artists as {id, name}, the genres of the songs as names.
	Artists, Genres sql.NullString
	// Derived from the album's songs.
	SongCount  int64
	DurationMs int64
	Created    sql.NullString // earliest songs.created_at
}

type Song struct {
	ID          string
	Path        string
	Title       string
	Artist      string
	ArtistID    string
	Album       string
	AlbumID     string
	Genre       sql.NullString
	TrackNumber sql.NullInt64
	DiscNumber  sql.NullInt64
	Year        sql.NullInt64
	DurationMs  int64
	Bitrate     int64
	Filesize    int64
	Suffix      string
	ContentType string
	CoverArt    sql.NullString
	MBID        sql.NullString
	Tags        sql.NullString // JSON object of allowlisted file tags
	Created     sql.NullString // when the file was first added
	// ReplayGain in dB; BaseGain is the Opus header output gain.
	TrackGain, AlbumGain, TrackPeak, AlbumPeak, BaseGain sql.NullFloat64
	Meter                                                sql.NullString
	BPM                                                  sql.NullFloat64
	BPMConfidence                                        sql.NullFloat64 // 0..1, calculated values only
	// JSON arrays as in Album: all artists, those of the album, all genres (#265).
	Artists, AlbumArtists, Genres sql.NullString
	// Loudness is the stored loudness analysis as JSON (#285).
	Loudness sql.NullString
	// Rhythm is the stored rhythm analysis (song_values, JSON), for tinysonicTempo.
	Rhythm sql.NullString
}

type Playlist struct {
	ID        string
	Name      string
	Comment   sql.NullString
	Public    int64
	CreatedAt string
	UpdatedAt string
}
