# Supported OpenSubsonic endpoints

tinysonic implements part of the Subsonic/OpenSubsonic API. This file lists
which endpoints are implemented and which are not. Until the full API is
implemented, treat this list as the authority; the README links here.

Every implemented endpoint is registered at both `/rest/<name>` and
`/rest/<name>.view`, for `GET` and `POST`. Responses use the Subsonic JSON
envelope and carry `"openSubsonic": true`. Every response is JSON, whatever
`f` says; XML and JSONP are not implemented. `v` is accepted and not checked
(responses say 1.16.1), and `c` is logged (#202).

Counts are capped at 500 per request, the standard `songCount`,
`albumCount`, `artistCount` and `count` included; larger lists are read in
pages with the matching offset parameter.

Endpoints that change state (`startScan`, `scrobble`, `updateNowPlaying`,
`createPlaylist`, `updatePlaylist`, `deletePlaylist`, `star`, `unstar`,
`setRating`, `setUserBpm`, `createBookmark`, `deleteBookmark`, `savePlayQueue`,
`savePlayQueueByIndex`) take `POST`, and `GET` as the compatibility alias
nearly every Subsonic client uses. Other endpoints also take `HEAD`. Any
other method, and `HEAD` on an endpoint that changes state, gets HTTP 405
with `Allow`, in the envelope (#192).

A numeric parameter (`size`, `count`, `offset`, `fromYear`, `toYear`, and the
`…Count`/`…Offset` of `search3`) that is not a whole number gets error 10.
`size=0` or `count=0` is an empty list (#190).

Optional fields without a value are omitted rather than sent as `null`.
Songs carry the standard `replayGain` object and `bpm` field when the files
have the values (BPM can also be calculated on the library page). They also
carry `playCount` (0 when the caller has no plays) and, once there is one,
`played`: the caller's own plays, counted by `scrobble`. A song also carries
`userBpm` when the caller stored one with `setUserBpm`; it is personal and is
not the library's `bpm`. See the README's "Play counts" and "Personal BPM".
Song `path` is relative to its music directory, `created` is when a file was
first added, and `getAlbumList2?type=newest` sorts by that date. See the
README's "Response conventions".

## Implemented (58)

Endpoints marked *stub* return the expected shape with minimal content. They
make no Last.fm or other external lookups.

**System**
- `ping`
- `getLicense` (always valid, no expiry)
- `tokenInfo` (the apiKeyAuthentication extension: the username of the key that signed the request; error 44 without a valid key)
- `getUser`
- `getMusicFolders`
- `getScanStatus` (also reports watchFailures, directories not watched, and scanFailures, files the scanner could not read, #219, and missingSongsKept, songs kept although their files are missing, #270)
- `startScan` (librarians only)
- `getOpenSubsonicExtensions` (no sign-in required)

**Library**
- musicFolderId limits getArtists, getIndexes, getAlbumList, getAlbumList2, getRandomSongs, getSongsByGenre, getStarred, getStarred2, search2 and search3, with their totals, to one folder of getMusicFolders (#267). An unknown id finds nothing. An album with songs in two folders is listed in both and always answered whole.
- `getArtists`, `getArtist`: the list has the artists that albums are by; an artist without an album of their own is answered with the albums they appear on (#263)
- `getAlbum`, `getAlbumList`, `getAlbumList2`
- `getSong`: songs carry artists, albumArtists, genres, displayArtist and displayAlbumArtist, albums carry artists, displayArtist and genres (#265)
- `getIndexes`, `getMusicDirectory`

**Genres**
- `getGenres`, `getSongsByGenre`

**Lists**
- `getRandomSongs` (filters genre, fromYear and toYear; seed for an order that can be paged, as for the album list type random)
- `getStarred`, `getStarred2`
- `getAlbumList2` and `getAlbumList` types: alphabeticalByName, alphabeticalByArtist, newest, random, frequent and recent (the caller's own plays), byYear (fromYear and toYear; reversed when fromYear is greater) and byGenre (genre, case-insensitive). starred (the caller's starred albums, newest star first) and highest (albums with songs the caller rated, by their average rating; setRating rates songs). An unknown type, or a missing fromYear, toYear or genre, gets error 10.

**Lyrics**
- `getLyrics` (the one song with this artist and title, ignoring case; see *Deviations*)
- `getLyricsBySongId` (OpenSubsonic extension songLyrics, version 1: synced with a start per line for LRC text, otherwise unsynchronised)

**Similar and top songs**
- `getSimilarSongs`, `getSimilarSongs2`: the songs that sound most like the seed song, by rhythm, tempo, key, loudness, spectral values and genre; the album and artist of a seed without analysis (see *Deviations*)
- `getSonicSimilarTracks`, `findSonicPath` (OpenSubsonic extension sonicSimilarity, version 1): the same comparison with a similarity of 0 to 1. A path has the start and the end song and gives the similarity to the start; songs without analysis are never between them
- `getTopSongs`: the artist's songs by the caller's play count (see *Deviations*)

**Playback**
- `stream`, `download`
- `getCoverArt`
- `scrobble` (counts plays for the caller; `submission=false` is accepted and not counted; songs that left the library are skipped, #280)
- `getNowPlaying` (the caller's own players only, see *Deviations*)
- `updateNowPlaying` (not in the OpenSubsonic list checked; kept as registered)

**Search**
- `search2`, `search3`

**Playlists**
- `getPlaylists`, `getPlaylist`, `createPlaylist`, `updatePlaylist`, `deletePlaylist` (a song is not added twice, see tinysonicSkippedSongs under *Vendor extensions*; smart playlists are marked readonly)

**Starring**
- `star`, `unstar`

**Personal rating** (0 to 5, separate from stars and from shoes; #140)
- `setRating` (0 removes the rating; songs only, so id must be a song)

**Personal BPM** (one per user and song, separate from the library tempo)
- `setUserBpm` (20 to 300, or 0 removes it; optional deviation from 0 to 300 stores the spread of the taps, an omitted value clears it; optional tap pattern beatsPerBar, tapped, positions and positionDeviations, and from version 2 stepsPerBeat, see the tinysonicUserBpmPattern extension; songs only, so id must be a song)

**Bookmarks** (one per user and song)
- `getBookmarks`, `createBookmark`, `deleteBookmark`

**Play queue** (one per user)
- `getPlayQueue`, `savePlayQueue`
- `getPlayQueueByIndex`, `savePlayQueueByIndex` (OpenSubsonic indexBasedQueue extension)

**tinysonic vendor extensions** (see below)
- `tinysonicLibraryInfo`
- `getLibraryChanges` (extension tinysonicLibraryChanges)
- `tinysonicSkip` (extension tinysonicSkip): records a skip reported by the client; not a play
- `startRadio`, `getRadioSongs` (extension tinysonicRadio): endless radio sessions (#246). startRadio takes type (random, starred for the caller's starred songs and their albums and artists, lessPlayed, similar with id of a seed song, for the 200 songs most like it, similarTempo with id of a seed song with a tempo, or tag with tag from song_tags and value), and optional fromYear, toYear and genre; it returns radio with id. getRadioSongs takes id and count (1 to 50, default 10) and returns radioSongs with song. A song is not repeated until the pool is used up. Songs with recent skips (#250) are drawn less often, and lessPlayed prefers the songs the caller played least (#290). Where the pool allows it, neighbours differ in album and artist, an album has at most 2 songs in any 10, and songs the caller played or skipped within the last hour are held back (#291). A radio expires after six hours without a call, and a caller has at most four open; an expired or unknown id gets error 70.

**Artist and album information** (stubs)
- `getArtistInfo`, `getArtistInfo2`
- `getAlbumInfo`, `getAlbumInfo2`

## Not implemented (35)

These names appear in the OpenSubsonic endpoint list checked for this file, and
tinysonic does not register them. A request for any of them, or any other
unknown `/rest` path, gets HTTP 404 with the Subsonic envelope and error 70
(#193).

- `addChatMessage`
- `changePassword`
- `createInternetRadioStation`
- `createPodcastChannel`
- `createShare`
- `createUser`
- `deleteInternetRadioStation`
- `deletePodcastChannel`
- `deletePodcastEpisode`
- `deleteShare`
- `deleteUser`
- `downloadPodcastEpisode`
- `getAvatar`
- `getCaptions`
- `getChatMessages`
- `getInternetRadioStations`
- `getNewestPodcasts`
- `getPodcastEpisode`
- `getPodcasts`
- `getShares`
- `getTranscodeDecision`
- `getTranscodeStream`
- `getUsers`
- `getVideoInfo`
- `getVideos`
- `hls`
- `jukeboxControl`
- `refreshPodcasts`
- `reportPlayback`
- `search`
- `updateInternetRadioStation`
- `updateShare`
- `updateUser`

## Deviations from the OpenSubsonic description

These follow the decisions in the issues and differ from the endpoint pages.

- `getSimilarSongs2` takes a **song** id as the seed. The description takes an artist id.
- `getNowPlaying` lists only the **caller's** players. The description lists what every user plays.
- `getTopSongs` requires `artist`. The `id` form of the `topSongsByArtistId` extension is not implemented, and songs never played are left out instead of falling back to search order.
- `playerId` in `updateNowPlaying` and `getNowPlaying` is sent back as a string.
- `getLyrics` answers without a value when two or more songs share the artist and title, or when the one song has no lyrics. Lyrics are not searched by any other key.
- `getLyricsBySongId` always gives the language as `und`, and applies the offset of LRC text to the start times instead of sending it.
- `getAlbumList2` and `getAlbumList` answer error 10 for an unknown `type`. Earlier versions listed albums alphabetically instead.
- `getUser` reports `adminRole: true` for a librarian. A librarian may read another account with `username`; anyone else gets error 50 for an account not their own (#190).
- Playlists report `public: false`: they are read by their owner only, and there is no sharing (#190).
- `search2` and `search3` need `query` (error 10 without it). An empty value, or `""`, lists the whole library, paged, which apps use to sync; a query with no letters or digits finds nothing (#195).
- `getCoverArt` without `id` is error 10; an unknown id, or one without a cover, is HTTP 404 with error 70 in the envelope (#193). With `size`, the cover is scaled to 128, 256, 512 or 1024 px on the longer side, rounded up; see the README (#231).

- `stream` with `format`, `maxBitRate` or `timeOffset` is transcoded by ffmpeg when the server has ffmpeg and `[transcoding]` is enabled. A format other than `raw`, `opus` or `mp3`, or a bitrate at or above the file's, gets the original file. `raw` is never transcoded, whatever `maxBitRate` says. `timeOffset` without a format or a lower bitrate sends the original audio from there on, in its own format (#284); AIFF, WavPack, Musepack and Monkey's Audio cannot be cut and are transcoded, or sent whole with `raw`. A transcode that fails before its first output gets error 0 instead of an empty body (#278). A transcode is answered with 503 when `transcoding.max_concurrent` are already running. `estimateContentLength` is ignored on purpose (#249): a transcode's length is not known until it is encoded, and a guessed `Content-Length` would cut the download short or leave the client waiting for bytes that never come.
- `getTranscodeDecision` and `getTranscodeStream` are not implemented; the transcode parameters above are the only negotiation.

## Source and limits

The list above was compiled from the OpenSubsonic endpoint documentation at
https://opensubsonic.netlify.app/docs/endpoints/, read when this file was
written. That page lists 87 endpoint names. The OpenSubsonic site groups them
into categories (Bookmarks, Browsing, Chat, Internet Radio, Jukebox, Lists,
Media Annotation, Media Library Scanning, Media Retrieval, Playlists, Podcast,
Searching, Sharing, System, Transcoding, User Management); this file does not
reproduce those groupings. The implemented list is checked against the code by
`go test`: a registered name that is not in the list is reported.

## Vendor extensions

Advertised by `getOpenSubsonicExtensions`; details in the README.

| Extension | What it adds |
|---|---|
| `tinysonicSmartPlaylists` v1 | Playlists filled by rules, which are edited over `/api/smart-playlists`. `getPlaylists` and `getPlaylist` return them like others with `readonly: true`; changing their songs gets error 50 (#293). |
| `tinysonicSkippedSongs` v1 | `createPlaylist` and `updatePlaylist` do not add a song that is in the playlist already, or twice in one call. The answer is `ok` and lists the ids not added in `tinysonicSkippedSongs`; absent when all were added. `createPlaylist` with `playlistId` keeps a song as often as the playlist held it before (#289). |
| `tinysonicPaging` v1, v2 | Version 2: `seed` (up to 64 characters) on `getRandomSongs` and the album list type `random` gives an order that depends only on the seed, so `offset` works there (#286). `size` (max 500) / `offset` on every list endpoint and nested list; aliases on `getSongsByGenre`, `search2/3`, `getStarred(2)` (standard parameters win); `X-Total-Count` or `X-Total-Count-Artist`/`-Album`/`-Song` on every response; `HEAD` returns the headers only; stable order with id as tie-breaker. |
| `tinysonicLibraryInfo` v1 | Endpoint `tinysonicLibraryInfo`: `artists`, `albums`, `songs`, `duration`, `lastModified` (last library change). |
| `tinysonicMinimal` v1 | `Prefer: tinysonic-minimal` removes optional derivable fields. Song: `parent` (kept in folder browsing), `isVideo`, `type`, `coverArt`, `path`, `suffix`. Album: `title`, `coverArt`. Artist: `coverArt`. Response header `Preference-Applied: tinysonic-minimal`; `Vary: Prefer` on all JSON responses. |
| `tinysonicLibraryChanges` v1 | Endpoint `getLibraryChanges?since=<ms>`: ids of artists, albums, songs, playlists and starred items changed since `since` (`{id, updated}`), and `deleted` tombstones (`{type, id, deleted}`), kept 90 days. `full: true` when `since` is missing or older than the floor, or the library was reset. `size` and `cursor` page one snapshot. Playlists and starred items are per account. `serverTime` lags the clock by 2 s. |
| `userRating` (songs) | The caller's own star rating, 1 to 5, set with `setRating`. Absent when unrated. It is personal and not shared; it is not the dancing shoes value, which stays on DanceBrainz. |
| `userBpm` (songs) | The caller's own tapped tempo, 20 to 300, set with `setUserBpm`. Absent when none is stored. It is personal and not shared; the library's `bpm` still comes from tags and analysis. |
| `userBpmDeviation` (songs) | The spread of the taps behind `userBpm`, in BPM, set with `setUserBpm?deviation=`. Absent when no spread was stored. It is personal and not shared; kept in minimal mode. |
| `userBpmPattern` (songs) | The bar shape of the taps behind `userBpm`, set with `setUserBpm` and the four pattern parameters together: `beatsPerBar` (2 to 12), `tapped` (ascending steps, starting with 1), `positions` and `positionDeviations` (one each per tapped step after the first). With `stepsPerBeat` 2 it also carries `stepsPerBeat`: 2. Absent when none is stored. It is personal and not shared; kept in minimal mode. |
| `tinysonicMeter` v1 | `tinysonicMeter` on songs: the text of the `METER` / `TIME_SIGNATURE` / `TIMESIGNATURE` tag, e.g. `3/4`. Kept in minimal mode. |
| `tinysonicTempo` v1 | `tinysonicTempo` on songs, each key only when known: `confidence` (0–1, of a calculated `bpm`), `barsPerMin`, `barPulses`. Ignore unknown keys; new ones raise the version. Kept in minimal mode. |
| `tinysonicSongTags` v1 | `tinysonicTags` on songs, when `song_tags` is configured. |
| `tinysonicUserBpmPattern` v1, v2 | `setUserBpm` takes the optional tap pattern (`beatsPerBar`, `tapped`, `positions`, `positionDeviations`) and songs carry it as `userBpmPattern`. Version 2 adds `stepsPerBeat` (1 or 2), so `tapped` can name half beats (#230). |
| `tinysonicStreamUrl` v1 | `GET /api/stream-url?id=` (session or device grant) returns a signed `/rest/stream.view` link for one song, valid 2 hours. Accepted only on `stream` and `download`. |
| `tinysonicRadio` v1, v2 | `startRadio` and `getRadioSongs`: endless radio sessions that do not repeat a song until the pool is used up, and draw songs with recent skips less often. See *Vendor extensions* above for the types (#246). |
| `tinysonicSkip` v1 | Endpoint `tinysonicSkip?id=&time=`: records that the caller skipped a song (`time` in ms, optional, as `scrobble` takes it). The client sends it in playlist mode only and decides what counts as a skip. A skip changes no play count. Songs carry the caller's `tinysonicSkipCount`. Endless selection (#246) weights songs by their recent skip rate (skips and plays of the last 90 days). |
| `tinysonicPlayDetails` v1 | `scrobble` takes `tinysonicListened` (ms the song was played, one per `id`) and `tinysonicSource` (`radio`, `playlist`, `album`, `artist`, `search`, `random` or `other`; one for all songs, or one per `id`). Both are optional and stored with the play; a missing or invalid value means unknown (#279). |
| `transcodeOffset` v1 | `stream` takes `timeOffset` (seconds), with `format` (`opus` or `mp3`) and `maxBitRate` (kbps, 32–320) to serve an ffmpeg transcode, e.g. to seek in a track that is still arriving. Without `format` or a lower `maxBitRate`, and with `format=raw`, the original is cut at the offset and keeps its quality. Advertised only when `[transcoding]` is enabled. Transcodes have no length and no byte ranges; the song's metadata still describes the original. |
| `tinysonicDeviceGrant` v1 | Our apps sign in with a short code (RFC 8628) and get DPoP-bound tokens: `/api/device/authorize`, `approve`, `token`, `refresh`, `revoke`. The access token is sent as `Authorization: DPoP` with a proof from the same key, valid 15 minutes, for `/rest/*` and `/api/*`. Subsonic clients do not use it. |
