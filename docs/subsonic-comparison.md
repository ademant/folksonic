# Go Subsonic server comparison

Compared: folksonic (this repo), sentriz/gonic, juho05/crossonic-server,
streamline-hq/streamline-subsonic-ext, guregu/intertube, immerle/immerle,
limcrfudeag51/playtrail, raloonsoc/sonora, asatyr2018/hexsonic,
f1ammetta/soncore. slarty/pafs could not be fetched (HTTP 404), so it is
not in the tables.

Sources: the project READMEs, the endpoint or router lists each project
publishes, and go.mod where noted. The code was not compared line by line.
"not stated" means the item was not found in the sources read.

## Overview

| | folksonic | gonic | crossonic | streamline | intertube | immerle | playtrail | sonora | hexsonic | soncore |
|---|---|---|---|---|---|---|---|---|---|---|
| Kind | standalone server | standalone server | standalone server | extension (WebAssembly) in Streamline | hosted locker (AWS Lambda) | standalone server with apps | listening-history server (client of Navidrome) | standalone server | multi-user platform (Docker Compose) | standalone server |
| Subsonic server? | yes | yes | yes | yes | no | yes | no | yes | yes, `/rest` prefix | yes |
| Licence | MIT | GPL-3.0 | AGPL-3.0 | GPL-3.0 | BSD-2-Clause | AGPL-3.0 | AGPL-3.0 | AGPL-3.0 | MPL-2.0 | AGPL-3.0 |
| Database | SQLite (FTS5) | not stated | PostgreSQL (from go.mod) | Streamline's own | DynamoDB | SQLite or PostgreSQL | SQLite | PostgreSQL | PostgreSQL, plus Valkey/Redis | SQLite |
| Go version | see go.mod | not stated | 1.25.0 | per go.mod (not read) | not stated | 1.26.9 (toolchain 1.27.5) | 1.27.5 | 1.26.4 | 1.22 | 1.26.0 |
| Config | TOML, `tinysonic config` CLI | env, flags, file, web UI | on external site | Streamline's config | config.toml | `.env` file | env vars | env vars | env vars in `.env` | env vars |

## Features

| | folksonic | gonic | crossonic | streamline | intertube | immerle | playtrail | sonora | hexsonic | soncore |
|---|---|---|---|---|---|---|---|---|---|---|
| Podcasts | no | yes | yes | no | not stated | yes | not stated | no | not stated | no |
| Internet radio | no | listed in endpoints | yes, per user | admin-managed list | not stated | yes, curated per country | no | yes, per user | not stated | yes, per account |
| Jukebox | no | yes (mpv) | yes | no | not stated | not stated | no | no | beta mode listed | no (idle status) |
| Transcoding | ffmpeg, `transcodeOffset` | ffmpeg | mp3, opus, vorbis, hls | mp3, opus, aac | not stated | yes (ffmpeg) | no | opus, aac, mp3 | background derived formats | yes, on request |
| Shares | no | no | yes | yes, with expiry | not stated | public links | no | yes | public or private per item | no |
| Multi-user | yes: passkeys, SSO, invitations | yes: per-user transcoding, playlists | yes: per-library access | per account | not stated | yes: roles, social | yes: per-person history | yes: admin flag, upload role | yes: roles, invites, OIDC | yes: separate history and Last.fm |
| Scrobbling | own server only | Last.fm, ListenBrainz | ListenBrainz | yes | not stated | ListenBrainz, Last.fm | ingests from others | own history | not stated | Last.fm only |
| Playlists | database, per user | `.m3u` files | database, per user | yes, mosaic covers | not stated | yes, collaborative | no | yes | queue only | yes, auto-maintained mixes |
| Scanning | yes, watcher and rescans | yes, with watcher | incremental | Streamline's rescan | n/a (upload) | not stated | n/a | polling watcher (30 s) | upload-driven | yes, analyses every track |
| Special features | skip tracking (`tinysonicSkip`) | none | MusicBrainz IDs, replay gain | MusicBrainz add | none | discovery, federation, crossfade | Last.fm and Spotify import, yearly recap | ReplayGain, Chromaprint duplicates, wrapped | recommendations, analytics | sonic similarity (CLAP), acoustic map |

## OpenSubsonic extensions advertised

| Project | Extensions |
|---|---|
| folksonic | `tinysonicSkip`, `transcodeOffset` (when enabled), and others |
| gonic | `transcoding`, `formPost`, `songLyrics`, `topSongsByArtistId`, and others |
| crossonic | formPost, transcodeOffset, songLyrics (unsynced only), apikeyauth |
| streamline | formPost, songLyrics, transcodeOffset, indexBasedQueue, streamlineMusic |
| intertube | none advertised |
| immerle | not stated |
| playtrail | not applicable (not a server) |
| sonora | structuredLyrics, songLyrics, artistImageUrl, formPost |
| hexsonic | not stated |
| soncore | formPost, sonicSimilarity |

## Endpoints

Counts were taken from each project's endpoint list or router. Folksonic:
57 implemented names. Gonic: 63 registered names. Sonora states 68 in its
README. Streamline, intertube, immerle and hexsonic: no full list was
available. Soncore's list was read from its API docs.

Endpoints gonic registers that folksonic does not implement:
getPodcasts, getNewestPodcasts, createPodcastChannel, refreshPodcasts,
deletePodcastChannel, deletePodcastEpisode, downloadPodcastEpisode,
getInternetRadioStations, createInternetRadioStation,
updateInternetRadioStation, deleteInternetRadioStation, jukeboxControl,
getTranscodeDecision, getTranscodeStream, getAvatar.

Endpoints folksonic implements that gonic does not:
getAlbumInfo, getLibraryChanges, getPlayQueueByIndex,
savePlayQueueByIndex, setUserBpm, tinysonicLibraryInfo, tinysonicSkip,
tokenInfo, updateNowPlaying.

Endpoints crossonic lists that folksonic does not implement: the podcast,
internet radio, jukebox, share and user-management families. Its
Crossonic-specific calls (connectListenBrainz, getRecap, getAppearsOn and
others) have no folksonic equivalent.

Soncore lists internet radio as Subsonic CRUD calls, and Sonora does too.
The Icecast plan for folksonic differs from both (see Planned direction).

## Where folksonic stands

- Browsing, search, playlists, stars and ratings match the other projects.
- `tinysonicSkip` and skip-weighted selection appear in none of the other
  nine projects.
- Passkeys, SSO and device pairing are not described by the others.
- Missing compared with the others: podcasts (gonic, crossonic, immerle),
  Subsonic internet radio (gonic, crossonic, streamline, sonora, soncore,
  immerle), jukebox (gonic, crossonic), shares (crossonic, streamline,
  sonora, immerle), and server-side scrobbling to external services
  (gonic, crossonic, immerle, sonora's own history, soncore).
- Sonic similarity (soncore) and recommendations (hexsonic, immerle) are
  features folksonic does not have.

## Planned direction

Internet radio will not be a Subsonic feature. The plan is an Icecast
station list read from the config file, exposed through
`getInternetRadioStations` with no create, update or delete calls. This
is a proposal only; no issue has been opened.

## Licences

Copying code between projects with different licences has obligations.
Folksonic is MIT. Gonic and streamline are GPL-3.0. Crossonic, immerle,
playtrail, sonora and soncore are AGPL-3.0. Hexsonic is MPL-2.0 and
intertube is BSD-2-Clause. Any borrowed logic should be reimplemented
from the Subsonic specification rather than copied.

## Not Subsonic servers

- playtrail is a listening-history server. It connects to Navidrome as a
  Subsonic client and does not serve the Subsonic API.
- intertube is a hosted locker, and its README does not list endpoints.
  Its router was not found in the sources read.
- immerle and hexsonic describe Subsonic or `/rest` compatibility, but no
  endpoint list was found, so they are not in the endpoint comparison.

## Limits

- slarty/pafs returned HTTP 404 and is not in the comparison. The URL
  may be wrong, or the repo may be private.
- Intertube's README names no endpoints, and its router was not found.
- Streamline's docs list only some endpoints. Its code files would give
  the full list.
- Immerle's endpoint docs are on a different host and were not fetched.
- Sonora's router and internal source were not read. Its endpoint list
  is from the README.
- Hexsonic and immerle are young projects with 1 to 43 stars, so their
  claims are less tested than those of the older projects.
- Licence names come from the fetched pages, not from the LICENSE files.
- Gonic's list was taken from its router, not from a running server.
