package server

import "net/http"

// openSubsonicExtensions lists the OpenSubsonic extensions this server really
// implements. Add a name only when its behaviour exists.
var baseOpenSubsonicExtensions = []J{
	{"name": "apiKeyAuthentication", "versions": []int{1}},       // apiKey parameter, see auth.go
	{"name": "formPost", "versions": []int{1}},                   // every endpoint accepts POST forms
	{"name": "indexBasedQueue", "versions": []int{1}},            // getPlayQueueByIndex, savePlayQueueByIndex (#171)
	{"name": "tinysonicPaging", "versions": []int{1, 2}},         // size/offset and X-Total-Count*, see paging.go; 2: seed for random lists (#286)
	{"name": "tinysonicSmartPlaylists", "versions": []int{1}},    // playlists filled by rules: /api/smart-playlists, see smartplaylists.go (#293)
	{"name": "tinysonicSkippedSongs", "versions": []int{1}},      // createPlaylist and updatePlaylist do not repeat a song and say so (#289)
	{"name": "tinysonicLibraryInfo", "versions": []int{1}},       // tinysonicLibraryInfo endpoint
	{"name": "tinysonicMinimal", "versions": []int{1}},           // Prefer: tinysonic-minimal, see minimal.go
	{"name": "tinysonicMeter", "versions": []int{1}},             // tinysonicMeter on songs from METER/TIME_SIGNATURE tags
	{"name": "tinysonicTempo", "versions": []int{1}},             // tinysonicTempo on songs, see tempo.go
	{"name": "tinysonicLibraryChanges", "versions": []int{1, 2}}, // getLibraryChanges; 2 adds include=items, see changes.go
	{"name": "tinysonicAnalysis", "versions": []int{1, 2, 3}},    // GET /api/analysis; 2 adds fingerprints and GET /api/duplicates, 3 onsets, rhythm and spectral
	{"name": "tinysonicDevicePairing", "versions": []int{1}},     // key-bound pairing with a verification code confirmed on both sides (#101, #103)
	{"name": "tinysonicDeviceGrant", "versions": []int{1}},       // device grant tokens for our apps: /api/device/*, see grant.go (#93)
	{"name": "songLyrics", "versions": []int{1}},                 // getLyricsBySongId, lyrics from tags and .lrc files, timed or not (#142, #272)
	{"name": "sonicSimilarity", "versions": []int{1}},            // getSonicSimilarTracks and findSonicPath, see similar.go (#273)
	{"name": "tinysonicRadio", "versions": []int{1, 2}},          // startRadio and getRadioSongs: endless song sessions, see radio.go (#246); 2: type similar (#273)
}

// GetOpenSubsonicExtensions lists the extensions above. It deliberately needs no
// sign-in: it reveals only what the server can do, and clients call it to find
// out which features to use.
func (s *State) GetOpenSubsonicExtensions(w http.ResponseWriter, r *http.Request) {
	list := append([]J{}, baseOpenSubsonicExtensions...)
	// Vendor extension: GET /api/stream-url mints signed stream URLs, see streamurl.go.
	list = append(list, J{"name": "tinysonicStreamUrl", "versions": []int{1}})
	// Vendor extension: setUserBpm takes a tap pattern and songs carry it as userBpmPattern (#228).
	list = append(list, J{"name": "tinysonicUserBpmPattern", "versions": []int{1, 2}}) // 2 adds stepsPerBeat, half-beat taps (#230)
	// Vendor extension: tinysonicSkip reports a skip; songs carry tinysonicSkipCount (#250).
	list = append(list, J{"name": "tinysonicSkip", "versions": []int{1}})
	// Vendor extension: scrobble takes tinysonicListened and tinysonicSource, see plays.go (#279).
	list = append(list, J{"name": "tinysonicPlayDetails", "versions": []int{1}})
	if s.transcodeEnabled {
		// stream takes timeOffset and serves transcodes, see transcode.go (#245).
		list = append(list, J{"name": "transcodeOffset", "versions": []int{1}})
	}
	if len(s.SongTags) > 0 {
		// Vendor extension: song responses carry tinysonicTags, see songToChild.
		list = append(list, J{"name": "tinysonicSongTags", "versions": []int{1}})
	}
	writeOK(w, J{"openSubsonicExtensions": list})
}
