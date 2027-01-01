# Folksonic

Folksonic is a self-hosted [Subsonic](http://www.subsonic.org/pages/api.jsp) and
OpenSubsonic-compatible music server written in **pure Go** (no cgo). Its
server binary is `tinysonic`. Point it at your music library and Android or
other Subsonic clients can browse and stream it. Folksonic adds multi-user
accounts and extensible metadata, including configurable file tags and
versioned vendor extensions.

This is a pure-Go port of [smolsonic](https://github.com/tsirysndr/smolsonic).
Same TOML config, same SQLite schema, same Subsonic endpoints — no C
dependencies, so `CGO_ENABLED=0 go build` produces a fully static binary you can
drop on any Linux/macOS/Windows host. The one library added for the public
Impressum page is [goldmark](https://github.com/yuin/goldmark), also pure Go. Sized
covers use [golang.org/x/image](https://pkg.go.dev/golang.org/x/image) for decoding
and scaling, also pure Go.

## Names

The project has three names. Each one is used for one thing:

| Name | Where you meet it |
| --- | --- |
| **Folksonic** | The project and this repository (`github.com/ademant/folksonic`), this documentation, and the default source link on the public pages (`[site] repository`). |
| **tinysonic** | The server program (`tinysonic`), its command line and log messages, the vendor extensions that clients see (`tinysonicPaging`, `tinysonicAnalysis`, …), the systemd unit `tinysonic.service`, and the `/etc/tinysonic` and `/var/lib/tinysonic` paths in the deployment examples. |
| **smolsonic** | The default config file name (`smolsonic.toml`), the default database name (`smolsonic.db`) and `smolsonic.example.toml`. These defaults are kept so existing installs keep working; set `--config` and `database_path` to use other names. |

The Go module path is `github.com/tsirysndr/tinysonic`, not this repository's
address. It comes from the upstream project
[tsirysndr/tinysonic](https://github.com/tsirysndr/tinysonic), which this code is
based on, and the module path is kept so the code keeps building as it is. Two
things follow:

- `go install github.com/tsirysndr/tinysonic/cmd/tinysonic@latest` installs the
  upstream project, not this one. Build from a clone of this repository instead,
  as in [Install](#install).
- Import paths inside this repository are `github.com/tsirysndr/tinysonic/…`.

## Features

- One binary, one TOML file, one SQLite database. No external services.
  [ffmpeg](https://ffmpeg.org/) is an optional runtime dependency for BPM
  calculation and loudness analysis, and
  [folksentia](https://github.com/ademant/folksentia) is an optional analysis
  tool (beats, key, loudness, silence, waveform, fingerprint, onsets, rhythm,
  spectral). See
  [Track analysis](#track-analysis).
- Built on Go's `net/http` with [ncruces/go-sqlite3](https://pkg.go.dev/github.com/ncruces/go-sqlite3)
  (SQLite compiled to WebAssembly, no cgo, FTS5 enabled).
- Library scanner powered by [dhowden/tag](https://pkg.go.dev/github.com/dhowden/tag)
  — extracts ID3/Vorbis/MP4 tags and embedded cover art from `mp3`, `flac`,
  `ogg`, `opus`, `m4a`, `wav`, and more.
- Duration + bitrate probed per format with pure-Go decoders
  ([tcolgate/mp3](https://pkg.go.dev/github.com/tcolgate/mp3),
  [mewkiz/flac](https://pkg.go.dev/github.com/mewkiz/flac),
  [abema/go-mp4](https://pkg.go.dev/github.com/abema/go-mp4),
  [go-audio/wav](https://pkg.go.dev/github.com/go-audio/wav),
  inline OGG container parser for Vorbis + Opus).
- Falls back to `cover`, `folder`, `front` or `album` as `.jpg` or `.png` in the
  song's folder, whatever the case (`Folder.jpg`); the first in this order wins,
  and an embedded picture wins over all. A folder cover added, replaced or
  removed later is noticed by the scan and the watcher (#264). A cover, embedded
  or in the folder, is used only when it is a JPEG, PNG, GIF, BMP, TIFF or WebP
  image (by its content, not its name) of at most 16 MiB, and a folder cover only
  when it is a regular file. Covers are written through a temporary file and a
  rename.
- `getCoverArt` with `size` returns a scaled copy (#231). The size is rounded up
  to 128, 256, 512 or 1024 px on the longer side, keeping the aspect ratio. No
  size, a size above 1024, or a cover that is already no larger than the step is
  served unchanged; nothing is enlarged. Copies are made on the first request
  and kept in `sized/` under `covers_dir`, one per cover and step, and a changed
  cover is resized again. Output is JPEG (quality 85), or PNG when the cover has
  transparent pixels. Covers over 25 million pixels are not resized. Covers carry
  an ETag, so a client that sends `If-None-Match` gets `304 Not Modified`.
  Lyrics over 256 KiB are not stored (#198).
- A file is read again when its size, its modification time (in milliseconds) or,
  on Linux, its change time (ctime) differs. An edit by a tag editor that puts
  the modification time back is noticed too (#198, #283). After a recursive
  `chown` or a restored backup, one scan reads every file again.
- A song keeps its ID when its file is renamed, moved or retagged, even all at
  once, so stars, playlists, play counts and analysis stay with it (#282). Files
  are recognised by a hash of their audio without the tags (FLAC, MP3, M4A, WAV,
  Ogg Vorbis and Opus), calculated in the background, and by size and
  modification time where there is no hash. A copy is a new song. This also
  holds when the whole music folder moves and `music_dirs` is changed with it.
- Correcting an album's or artist's name moves its stars to the new name and
  removes the empty entry (#262).
- **Albums** are grouped by album artist and title (#271). Without an album
  artist, or with one that only repeats the artist, the songs of one folder and
  year are one album, by "Various Artists" when the artists differ; the
  compilation tag does the same across folders. Different years do not split an
  album, different MusicBrainz releases do. The result does not depend on the
  order in which files are read.
- **Several artists and genres** per song (#265): repeated Vorbis comments, ID3
  and MP4 fields with several values, and the `ARTISTS`/`ALBUMARTISTS` tags.
  `artist` and `genre` hold the first value, `artists`, `albumArtists` and
  `genres` all of them, and a song is found under each. Values are never split at
  `/`, `;` or `&`. `getArtists` lists the artists that albums are by; an artist
  without one shows the albums they appear on (#263).
- **Search** ignores accents, and finds names in Cyrillic and Greek and letters such as
  ß, æ, ø and ł by their Latin spelling: `kino` finds Кино, `strauss` finds Strauß
  (#266).
- **Several music folders** can be browsed one by one: `getMusicFolders` lists them
  and `musicFolderId` limits lists and search to one. This is a filter, not access
  control (#267).
- Stable IDs with SHA-256 (32 hex characters): `ar-…` derived from the name,
  `so-…` from the path at which a song was first found, `al-…` from the album's
  artist and title when it was first found. Songs and albums keep their ID when
  that changes, so re-scans are idempotent and clients keep their bookmarks. Changing the scheme clears the library once; the next scan rebuilds
  it, and starred items and playlist entries are removed. The current scheme is
  recorded in the `settings` table under `id_scheme`.
- HTTP `Range` support for proper seeking (via `http.ServeContent`).
- Subsonic clients sign in with an **API key** (`apiKey` or `X-Api-Key`).
  Password sign-in (`u` with `p=…` or `p=enc:<hex>`) is off by default and
  answers error 42; set `legacy_password_auth = true` for clients that cannot
  use a key. Subsonic token auth (`t` with `s`) is not supported and answers
  error 41.
- CORS is permissive — works directly from web clients. Preflights allow the API methods (GET, HEAD, POST, PUT, DELETE) and the `Authorization`, `X-Api-Key` and `DPoP` headers. Browsers can read `X-Pairing-Link` and `Retry-After`. An OPTIONS on an API route answers with that route's `Allow` header (#220).

## Install

Requires Go 1.27.5 or newer, the version in `go.mod`. Build from a clone of this
repository (see [Names](#names) for why `go install` from the module path does
not build this project):

```sh
git clone https://github.com/ademant/folksonic
cd folksonic
go build -o tinysonic ./cmd/tinysonic
```

For a fully static binary (handy for containers):

```sh
CGO_ENABLED=0 go build -o tinysonic ./cmd/tinysonic
```

Release tarballs, `.deb`, `.rpm` and `.apk` packages for linux amd64 and arm64
are attached to each tagged release. The tarball installs on any systemd
distribution without a package manager:

```sh
tar xzf tinysonic_<version>_linux_amd64.tar.gz
cd tinysonic_<version>_linux_amd64
sudo ./install.sh
```

The `.deb` asks for the music folders, the public address, the port and whether
a reverse proxy on the machine forwards to it. Each question shows a detected
default: the machine's name (https when a Let's Encrypt certificate exists for
it), the next free port from 4533, and common library folders that hold audio.
The package and the installer create the `tinysonic` service user, keep an
existing `/etc/tinysonic/tinysonic.toml`, and never start the service. Check the
config with `tinysonic config check -c /etc/tinysonic/tinysonic.toml`, create the
first account, then run `systemctl enable --now tinysonic`.

`install.sh` asks the same questions on a terminal. For a scripted install set
`TINYSONIC_MUSIC_DIRS`, `TINYSONIC_BASE_URL`, `TINYSONIC_PORT` and
`TINYSONIC_PROXY` (`yes` or `no`) instead; without a terminal and without those
variables it installs the template for you to edit.

For several servers, `deploy/ansible/` holds a role that installs the release
archive, writes the config (asking for missing values), and enables the service
only when `tinysonic config check` passes:

```sh
ansible-playbook -i inventory.ini deploy/ansible/site.yml -e tinysonic_music_dirs=/srv/music
```

## Quick start

```sh
# 1. Create a config from the example
cp smolsonic.example.toml smolsonic.toml
$EDITOR smolsonic.toml      # set music_dirs

# 2. Run
./tinysonic --config smolsonic.toml
```

On first start tinysonic scans `music_dirs`, creates the SQLite database
(`database_path`, default `smolsonic.db`) and listens on port 4533.

Create the first account, either in the config (`username` and `password`
create a librarian when the database has no users yet), or with the CLI:

```sh
./tinysonic user add --librarian -c smolsonic.toml admin
```

Plain HTTP is refused by default (`require_https`), except from the server
itself. From another device, either serve HTTPS with a certificate from
`./tinysonic cert` (see [Running over HTTPS](#running-over-https)), or, on a
trusted test network only, set `require_https = false`.

Subsonic clients sign in with an API key rather than the password. Create one
on the account page (`/account`), or pair the app with the QR code shown there.

## Configuration

`smolsonic.toml` (the common keys; the table below lists every key):

```toml
music_dirs       = ["/path/to/your/music", "/mnt/nas/albums"]   # required

# Optional. When both are set and no users exist yet, they create the first
# admin account. After that, manage users with `tinysonic user …`.
username          = "admin"
password          = "changeme"

# Optional — defaults shown
port              = 4533
host              = "0.0.0.0"
database_path     = "smolsonic.db"
covers_dir        = "covers"

# Public address clients reach the server at. Required for passkeys and for
# QR-code pairing. Must be HTTPS when served beyond localhost.
base_url          = "https://music.example.com"

# Let anyone create an account. New accounts stay pending until an
# administrator approves them with `tinysonic user approve`. Off by default.
allow_registration = false
```

Configuration is checked at startup:

- **Unknown keys are an error**, so a typo cannot silently disable a setting.
- **Relative paths** (`music_dirs`, `database_path`, `covers_dir`) resolve from
  the directory containing the config file, not from the working directory.
  Use absolute paths if you start tinysonic from elsewhere.
- **Loose permissions** on the config file produce a warning, because it can
  hold a password. Fix with `chmod 600 smolsonic.toml`.
- Changes take effect after a restart. There are no environment variable
  overrides.

| Key                  | Purpose                                                              |
| -------------------- | -------------------------------------------------------------------- |
| `music_dirs`         | Library roots, each walked recursively. `music_dir = "…"` is accepted as a one-entry list. Symlinks are followed only while they lead to somewhere inside the same root: a link out of it (to a file or a directory) is skipped with a warning, and songs are streamed only from inside the roots (#177). To include a folder elsewhere, add it as a root of its own. A root may itself be a symlink. |
| `username`/`password`| Optional bootstrap librarian, imported once when the database has no users. |
| `port`               | TCP port to bind.                                                    |
| `host`               | Interface to bind (use `127.0.0.1` to keep it local).                |
| `database_path`      | Path to the SQLite file. Created if missing. Holds users and keys.   |
| `covers_dir`         | Where extracted album art is cached. Covers no song uses any more are removed after a scan. |
| `base_url`           | Public URL clients use. Embedded in pairing QR codes, signed stream links and the device flow; host is the passkey RP ID, and plain-HTTP browser requests are redirected to it. Without it those addresses take the request's `Host` header, which the client controls, and the server warns at startup (#183). |
| `base_path`         | URL prefix to serve under, such as `/folksonic`. Empty (default) serves from the root. See [Serving under a subpath](#serving-under-a-subpath). |
| `allow_registration` | Enables `POST /api/register` without an invitation code. Default `false`. Invitation codes work either way. A taken username is answered with 409 `username_taken`; registration attempts count against the per-address sign-in limits, so probing names or invitation codes is slowed and then refused with 429 (#190). |
| `song_tags`          | File tags exposed on songs, such as `["DANCE", "USE"]`. Only these names are read. Each song then carries `tinysonicTags`, and the `tinysonicSongTags` extension is advertised. Default empty. |
| `scan_exclude`       | Files and folders left out of the library, as glob patterns such as `["samples", "x/live", "*-demo.*"]`. See [Leaving files out](#leaving-files-out). Default empty. |
| `scan_hidden`        | Index files and folders whose name starts with a dot. Default `false`. |
| `music_dir_names`    | Names clients show for the music folders, as a table at the end of the file: `[music_dir_names]` with lines such as `"/mnt/nas/albums" = "Albums"`. Without one, a folder is named after its directory. A folder keeps its ID when `music_dirs` is reordered (#267). |
| `scan_interval`      | Scan again this long after the last scan ended, such as `"6h"`; at least `"5m"`. For music on a network drive, whose changes the file watcher does not see. A scan or analysis job that runs is waited for. Default `"0"`: only at startup, on request and through the watcher (#275). |
| `ffmpeg_path`        | ffmpeg binary for BPM calculation and the `ffmpeg` analysis tool. Default: `ffmpeg` on `PATH`. Without ffmpeg, BPM calculation is unavailable and everything else works. |
| `[analysis]` table   | Assigns analysis features (`bpm`, `beats`, `key`, `loudness`, `silence`, `waveform`, `fingerprint`, `onsets`, `rhythm`, `spectral`) to tools, with `[analysis.tools.<name>]` entries (`command`, `timeout`). Without the table, only BPM is calculated, by hand from the library page. See [Track analysis](#track-analysis). |
| `ignored_articles`   | Leading words skipped when indexing and sorting artists in `getArtists`/`getIndexes`, separated by spaces, and announced as `ignoredArticles`. An article ending in `'` (`L'`) matches without a following space. Default `"The El La Las Le Les Los Il L' An A Die Das Ein"`; `""` disables it. |
| `log_level`          | Minimum level written to the log: `debug`, `info` (default), `warn` or `error`. `--log-level` overrides it. See [Logging](#logging). |
| `max_streams`        | Audio streams (`stream`, `download`) served at once, across all accounts. Default 64; `0` disables the cap. A stream over the cap gets HTTP 503 with `Retry-After`. |
| `max_streams_per_user` | Streams one account may hold at once. Default 8; `0` disables the cap. |
| `transcoding.enabled` | Serve lower bitrates and other formats on request (`stream` with `maxBitRate`, `format` or `timeOffset`, #245). Default `true`. Needs ffmpeg (`ffmpeg_path`); without it the original is served. `maxBitRate` is a limit: MP3 rounds down to the next bitrate it has (#277). Transcodes are stereo or mono; surround is mixed down. `timeOffset` alone, or with `format=raw`, cuts the original without encoding it again (FLAC, MP3, Ogg, Opus, M4A, AAC, WAV and WMA; #284). Other formats are transcoded, and with `raw` sent whole. |
| `transcoding.formats` | Output formats a client may ask for: `opus` (Ogg, preferred when only a bitrate is given) and `mp3`. Default both. Any other format gets the original. |
| `transcoding.max_concurrent` | Transcodes running at once, 1–16. Default 2. A transcode over the cap gets HTTP 503 with `Retry-After`. Each transcode also counts against `max_streams`. |
| `transcoding.cache_max_mb` | Keep finished transcodes up to this size, in MiB, and serve them again without ffmpeg, with a length and byte ranges. Over it, those not played for longest are removed. Default `0`: none are kept. See [Transcode cache](#transcode-cache). |
| `transcoding.cache_dir` | Where they are kept. Default `transcodes`, resolved like the other relative paths; with the systemd unit set an absolute path under `/var/lib/tinysonic`. |
| `db_cache_mb`        | SQLite page cache per database connection, in MiB. Default 4; at least 1. Hot pages are also held by the memory map and the OS cache, so a small value costs little speed. Raise it for a large library on a host with spare memory. |
| `legacy_password_auth` | Allow Subsonic clients to sign in with `u`/`p` on every request. Default `false` (since #175): Subsonic calls need an API key (or a session), and `u`/`p` gets error 42. Set `true` for clients that cannot use an API key; the startup log warns that the password then travels in every request URL. |
| `trusted_proxies`    | Addresses (IPs or CIDR ranges) of reverse proxies whose `X-Forwarded-For` is believed. Empty by default: the connecting address is the client. See [Sign-in limits](#sign-in-limits). |
| `api_key_ttl_days`   | Lifetime of an API key, in days (1–3650). Default 365. Every key expires; a key in use within its last 30 days is renewed to a full lifetime. A request can ask for a shorter `expires_days`, never a longer one. |
| `api_key_idle_days`  | A key unused for this many days is revoked (1–3650). Default 180. Revoked keys are logged as `api key revoked: idle`. |
| `analysis_upload_max_mb` | Largest upload to `POST /api/analysis/results`, in MiB after decompression (1–4096). Default 64. See [Analysis over the API](#analysis-over-the-api). |
| `require_https`      | Refuse plain HTTP on every endpoint. Default on, for a LAN install too. Set `false` only on a trusted test network. See [Running over HTTPS](#running-over-https). |
| `tls_cert`, `tls_key` | PEM certificate and private key: serve HTTPS directly, without a proxy. Both or neither. `tinysonic cert` makes them. When set, the server accepts only HTTPS. |
| `[site]` table       | Public description: `name`, `description`, `contact` (email or URL), `repository` (default `https://github.com/ademant/folksonic`), `impressum_file` (a Markdown file), `lang` (page language, default `en`) and `impressum_lang` (default `lang`). Empty fields are not shown. See [Public pages](#public-pages). |
| `[oidc]` table       | Optional single sign-on with an OpenID Connect provider: `issuer`, `client_id` and optional `client_secret`. Needs `base_url`. See [Single sign-on](#single-sign-on). Off unless `issuer` is set. |

### Transcode cache

With `cache_max_mb` set, a transcode of a whole song is written to `cache_dir`
while it is sent (#268):

- A song asked for again in the same format and bitrate comes from the file, so
  it starts at once, can be seeked and takes no transcode slot.
- Requests for a transcode that is still running read along with it, in one
  slot. Until it is complete there is no length and no byte range.
- It runs on when the client leaves, and is kept. Such a transcode ends early when
  another one needs its slot.
- A failed or ended transcode is not kept. If it fails on the way, the
  connection is aborted, so a client does not take the part for the whole.
- A changed file is transcoded again. Transcodes with `timeOffset` are not kept.

The size counts finished files only; the running ones come on top. Files being
sent are not removed. The directory can be emptied while the server is stopped.

## Roles

There are two roles:

- **`librarian`** runs the library: the library page (`/library`, linked from
  the account page) and the `/api/library/*` endpoints (statistics, rescans, BPM
  calculation, analysis runs, lists of failed files and cancelling jobs). It can
  start a rescan over Subsonic (`startScan`) and grant an API key the right to
  import analysis results (see [Analysis over the API](#analysis-over-the-api)).
- **`user`** has no extra rights. Stars, playlists and API keys belong to each
  account.

Account administration is CLI-only, because it needs shell access to the
server: creating, approving, disabling, renaming and removing accounts,
changing roles, setting passwords, revoking a user's API keys, issuing invites
and pairing. Pending registrations are approved
with `tinysonic user approve` and rejected with `tinysonic user remove`. The
API has no endpoint for either. Subsonic `getUser` reports `adminRole` as
true for librarians and false for everyone else (#190), as clients use it to
show administration. A librarian may also read another account with
`username`; anyone else asking about another account gets error 50, an
unknown user error 70.

## CLI

```
tinysonic [--config FILE] [--no-scan] [--no-watch] [--confirm-removals] [--log-level LEVEL]
                                                      run the server

tinysonic config get|set|add|remove|check [-c FILE] KEY [VALUE]
                                                      read or change one plain setting, or music_dirs
                                                      (add/remove PATH); secrets are edited by hand,
                                                      changes take effect after a restart

tinysonic user add [-c FILE] [--librarian] <username>  create an active account (prompts for password)
tinysonic user list [-c FILE]                         list accounts: role, status and sign-in methods
                                                      (password yes/no, passkeys, OIDC identities,
                                                      active API keys)
tinysonic user approve [-c FILE] <username>           activate a pending account
tinysonic user disable|enable [-c FILE] <username>
tinysonic user set-password [-c FILE] <username>      new password; ends the account's sessions (API keys stay)
tinysonic user set-role [-c FILE] <username> user|librarian
                                                      change the role; applies to the next request
tinysonic user rename [-c FILE] <old> <new>           rename an account; playlists, stars, keys and
                                                      passkeys stay. Apps that sign in with the old
                                                      username must be updated
tinysonic user keys [-c FILE] <username>              list the account's API keys, revoked ones included
tinysonic user revoke-key [-c FILE] <username> <id>   revoke one of them (e.g. after a lost phone)
tinysonic user remove [-c FILE] <username>

tinysonic invite create [-c FILE] [--expires 7d] [--librarian] [--note TEXT] [--username NAME]
                                                      print a single-use invitation code; --username
                                                      binds it to one name, for a passkey-only account
tinysonic invite list [-c FILE]                       list invites and their state (never the codes)
tinysonic invite revoke [-c FILE] <id>                withdraw an unused invite

tinysonic pair [-c FILE] --user <username>            print a pairing QR code (valid 15 min, single use)
tinysonic device list [-c FILE] --user <username>     list the account's paired devices
tinysonic device remove [-c FILE] --user <username> <id>   remove one; its next request fails

tinysonic stream rotate [-c FILE]                     new key for signed stream URLs; links made with the old key stop within a minute

tinysonic cert [-c FILE] [--dir DIR] [--force]        make a self-signed certificate for the host in base_url (10 years, mode 0600 key)
tinysonic cert fingerprint [-c FILE]                  print the pin (sha256/…) of tls_cert, to confirm in the app

tinysonic analysis pending [-c FILE]                  analyse what has no result yet, or one of an older version (as after a scan)
tinysonic analysis recalc [-c FILE] [-features key,beats] (-all | <song id>…)
                                                      run the assigned tools again, even for unchanged files
tinysonic analysis export [-c FILE] [-features …] (-all | -pending | <song id>…) -out jobs.json
                                                      write a folksentia job list for an offline run
tinysonic analysis import [-c FILE] [-dry-run] [-size-only] results.jsonl
                                                      store folksentia's results from an offline run
tinysonic analysis tempo [-c FILE] [-tsv] [-summary]   list every song's stored tempo and count how BPM relates to the pulse (read-only)
```

Account commands work directly on the database, so run them on the server
host. `-c` is short for `--config`. Without it, the commands and the server read
`smolsonic.toml` in the working directory. When stdin is not a terminal, the password is read from one line of stdin.

### Invitations

An invitation code lets one person create their own account, without
`allow_registration` and without approval:

```
$ tinysonic invite create --note "for Anna" -c /etc/tinysonic/tinysonic.toml
invite 3 (user), valid until 2026-11-10T09:00:00Z, single use
inv-7KQ2-M9XD-4TPA-HR3C
https://music.example.com/folksonic/login#invite=inv-7KQ2-M9XD-4TPA-HR3C
```

The link opens the sign-in page with the registration form filled in. The code
is in the fragment (`#invite=`), which the browser does not send, so it never
appears in a server or proxy log. The
account is active as soon as it is created, with the invite's role (`--librarian`
for a librarian).

An invite can be redeemed in two ways. With a password, the account keeps that
password. Without one, the user creates a passkey, and the account is created
only once the passkey is verified; it has no password, so it signs in with the
passkey alone and reaches Subsonic apps through an API key from QR pairing.
`--username NAME` binds the invite to one username, which is how an admin
provisions a passkey-only account. An account without a password always has a
passkey (or, later, another strong method); there is no way to create one
without. Codes are single use, expire after 7 days unless
`--expires` says otherwise (`3d`, `12h`), and are stored hashed, so a lost code
cannot be shown again: revoke it and create a new one. Case and dashes do not
matter when typing a code.

Trigger a rescan from a running server with the standard Subsonic endpoint:

```
GET /rest/startScan.view?u=…&t=…&s=…
GET /rest/getScanStatus.view?u=…&t=…&s=…
```

### Missing and deleted files

Removing a song from the library deletes its stars, playlist entries and
analysis, so tinysonic is careful about it:

- **Large removals need a confirmation** (#270). When none of a music folder's
  songs are found, or more than half of them (and at least 20) are missing, a
  scan keeps them all and logs an error: the disk is probably not mounted.
  Other music folders are not affected. `getScanStatus` then reports the number
  as `missingSongsKept`. If the files were deleted on purpose, a librarian
  confirms it on the library page (or with `POST /api/library/scan` and
  `{"confirmRemovals": true}`), or the server is started once with
  `--confirm-removals`. Either counts for one scan. Deleting the only song of a
  folder needs the confirmation too.
- **The watcher waits 10 seconds** before it removes a deleted or renamed file,
  and looks again (#260). A program that saves by moving the old file away and
  writing a new one therefore keeps the song's stars and playlist entries.

A music folder that was unmounted and mounted again is not watched until the
server restarts; a rescan picks up its changes.

## Supported endpoints

tinysonic implements 58 of the OpenSubsonic endpoints. The full list, and the
endpoints that are not implemented, is in
[`docs/opensubsonic-endpoints.md`](docs/opensubsonic-endpoints.md). Both
`.view`-suffixed and plain paths are accepted, on both `GET` and `POST`. Responses are JSON with the Subsonic
envelope (`{"subsonic-response": …}`).

**System** — `ping`, `getUser`, `getMusicFolders`, `getScanStatus`, `startScan`
(librarians only), `getOpenSubsonicExtensions`

**MusicBrainz IDs** — songs, albums and artists carry `musicBrainzId` and
`mediaType` (`song`, `album` or `artist`), read from the files'
`MUSICBRAINZ_TRACKID`, `MUSICBRAINZ_ALBUMID`, `MUSICBRAINZ_ARTISTID` and
`MUSICBRAINZ_ALBUMARTISTID` tags
(or the `MusicBrainz Track Id` style fields in MP3 and M4A). The value is empty
when the file has none, and only well-formed UUIDs are kept. Upgrading an
existing library rescans every file once at the next start, so the IDs fill in
without a manual rescan.

**OpenSubsonic** — responses carry `"openSubsonic": true`.
`getOpenSubsonicExtensions` lists the extensions the server implements:
`apiKeyAuthentication`, `formPost`, `indexBasedQueue`, the vendor extensions `tinysonicPaging`,
`tinysonicLibraryInfo`, `tinysonicLibraryChanges`, `tinysonicMinimal`, `tinysonicMeter`, `tinysonicTempo`, `tinysonicStreamUrl` and `tinysonicUserBpmPattern` (below), plus `tinysonicSongTags`
when `song_tags` is set. It needs no sign-in.

**Song tags (vendor extension `tinysonicSongTags`)** — with `song_tags` set,
each song carries `tinysonicTags`, an object mapping each configured name to all
of its values in file order, for example `{"DANCE": ["Waltz", "Mazurka"]}`. Names
are case-insensitive in the file and upper-cased in the response. Only the listed
names are read, and they are read-only: the server never writes tags.

**Paging and totals (vendor extension `tinysonicPaging`)** — every list
endpoint accepts `size` (1–500) and `offset`: `getArtists`, `getIndexes`,
`getGenres`, `getStarred(2)`, `getPlaylists`, and the nested lists of
`getArtist` (albums), `getAlbum` (songs), `getPlaylist` (entries) and
`getMusicDirectory` (children). On the endpoints with a count parameter of
their own — the album lists, `getSongsByGenre` (`count`), `getRandomSongs`
and `search2/3` — 0 is also allowed and is an empty list, so a client can
skip a list (#190). On `getSongsByGenre`, `size` is an alias for
`count`; on `search2/3` and `getStarred(2)`, `size`/`offset` apply to each list
that has no parameter of its own (`songCount`, `songOffset`, … win). Without
`size` and `offset` responses are unchanged. Totals are sent as headers on every
call: `X-Total-Count`, or `X-Total-Count-Artist`/`-Album`/`-Song` for the
search and starred endpoints. `HEAD` returns only these headers. Every list has
a stable order (id as last tie-breaker), so paging neither skips nor repeats
items; `getArtists`/`getIndexes` page over the article-free sorted list and
group each page by letter. Random lists ignore `offset` but report the number
of candidates. Since version 2 they take a `seed` (up to 64 characters, chosen
by the client): `getRandomSongs` and the album lists of type `random` then have
an order that depends only on the seed, so `offset` pages through one shuffle.
Songs added or removed meanwhile leave the order of the others (#286). Every count is capped at 500, the standard
`songCount`/`albumCount`/`artistCount` and `count` included (#114): a client
that asks for more gets 500 and must page with the offset, until a page comes
back short or the offset reaches the `X-Total-Count…` header (#202).

**Library info (vendor extension `tinysonicLibraryInfo`)** —
`GET /rest/tinysonicLibraryInfo` returns `artists`, `albums`, `songs`, total
`duration` in seconds and `lastModified`, the time of the last change a scan or
the watcher made. A client can compare it with its last sync and skip
unchanged libraries with one small request.

**Change feed (vendor extension `tinysonicLibraryChanges`)** —
`GET /rest/getLibraryChanges?since=<ms>` lists what changed since the previous
answer. Send the `serverTime` of the last answer as `since`; leave it out, or
send 0, for the whole library. The answer has `artists`, `albums`, `songs` and
`playlists`, each `{id, updated}`, and `starred`, each `{id, type, updated}`
where `type` is `artist`, `album` or `song`. `deleted` holds `{type, id, deleted}`
for removals, with `type` one of `artist`, `album`, `song`, `playlist` or
`starred`. The feed lists ids only: the client fetches changed items with the
usual endpoints. A tag change to a song also marks its album and artist, and a
playlist changes when its entries are added, removed or reordered. Playlists
and starred items are the caller's own; `deleted` covers them the same way.
Removals are kept for 90 days. If `since` is older than that, or the library
was reset, the answer has `full: true`: the client should discard its copy and
rebuild it from the answer. With `size` (1–500) the answer comes in pages linked
by `nextCursor`; pass it back as `cursor` to get the next page of the same
snapshot. `serverTime` lags the clock by 2 seconds, so a change committed just
after a sync is returned by the next one. With `include=items` (extension
version 2), each artist, album and song entry also carries `item`: the object
as `getArtist` (without its albums), `getAlbum` (without its songs) or
`getSong` returns it, minimal when `Prefer: tinysonic-minimal` is sent. An
entry has no `item` when the object was deleted after the snapshot; the next
sync reports the deletion. With `include=items` the answer is paged at 500
entries even without `size`, so a full sync is a few requests instead of one
per album. Authentication is as for every
endpoint; token auth (`t` with `s`) gets error 41.

**Minimal responses (vendor extension `tinysonicMinimal`)** — with the request
header `Prefer: tinysonic-minimal` (RFC 7240), objects omit optional fields that
are constant, duplicated or derivable: songs drop `parent`, `isVideo`, `type`,
`coverArt`, `path` and `suffix`; albums drop `title` (same as `name`) and
`coverArt`; artists drop `coverArt`. `replayGain`, `bpm`, `tinysonicMeter`, `tinysonicTempo`, `playCount`, `played`, `userRating`, `userBpm` and `userBpmPattern` stay. Cover art ids follow a fixed rule: an
album's or artist's is its `id`, a song's is its `albumId`. Required fields
(`id`, `isDir`, `title` on songs, `albumCount`, …), `mediaType` and all data
fields (`tinysonicTags`, …) always stay, and folder browsing keeps `parent`.
The response then carries `Preference-Applied: tinysonic-minimal`; all JSON
responses send `Vary: Prefer`. Other `Prefer` values are ignored. It applies to
every endpoint and combines with paging. On a 5,453-song library the full
song list shrinks from 2,954 to 2,163 KiB (688 to 559 KiB with gzip).

**Loudness, tempo and meter** — songs carry the standard OpenSubsonic
`replayGain` object and `bpm` field, and the vendor field `tinysonicMeter`
(extension `tinysonicMeter`), each only when known. They are read from the
files and never written back:

| Field | Tags | Notes |
|---|---|---|
| `replayGain.trackGain` / `albumGain` | Opus: `R128_TRACK_GAIN` / `R128_ALBUM_GAIN`; otherwise `REPLAYGAIN_TRACK_GAIN` / `REPLAYGAIN_ALBUM_GAIN` | R128 is Q7.8 relative to −23 LUFS and is converted to the ReplayGain reference of −18 LUFS: `value / 256 + 5` dB |
| `replayGain.trackPeak` / `albumPeak` | `REPLAYGAIN_TRACK_PEAK` / `REPLAYGAIN_ALBUM_PEAK` | Opus R128 tags carry no peaks. Without a track gain tag, the gain comes from the loudness the [analysis](#track-analysis) measured, `−18 − LUFS` dB, and the peak, without a tag, from the true peak (#285) |
| `replayGain.baseGain` | Opus header output gain | Sent when non-zero or together with other gains |
| `bpm` | `BPM` (Vorbis/FLAC/Opus, MP3 `TXXX`), MP3 `TBPM`, MP4 `tmpo` | Rounded to an integer. Missing values can be calculated on the library page; a tool assigned to `bpm` replaces the tag's value (see [Tempo](#tempo)) |
| `tinysonicMeter` | `METER`, `TIME_SIGNATURE`, `TIMESIGNATURE` (first found) | The tag text as written, e.g. `3/4`, at most 32 characters; never guessed |

MP3 reads the names from `TXXX` frames, M4A from `----:com.apple.iTunes:` atoms.
Upgrading an existing library re-reads every file's tags once, in the
background scan after the first start.

**BPM calculation** — the library page calculates BPM for songs without a BPM
tag. ffmpeg decodes 90 seconds from the middle of each track (mono, 11 kHz) at
the lowest CPU priority; the tempo is estimated in Go from a spectral-flux
onset envelope by autocorrelation with harmonic summation and a tempo prior
around 120 BPM. It takes about one second per track, one track at a time, and
can be stopped. Values from tags are never overwritten. A calculated value is
kept when a file is re-read with the same audio length (tag edits) and
cleared when the recording changed. On a folk dance library, about 60% of the
estimates match the BPM tag within 4%; most others are off by a 3:4 or 2:1
ratio (cross-rhythms, half or double time), so treat calculated values as a
starting point. Each one stores a confidence (0–1).

### Remote playback

A player (an app with its own player, such as DanceSonic Studio) reports its
state with `POST /api/remote/players/{id}/state` and long-polls
`GET /api/remote/players/{id}/commands` for commands. Any app of the same account
sends a command with `POST /api/remote/players/{id}/commands`
(`play`, `pause`, `seek`, `next`, `previous`). `GET /api/remote/players` lists
the account's players and their last reported state. (#157)

An account has at most 16 players on record. A new player past that replaces
the one that reported longest ago, if it has been silent for a minute;
otherwise the report is refused with 409 `too_many_players`. `song_id` and
`controller` are at most 64 bytes. (#169)

- Commands are obeyed in the order sent, so the last one wins. The player
  reports the controller it obeyed last.
- A player acknowledges commands with `applied_seq`. Only commands after that
  are delivered, and commands older than five minutes are never delivered, so
  a reconnecting player does not replay stale commands.
- Queue changes stay on the saved play queue, so they work without live control.
- Audio still comes from the library. Bluetooth is not part of this server; it
  belongs to the apps.

### Device relay

Devices of one account can find each other and exchange messages without the
local network (#159). A device publishes its record with
`PUT /api/relay/devices/{id}` (kind `studio` or `phone`, a name, and public key
material that folksonic never reads), lists its account's records with
`GET /api/relay/devices`, and removes its own with `DELETE`. Another account
never sees them.

The relay is a WebSocket at `GET /api/relay/connect?device={id}`, written on the
standard library (RFC 6455). It forwards each binary frame to the recipient of
the same account and nothing else. The devices encrypt the payload end to end,
so folksonic sees only sizes, addresses and times. Nothing is stored or logged.
A frame to a device that is not connected is dropped, and the sender gets a
`{"type":"undelivered"}` note. Limits: 16 KiB per message, 30 frames a second
(burst 60, pings included), 8 devices connected per account, 1000 connections
in all, and a drop after 60 seconds of silence. Credentials are headers
(`X-Api-Key` or a DPoP proof): an `apiKey` in the URL is refused with 400. A
browser's `Origin` must be `base_url`'s (403 otherwise); native apps send none.
Frames with reserved bits set end the connection, since no extension is
negotiated (#182).

### Personal ratings

`setRating` (`id`, `rating` 0 to 5) stores the caller's star rating of a song;
0 removes it. Songs carry the caller's rating as `userRating` (absent when
unrated). A rating is personal and is never shared. It is not the dancing
shoes value, which stays on DanceBrainz. Only songs can be rated. Albums and
artists are refused as not found. (#140)

### Personal BPM

`setUserBpm` (`id`, `bpm`, optional `deviation`, optional tap pattern) stores
the caller's own tempo for a song; `bpm` is a whole number from 20 to 300, and 0
removes all values. `deviation` is the spread of the taps behind that tempo, a
number from 0 to 300 in BPM; an omitted value clears an older spread, while an
explicit 0 is stored. Songs carry the values as `userBpm` and
`userBpmDeviation` (each absent when none is stored).

The tap pattern describes the bar the listener tapped, for example beats 1 and
3 of a 3/4 bar. It is advertised as the vendor extension
`tinysonicUserBpmPattern` (versions 1 and 2), so clients check for it first. Four
parameters come together or not at all: `beatsPerBar` (2 to 12), `tapped` (the
tapped steps, comma-separated, ascending, starting with 1, each at most
`beatsPerBar` times `stepsPerBeat`, at least two and at most 24), `positions`
(one per tapped step after the first, ascending, each strictly between 0 and 1,
the fraction of the bar where that step falls) and `positionDeviations` (one per
position, from 0 to 0.5). Partial or inconsistent input is refused with error code
10 and changes nothing. An omitted pattern clears a stored one. Songs then carry
it as `userBpmPattern`:

```json
"userBpmPattern": {"beatsPerBar": 3, "tapped": [1, 3], "positions": [0.62], "positionDeviations": [0.02]}
```

Version 2 adds the optional `stepsPerBeat`: `1` (the default: `tapped` counts
whole beats, as in version 1) or `2` (half beats). With `stepsPerBeat=2`, step
2b−1 is beat b and step 2b is the offbeat after it, so a gavotte tapped on every
beat plus the offbeat after beat 3 is `tapped=1,3,5,6,7,9,11,13,15` with
`beatsPerBar=8`. Songs carry `"stepsPerBeat": 2` only for half beats. `stepsPerBeat`
is refused without the other four parameters.

`bpm` stays the tempo of the beat, not of the bar. Beat positions within the
audio are not derived here; the pattern only describes the bar. They are personal and never shared, and they survive
rescans and analysis because they are kept apart from the library's `bpm`,
which still comes from tags and analysis tools. DanceSonic uses `userBpm` for
the playback target when a listener taps the rhythm and shows the deviation
beside it. Only songs are accepted; albums and artists are refused as not
found.

### Play counts

`scrobble` with `submission=true` (the default) counts one play for the calling
user and the song. The optional `time` parameter (ms since the epoch) is the
play's time; the n-th `time` goes with the n-th `id`. Without it the server
clock is used. A time more than 5 minutes ahead is stored as now, and one more
than a year old as one year ago, so plays queued offline keep their time and a
future time cannot top the recent lists (#185). A retried submission with the
same time counts once, however much later it arrives and also when its time was
clamped.

A request may hold several plays. Songs that are no longer in the library are
left out and the others are counted, so plays queued offline can always be
delivered; error 70 is returned only when none of the songs is known (#280).

**What is stored about listeners** (#279): every play gets a row with the user,
the song, the time, the client's name, and a copy of title, artist, album, genre
and duration. Rows are kept without a time limit, stay when a song leaves the
library, and are deleted with the account. No endpoint returns them; they
give the radio its 90-day skip rate. Two optional parameters of `scrobble` are
stored with the play (extension `tinysonicPlayDetails`):

- `tinysonicListened`: how long the song was played, in ms, one value per `id`.
- `tinysonicSource`: where the play came from: `radio`, `playlist`, `album`,
  `artist`, `search`, `random` or `other`. One value for all songs, or one per
  `id`.

A missing or invalid value is stored as unknown and never makes the request
fail.

Song objects carry `playCount` for the caller (0 when there are no plays) and,
once there is a play, `played` (UTC time of the last play). `submission=false`
(now playing) is accepted and not counted.

Counts are per user and keyed by the song ID, so a retag starts a song's count
again, and counts stay when a song leaves the library. Plays do not mark songs
as changed, so a client that syncs with `getLibraryChanges` sees a count as of
the song's last change.

### Smart playlists

A smart playlist has rules instead of songs and is filled when it is read
(extension `tinysonicSmartPlaylists`, #293). Any app lists and plays it like other
playlists; `readonly` is `true` for it. Its name and comment can be changed
with `updatePlaylist`, and `deletePlaylist` removes it. Changing its songs gets
error 50.

The rules are written over `/api/smart-playlists`, with an API key or a session, and
belong to the account:

```bash
curl -H "X-Api-Key: $KEY" -H 'Content-Type: application/json' \
  https://music.example.com/api/smart-playlists -d '{
    "name": "Waltzes to play again",
    "rules": {"match": "all", "order": "random", "limit": 50, "rules": [
      {"field": "tag", "tag": "DANCE", "op": "is", "value": "Waltz"},
      {"field": "bpm", "op": "atLeast", "value": 150},
      {"field": "bpm", "op": "atMost", "value": 170},
      {"field": "lastPlayed", "op": "notWithin", "value": 30}]}}'
```

| `field` | `op` | `value` |
|---|---|---|
| `title`, `artist`, `album`, `genre` | `is`, `isNot`, `contains` | Text; upper and lower case are the same for A–Z |
| `tag`, with the name from `song_tags` in `tag` | `is`, `isNot` | Text |
| `year`, `bpm`, `duration` (seconds), `rating`, `playCount` | `is`, `atLeast`, `atMost` | Number |
| `starred` | `is` | `true` or `false` |
| `lastPlayed`, `lastSkipped`, `added` | `within`, `notWithin` | Number of days |

- `match` is `all` or `any`. `order` is `random`, `title`, `year`, `bpm`, `added`,
  `playCount` or `lastPlayed`, with `descending`; songs without the value come
  last. `limit` is at most 5000, and 500 when left out. There can be 50 rules.
- Stars, ratings, plays and skips are those of the owner.
- A song without a year, BPM, rating or date of addition matches no rule on it. One that
  was never played was not played `within` any number of days.
- `random` is the same for a day, so the list does not change while it is played.
- If the rules cannot be used any more, for example because a tag was removed
  from `song_tags`, the playlist gives an error instead of other songs.
- The change feed reports new rules, and not that other songs match.

### Listening state

**Bookmarks** (`createBookmark`, `getBookmarks`, `deleteBookmark`): one bookmark
per user and song, with a position in ms and a comment of up to 256
characters. Creating one again replaces the position and comment. A bookmark
whose song has left the library is kept but not returned.

**Play queue** (`savePlayQueue`, `getPlayQueue`, and the `ByIndex` pair): one
saved queue per user, kept until the next save. `savePlayQueue` takes the song
ids in order, `current` (one of them) and `position` in ms;
`savePlayQueueByIndex` takes `currentIndex` instead. Songs that have left the
library are dropped when the queue is read, and the index counts the songs that
remain. Saving with no ids clears the queue.

**Now playing** (`updateNowPlaying`, `getNowPlaying`): what each of a user's
players reports as playing. A player's report replaces its previous one and
expires after 30 minutes without an update. The reports are kept in memory
only, so a restart clears them. `getNowPlaying` lists the caller's players only.
A `playerId` is at most 64 characters (error 10 otherwise), and a user has at
most 16 players listed; a new one replaces the one that reported longest ago
(#185).

**Similar and top songs**: `getSimilarSongs` and `getSimilarSongs2` take a song
id and return the songs that sound most like it (#273): bars per minute, tempo,
key, loudness, spectral values and genre are compared, each on the scale on which
it varies in the library. Songs with other bars (the meter tag, else the measured
pulses per bar) come last. Half and double tempo count as related, a value that is
not known neither helps nor hurts, an artist has at most two songs as long as others
fill the list, and the order of close matches varies a little. A seed of which
nothing is known gives the songs of its album, then of its artist.
`getSonicSimilarTracks` and `findSonicPath` (OpenSubsonic extension
`sonicSimilarity`) answer the same comparison with a `similarity` from 0 to 1,
without the variation. `getTopSongs` takes an `artist` and returns its songs by the caller's
play count, so the `frequent` and `recent` lists and `getTopSongs` all come from
the counts in *Play counts*.

The differences from the Subsonic descriptions are listed in
[`docs/opensubsonic-endpoints.md`](docs/opensubsonic-endpoints.md#deviations-from-the-opensubsonic-description).

### Lyrics

The scanner reads each file's lyrics tag: `USLT` in MP3, `LYRICS` in FLAC and
Vorbis (Ogg, Opus), and `©lyr` in M4A. The text is stored as it is in the tag,
so LRC text keeps its timestamps, and nothing is written back to the file. A
text over 256 KiB is not treated as lyrics and is ignored (#198).

Lyrics are also read from a `.lrc` file with the song's name beside it
(`a.flac`, `a.lrc`), in UTF-8, UTF-16 or Latin-1. Where a song has both, timed
lyrics win over untimed ones, and then the tag over the file. Adding, changing or
removing the file is noticed like a folder cover (#272).

After an upgrade every file is read once more at the next scan, so the lyrics
fill in without a manual rescan; the audio is not reanalysed.

`getLyricsBySongId` returns the lyrics as one entry, one line per line of text,
and the language is `und`. Lyrics with LRC times are `synced: true`, with `start`
in milliseconds per line; `[offset:…]` is applied, and lines such as `[ar:…]` and
times within a line are left out. `getLyrics` gives the text without the times. It
looks up the one song with
the given artist and title, ignoring case, and returns its lyrics; when two
songs share the name it gives no lyrics rather than a guess.

### Tempo

folksonic is the single source of a song's tempo. The tempo lives in the
database, not in the files:

- **Where the value comes from.** The scan stores a file's BPM tag as the
  first value. A tool assigned to `bpm` (folksentia) replaces the stored
  value; the built-in estimator only fills songs without one. Files are never
  written, so the tag keeps its original value.
- **Changing it.** Stored values change only through the analysis:
  `tinysonic analysis recalc` (preferred), the bulk `tinysonic analysis
  export` / `import` (see [Offline analysis](#offline-analysis)), or
  `POST /api/library/analysis`. A file whose audio changed is analysed again.
- **Two views.** Song objects (`getSong`, `getAlbum`, lists, playlists,
  `getLibraryChanges` items) carry only what a player needs to play a song and
  change its speed: `bpm` and `tinysonicTempo`. `GET /api/analysis` returns
  every stored value (see [Track analysis](#track-analysis)).

**`tinysonicTempo` (vendor extension `tinysonicTempo`)** — an object next to
`bpm`, sent only when one of its keys is known, kept in minimal responses:

```json
"bpm": 124,
"tinysonicTempo": {"confidence": 0.92, "barsPerMin": 38, "barPulses": 3}
```

| Key | Meaning |
|---|---|
| `confidence` | 0–1, how sure the tool is of `bpm`. Only for calculated values; a BPM from a tag has none |
| `barsPerMin` | Bars per minute, what dancers count; often steadier than `bpm` on folk dances (folksentia `rhythm`) |
| `barPulses` | Pulses per bar, to convert between beats and bars (folksentia `rhythm`) |

Clients must ignore keys they do not know. A new key raises the extension's
version; tempo stability will follow once folksentia reports it. A change to
any of these values counts as a change of the song in `getLibraryChanges`.

**Tempo report** — `tinysonic analysis tempo` reads the database and prints
one line per song: id, BPM, its source (`tag`, `calc` or the tool),
the `tinysonicTempo` keys, the measured pulse rate (60 / `pulseSec`),
`barScore`, the ratio of BPM to the pulse rate, artist and title. A summary
counts, per BPM source, the songs whose BPM is about 1, 2, 1/2, 3/2 or 2/3
times the pulse rate (within 4%), or none of these. BPM against `barsPerMin`
is the meter, not an error, so the ratio is taken against the pulse. `-tsv`
writes tab-separated lines with a header for a spreadsheet (the summary then
goes to stderr); `-summary` prints only the summary. It is the calibration
input for a player's playback-speed rule.

### Track analysis

`GET /api/analysis?id=<song id>` (any signed-in account, extension
`tinysonicAnalysis`) returns the stored analysis of a track: beat grid and
downbeats, BPM with confidence, key and mode, integrated loudness and true
peak, lead and tail silence, waveform peaks, a Chromaprint fingerprint, and
for players that slow music down: note onsets, the measured pulse and bar,
and how many frequencies the sound uses (extension version 3).
Every field is `null` when unknown. The schema is in [`docs/openapi.yaml`](docs/openapi.yaml):

```json
{
  "id": "so-…", "fileVersion": "sha256:…",
  "waveform": {"bins": 150, "peaks": [0, 12, 255]},
  "beats": {"timesMs": [0, 500, 1000], "downbeatIndexes": [0]},
  "bpm": {"value": 124.0, "confidence": 0.92},
  "key": {"tonic": "A", "mode": "minor", "confidence": 0.81},
  "loudness": {"integratedLufs": -9.4, "truePeakDbtp": -0.8},
  "silence": {"leadMs": 350, "tailMs": 1200},
  "fingerprint": {"algorithm": "chromaprint", "version": 2, "durationSec": 120, "value": "AQAD…"},
  "onsets": {"timesMs": [512, 768, 1023], "strengths": [255, 96, 140]},
  "rhythm": {"pulseSec": 0.527, "barPulses": 3, "barsPerMin": 38, "barScore": 0.34},
  "spectral": {"complexity": 12.5, "entropy": 7.31}
}
```

- `onsets`: note starts in ms, ascending, with a strength 0–255 relative to
  the track's strongest onset, so a time-stretcher can keep attacks crisp
  and pick only strong ones. `[]` when no onset passed the threshold. Expect
  a few per second, roughly 10–15 KB of JSON for a 5-minute track; the
  endpoint is per song, so playlists do not grow.
- `rhythm`: folksentia's measured cycle (experimental): seconds per pulse,
  pulses per bar, bars per minute (what dancers count, often more stable
  than `bpm` on folk dances) and how clearly the bar recurs (0–1). `null`
  for tracks shorter than 10 s or without a measurable cycle.
- `spectral`: the median number of spectral peaks per frame (`complexity`)
  and the median spectral entropy in bits (`entropy`): low for a few
  sustained tones, high for noise and percussion. A player can choose stretch
  settings from them, longer blocks for legato or drone-heavy tracks.

The endpoint only reads the database. 404 means no such song. 202 with
`Retry-After` means automatic analysis is on and some assigned features have
no result yet; `pending` lists them.

`GET /api/duplicates` (any signed-in account) lists groups of songs that hold
the same recording, `{"groups": [{"songIds": ["so-…", "so-…"], "similarity": 0.94}], …}`.
Fingerprints are decoded in Go and compared by bit error rate at their best
alignment; candidate pairs come from an index of sub-fingerprints, so the
library is not compared pair by pair. Re-encodes and copies on several albums
match, other recordings of the same tune do not. The search runs in the
background, first when `/api/duplicates` is asked for after a start, then after
analysis jobs that changed values (40 s and a few hundred MB for 5,000 tracks
on a small server; the memory is given back afterwards). Fingerprints added
with the CLI while the server runs are included after the next job or restart.
202 with `Retry-After` while the first search runs. See
[Merging duplicates](#merging-duplicates) for cleaning them up.

Each feature is assigned to one tool in the config. A feature without a tool
is not computed:

```toml
[analysis]
bpm      = "folksentia"   # or "builtin", the pure-Go estimator (needs ffmpeg)
beats    = "folksentia"
key      = "folksentia"
loudness = "ffmpeg"       # or "folksentia"
silence  = "folksentia"
waveform = "folksentia"
fingerprint = "folksentia" # Chromaprint, for /api/duplicates
onsets   = "folksentia"    # needs a folksentia with --onsets
rhythm   = "folksentia"
spectral = "folksentia"

[analysis.tools.folksentia]
command = "/usr/local/bin/folksentia"   # absolute path, never looked up on PATH
timeout = "120s"                        # per track, default 2m
memory_limit = "2G"                     # optional, see below
max_duration = "45m"                    # optional, see below
```

Folksentia can also run on another machine, see
[Offline analysis](#offline-analysis). Exports work either way. To never run
it on this host, for example on a server with little memory, leave `command`
unset; the features stay assigned, and their results come in only through
`tinysonic analysis import`:

```toml
[analysis.tools.folksentia]             # no command: offline only
```

An offline-only folksentia is not run after scans, and the library page and
`/api/library/stats` report it as unavailable with the reason `offline only`.
Asking for one of its features explicitly (`POST /api/library/bpm`,
`POST /api/library/analysis` with `features`, `tinysonic analysis recalc
-features`) is refused (503 on the API) instead of starting an empty job. A
recalculation of all features skips them. Imported values are served by
`/api/analysis` like any other.

| Tool | Features | Notes |
|---|---|---|
| `builtin` | `bpm` | The estimator described above. Never replaces a BPM from tags |
| `ffmpeg` | `loudness` | ffmpeg's `ebur128` filter. Uses `ffmpeg_path`; `[analysis.tools.ffmpeg]` may set `command` and `timeout` |
| `folksentia` | `bpm`, `beats`, `key`, `loudness`, `silence`, `waveform`, `fingerprint`, `onsets`, `rhythm`, `spectral` | [folksentia](https://github.com/ademant/folksentia) output schemas 1 and 2 (schema 2 reports the key as numbers, read the same way). One call per track for all its features. `fingerprint` needs folksentia built with libchromaprint; `onsets` a folksentia with `--onsets` (an older one fails every track with a usage error); `spectral` a folksentia with `spectral_complexity` (an older one leaves it unknown). `rhythm` and `spectral` need no option, so assigning them costs no extra analysis time |

`[analysis.tools.<name>]` accepts two limits for tools run as child processes
(`folksentia`, and `ffmpeg` for loudness):

- `memory_limit` caps the memory the tool may allocate, as a size: `500M`,
  `2G` or plain bytes (binary units). On Linux it is `RLIMIT_DATA`, so a track
  the tool cannot handle fails with an error instead of pushing the host into
  the OOM killer. The limit is set just after the tool starts. The built-in
  BPM decoder is not limited.
- `max_duration` skips tracks longer than this for this tool, e.g. `"45m"`. A
  skipped track gets a stored reason (`longer than max_duration 45m0s`) and is
  not retried; raising the limit later does not analyse it until a recalculation.

Each tool child also gets `oom_score_adj` 1000 on Linux, so the kernel
chooses it before folksonic or another service when memory runs out.

- **When it runs.** With an `[analysis]` table, every scan and every file the
  watcher adds or changes queues a background job for what has no result
  yet, one track at a time at the lowest CPU priority. It never runs while a
  request is served. Without the table, behaviour is as before: only BPM,
  started from the library page.
- **Tags first.** Values found in tags (BPM, and the key from `INITIALKEY`,
  `KEY` or `TKEY`) are stored by the scan. A tool's result replaces the
  stored value of each feature assigned to it. Files are never written.
- **Rescans.** Each song records its file's size and modification time. A
  file whose audio changed loses its results, and the tools run again. New
  tags keep them: the audio is compared by its hash (#283), and by size and
  mtime for a song that has no hash yet.
- **New versions.** Each tool has a result version in the code, raised when its
  values change in meaning or quality. Results of an older version are then
  calculated again by themselves, after those that are missing, and stay in use
  until the new ones are stored (#276). The estimator replaces only its own BPM.
  For a tool without a command, `tinysonic analysis pending` reports how many
  are outdated and `analysis export -pending` includes them; an imported result
  counts as one of the current version.
- **Failures** are stored with the error and not retried by later scans. A
  recalculation retries them.
- **Interrupted runs.** Before a tool starts, the attempt is counted in
  `analysis_attempts`, and the count is removed when the result is stored. A
  run that ends without a result, because the tool was killed or folksonic
  stopped, leaves the count behind. After two such attempts the track is
  recorded as failed (`gave up after 2 interrupted attempts`) and not retried
  by later scans. A stop on purpose (shutdown, cancelled job) does not count.
  A recalculation starts the track afresh.
- **Recalculation** reruns the tools regardless of earlier results:
  `POST /api/library/analysis` or `tinysonic analysis recalc`. For a bulk
  recalculation on a faster machine, use
  [offline analysis](#offline-analysis) instead.
- **Tool version.** Every stored result records the tool version: the tool's
  own report for ffmpeg, `1` for the built-in estimator, `schema-1` for a
  local folksentia run (folksentia has no `--version` yet), and the file's
  `toolVersion` for an import.
- **Progress.** A running job logs one line every 100 tracks or every 10
  minutes, with done, failed and pending counts, the rate and the track just
  done, e.g. `analysis: 1200 done, 3 failed, 4138 pending, 4.1 songs/min,
  current=so-…`. A job ends with a summary line (done, failed, updated, time,
  and `stopped` when cancelled). The library page shows the same numbers while
  a job runs, with the last error, and lists failed tracks with a retry button.
  `GET /api/library/stats` returns `job` (including `pending`, `current`,
  `songsPerMinute`, `lastError`) and `failedSongs`.
- **Logging.** Each tool run writes one `key=value` line with the song id,
  tool, version, duration and values (long lists as their length), e.g.
  `analysis song=so-… tool=folksentia version=schema-1 ms=4210 bpm=124.0 key="A minor" …`.
  Paths and credentials are not logged.

Values are stored in `song_values` (song, name, JSON value, when it changed)
and `analysis` (song, feature, tool, tool version, when it
ran, error), and `analysis_attempts` (interrupted runs, see above). All go
with the song when it is removed, and the attempts are cleared when its audio
changes.

**Response conventions** — every response is JSON, whatever `f` asks for:
`f=xml` and `f=jsonp` are not implemented, so a client must use `f=json`
(#202). `v` is accepted and not checked; responses report version 1.16.1. `c`
names the client in the request log and in the saved play queue's `changedBy`.
Optional fields without a value are omitted, never
sent as `null`. A song's `path` is relative to the music directory that holds
it (`Artist/Album/01.opus`); server paths are not exposed. `created` is when a
file was first added to the library (kept across rescans; on upgrade it starts
from the file's modification time), and an album's `created` is that of its
earliest song, so `getAlbumList2?type=newest` lists recently added albums
first, not recent release years. Album `duration` is the sum of its songs in
milliseconds, rounded down once, and the same in every endpoint. The artist
index skips a leading article from `ignored_articles` ("Les Frères Morvan" is
under F); names themselves are unchanged.

**Library (ID3 tag browsing)** — `getArtists`, `getArtist`, `getAlbum`,
`getSong`, `getAlbumList2`, `getAlbumList` (alias)

**Library (folder browsing)** — `getIndexes`, `getMusicDirectory`

**Genres** — `getGenres`, `getSongsByGenre`

**Lists** — `getRandomSongs`, `getStarred2`, `getStarred` (alias). Endless
radio sessions (`startRadio`, `getRadioSongs`, extension `tinysonicRadio`) draw
songs from the whole library, the starred songs, the least played, songs that
sound like a seed (`similar`), songs near a seed's tempo or a `song_tags` value; a song does not repeat until the pool is used
up, and songs skipped often come up less (#246, #250). `lessPlayed` strongly
prefers what the caller played least and longest ago (#290). Every radio avoids
two songs in a row from one album or artist, takes at most 2 songs of an album in
10, and holds back what the caller played or skipped within the last hour; it
gives these preferences up, one by one, rather than run out of songs (#291). The
`getAlbumList2` types `frequent` and `recent` use the caller's own plays,
`byYear` and `byGenre` filter albums, `starred` lists the caller's starred
albums (newest star first) and `highest` the albums with songs the caller
rated, by their average rating (`setRating` rates songs); see *Listening
state*.

**Change feed** — `getLibraryChanges` (see *Change feed* above)

**Playback** — `stream`, `download`, `getCoverArt`, `scrobble` (counts plays,
see *Play counts*), `getNowPlaying` and `updateNowPlaying` (in memory, see
*Listening state*)

**Search** — `search3`, `search2` (alias). `query` is required; an empty
value (or `""`) lists the whole library, paged, for apps that sync, and a
query with no letters or digits finds nothing (#195). Punctuation separates
words, in the query as in the library, so `AC/DC` and `ac dc` find the same,
and `L'amour` finds `L’amour` (#261).

**Playlists** — `getPlaylists`, `getPlaylist`, `createPlaylist`,
`updatePlaylist`, `deletePlaylist`. A song is in a playlist once: adding one that is
there is answered `ok` and changes nothing, and `tinysonicSkippedSongs` in the
answer lists the ids not added (extension `tinysonicSkippedSongs`, #289).
Playlists that hold a song twice from before keep it. See also
[Smart playlists](#smart-playlists).

**Starring** — `star`, `unstar`. Only an existing song, album or artist can be
starred (error 70 otherwise); `unstar` takes any id, so old entries can be
removed (#185).

**Bookmarks** — `getBookmarks`, `createBookmark`, `deleteBookmark`

**Play queue** — `getPlayQueue`, `savePlayQueue`, `getPlayQueueByIndex`,
`savePlayQueueByIndex`

**Similar and top songs** — `getSimilarSongs`, `getSimilarSongs2`,
`getSonicSimilarTracks`, `findSonicPath`, `getTopSongs`; see *Listening state*.

**Lyrics** — `getLyrics`, `getLyricsBySongId` (OpenSubsonic extension
songLyrics); see *Lyrics*.

**Artist / album info** — `getArtistInfo`, `getArtistInfo2`, `getAlbumInfo`,
`getAlbumInfo2`. These return minimal stub shapes (no Last.fm or external
lookups).

`GET /` returns a plain-text index of every endpoint and its query params.

### Merging duplicates

On the library page, or with `POST /api/duplicates/merge`, a librarian merges the
copies of a recording into the one to keep (#288). In one step, for every
account:

- Stars, playlist entries, plays, skips, bookmarks and queue entries move to the
  kept song. Play counts are added up.
- A rating or a tapped BPM moves only if the kept song has none.
- A playlist that held both copies keeps its length and now holds the kept song
  twice. The dry run and the answer count these playlists.
- The star of an album moves along when all its songs were merged into one other
  album. Otherwise it is lost with the album, and counted in `starsLost`.

**Merging cannot be undone**, except from a backup of the database. A dry run
(`"dryRun": true`, and always before the page asks) reports what would change.

No file is deleted. The answer lists the files of the merged copies, which you can
delete. Until then they are **hidden**: in no list, album or search, also after new
tags or a move. A file whose audio is replaced is a new song again. What an app sends
for the old ID counts for the kept song. `GET /api/duplicates/hidden` lists the hidden
copies, and `POST /api/duplicates/show` makes one a song again, without user data.

If the file of the kept song is deleted instead, a hidden copy takes its place: the
song keeps its ID and all user data and plays the other file.

### Offline analysis

A bulk recalculation can run on a faster machine, for example a desktop with
a copy of the library, without any network connection to the server. It is a
round trip through two files:

```bash
# 1. On the server: the job list (song IDs, relative paths, size and mtime).
tinysonic analysis export -c /etc/tinysonic/tinysonic.toml -all -out jobs.json

# 2. On the desktop: folksentia-jobs (installed with folksentia) runs every job
#    against the local copy, -j at a time, and writes one line per track. It
#    can be stopped and resumed.
folksentia-jobs --jobs jobs.json --music-root ~/Musik --out results.jsonl -j 4

# 3. On the server: check, then store.
tinysonic analysis import -c /etc/tinysonic/tinysonic.toml -dry-run results.jsonl
tinysonic analysis import -c /etc/tinysonic/tinysonic.toml results.jsonl
```

`export` selects the features assigned to folksentia (`-features` narrows
them), every song with `-all`, only what folksentia has not analysed yet with
`-pending`, or the given song IDs. It works whether or not this host runs
folksentia itself. Paths in `jobs.json` are relative to the music folder and
`/`-separated. The file holds no secrets and no server paths.

**`jobs.json`** (`format` `tinysonic-analysis-jobs`, `version` 1):

```json
{
  "format": "tinysonic-analysis-jobs", "version": 1,
  "created": "2026-11-13T10:00:00Z",
  "tool": "folksentia", "schema": 1,
  "options": { "downbeats": true, "waveform": 150, "fingerprint": true },
  "jobs": [
    { "id": "so-…", "path": "Artist/Album/01 Tune.opus", "size": 1692335,
      "mtimeMs": 1730900000000, "durationMs": 113000,
      "features": ["bpm", "beats", "key", "loudness", "silence", "waveform", "fingerprint"] }
  ]
}
```

`options` are the folksentia flags a local run would pass for these features
(`--downbeats`, `--waveform=150`, `--fingerprint`, `--onsets`).

**`results.jsonl`**, one JSON object per line:

```json
{"job": { …the job, unchanged… }, "local": {"size": 1692335, "mtimeMs": 1730900000000}, "toolVersion": "0.5.0", "result": { …folksentia schema 1 or 2… }}
{"job": { … }, "skipped": "missing"}
{"job": { … }, "local": { … }, "skipped": "changed"}
```

`import` stores each result exactly like a local run (same parsing, BPM
outside 20–300 refused, a folksentia `error` recorded as a failed run), and
records `toolVersion` as the tool version. It stores a line only when the song
still exists and its file on the server has the job's size and mtime
(`-size-only`: the size alone, for copies that did not keep modification
times), and only for features still assigned to folksentia. When a song
appears twice, the last line wins. Every other line is counted and skipped; a
bad line never stops the import. At the end it prints, for example:

```
5453 lines: stored 5440 (5212 changed, 3 failed runs); skipped 2 missing, 11 stale
changed values: beats 5180, bpm 66, key 4835, loudness 4517
```

A result counts as changed when at least one stored value differs; the second
line counts the changes per feature. `-dry-run` does the same writes inside
transactions that it rolls back, so it reports exactly what an import would
change and stores nothing.

Skip reasons: `missing` and `changed` (on the desktop, as folksentia
reported), `stale` (the file changed or is gone on the server since the
export), `unreadable` (the file exists but cannot be checked, with the error
on stderr), `unknown` (no such song), `unassigned`, `duplicate` and `invalid`
(with the line number on stderr). A running server sees the new values on its
next read.

The import must be able to read the music folder, since it checks each file's
size and mtime. Once at least 20 files are unreadable and they outnumber the
readable ones, it stops with an error instead of skipping the whole library.
Results stored up to then stay; importing the file again is harmless. A systemd install that
grants that access through `SupplementaryGroups=` does not pass the group on
to `sudo -u`; run the import with the service's groups instead:

```
sudo setpriv --reuid=tinysonic --regid=tinysonic --groups=tinysonic,music \
    env HOME=/var/lib/tinysonic tinysonic analysis import -c /etc/tinysonic/tinysonic.toml results.jsonl
```

#### Analysis over the API

The same round trip works without shell access to the server (#163), for
DanceSonic Studio or a script on the desktop:

- `GET /api/analysis/jobs` with exactly one of `all=1`, `pending=1` or
  `id=so-…` (repeated), and optionally `features=bpm,beats,…`, returns the
  `jobs.json` above.
- `POST /api/analysis/results` takes `results.jsonl` as the body
  (`Content-Type: application/x-ndjson`, optionally `Content-Encoding: gzip`)
  and runs the import above, the same code as `tinysonic analysis import`:
  `dryRun=1` checks and stores nothing, `sizeOnly=1` is `-size-only`. The
  answer is the report as JSON:

```json
{"dryRun": false, "lines": 3, "applied": 2, "changed": 1, "unchanged": 1, "failed": 0,
 "rejected": 0, "skipped": {"stale": 1}, "changedBy": {"bpm": 1, "beats": 1},
 "entries": [{"line": 2, "songId": "so-…", "status": "skipped", "reason": "stale"}],
 "changedSongs": [{"songId": "so-…", "features": ["bpm", "beats"]}]}
```

`entries` lists every skipped, rejected (`not_json`, `no_job`,
`bad_skipped`, `no_result`, `schema`) and failed (`tool_error`) line; lines
stored without a change are only counted.

**Limits.** One import runs at a time (`409` for a second one). A body may
hold `analysis_upload_max_mb` (default 64 MiB, after decompression) and
50,000 lines; a larger one is refused with `413` before anything is stored.
A full library's results are usually larger, so upload them in batches:
each call stands on its own, and repeating one changes nothing. The body is
written to a temporary file next to the database while it is imported and
removed afterwards. The log gets one line per call with the counts, never
the body or the key.

**Credentials.** Both endpoints take a librarian's session, or one API key a
librarian allowed to import analysis results: on the account page,
**Allow analysis import** on the key (`POST /api/keys/{id}/analysis-import`
with a session). One key per account holds the grant; giving it to another
key takes it from the first. The key must be sent in the `X-Api-Key` header,
never as `apiKey=` in the URL, and the account must still be a librarian on
each call. Apart from these two endpoints the key stays an ordinary key: it
cannot reach the library administration (`/api/library/*`) or manage the
account. Granting and removing are logged; revoking the key ends the grant.

## Tested clients

Anything that speaks Subsonic API 1.16.x and prefers tag-based browsing should
work, including Substreamer, play:sub, Symfonium, Tempo, and Sonixd.

## How auth works

Every `/rest/*` request is authenticated in this order. A paired app (a
**device**, #101) is the exception in method 0: it sends no secret, only a proof
signed with a key that never leaves its Keystore.

0. **Device proof** (`DPoP: <proof>`, RFC 9449): the app signs each request with
   its device key. The proof must name the request's method and URL (without
   its query), carry a fresh `iat` (within 60 seconds) and a `jti` not seen
   before. A `jti` over 128 characters or a header over 8 KB is refused. The
   key must belong to an active device, or to a pending pairing; a proof from
   any other key is refused without being remembered, so unknown keys cannot
   fill the replay store. Replay memory is in process: it lasts five minutes
   and is cleared by a restart. Devices may use `/rest/*`
   and `/api/*`, but not manage the account: confirming pairings, listing and
   removing devices, and managing keys, passkeys and identities need a session.
   A device's proof is refused with `pairing_pending` until the pairing is
   confirmed on both sides, `pairing_rejected` once rejected, `device_unknown`
   once removed, and `proof_replayed` on reuse.

1. **API key**: sent in the `X-Api-Key: <key>` header (preferred, for API clients
   such as DanceSonic), or as the `apiKey=<key>` parameter (Subsonic clients and
   the Android app). The header keeps the key out of URLs and access logs. Keys
   are created with `POST /api/keys`, or by a legacy pairing for apps without device keys. A key has the same
   rights as its user and can be revoked. A key may call the Subsonic API, the
   analysis reads, but not manage the account: creating,
   listing or revoking keys, pairing devices, passkeys, identities and library
   jobs need a signed-in session (`session_required`). The one exception is a
   key a librarian allowed to import analysis results: it may also fetch
   analysis jobs and upload results, in the header only (see [Analysis over
   the API](#analysis-over-the-api)). Every key expires after
   `api_key_ttl_days` (365 by default), is renewed when it is used in its last 30
   days, and is revoked after `api_key_idle_days` (180) without use.
2. **Session token** (`Authorization: Bearer <token>`): issued by a passkey or
   password sign-in on the web page at `/login`.
3. **Device grant token** (`Authorization: DPoP <token>` with a fresh `DPoP` proof):
   an app that signed in with a code (RFC 8628, #93) gets an access token bound
   to the key it proves with, valid 15 minutes. The proof is checked as in method
   0 and must come from the same key, so a stolen token alone is useless. Such a
   request may use `/rest/*` and `/api/*` for reading and streaming, but not
   manage the account. Refresh with `POST /api/device/refresh`: each refresh
   token is single-use and rotates. Using a rotated one again revokes the whole
   grant (`invalid_grant`), and so does 30 days without use. Revoke all grants
   on the account page or with `POST /api/device/revoke`.
4. **Signed stream URL** (`tinysonicStreamUrl`): `GET /api/stream-url?id=so-…` with a
   session or a device grant returns a link to one song that works for 2 hours, carrying `uid`,
   `exp` and `sig` (an HMAC over the song, user and expiry). It is accepted only on
   `/rest/stream` and `/rest/download`, for that song only. A changed or expired
   link gets HTTP 403 with `stream_url_invalid` or `stream_url_expired`. API keys
   cannot mint links. Subsonic clients keep method 1 and do not use this.
5. **Subsonic username and password**: `u` with `p`, plain or `p=enc:<hex>`.
   **Off by default** (#175): such requests get error 42, and API keys are the
   only way in. Set `legacy_password_auth = true` for clients that offer only a
   password option. Token auth (`t` with `s`) is refused with Subsonic error 41
   either way. Password sign-in on `/login` and `/api/login` is not affected.

   **Upgrading:** before #175 password sign-in was on unless the config said
   otherwise. A config without `legacy_password_auth` now refuses Subsonic
   clients that sign in with a password. Give them an API key (account page,
   or `tinysonic pair`), or set `legacy_password_auth = true`.

Send one method per request. An API key (header or query) together with `u`,
`p`, `t` or `s` is refused with Subsonic error 43, as OpenSubsonic's
`apiKeyAuthentication` specifies, and with `credentials_conflict` on the JSON
API, even when the key is valid (#170).

Credentials may be sent in the query string or as a form-encoded POST body.
Only active accounts authenticate; pending and disabled accounts are refused.
That includes signed stream links: one made before its account was disabled
stops working at once (#181).

Passwords are stored as argon2id hashes, with a per-password salt, so a copy of
the database does not reveal them. Each password check costs about 70 ms on a
small host, which is why passkeys or API keys are better for long-lived clients.
Passkeys remain the recommended sign-in for the web UI.

Existing databases are migrated at the next start: stored plaintext passwords
are hashed and the plaintext is removed. The step is idempotent.

The schema version is `PRAGMA user_version`. A database without one runs the
upgrade steps once and is then stamped. Later schema changes are numbered steps
that each run in one transaction with their version bump, so an interrupted
upgrade leaves the previous version.

Passkey-only accounts have no password. They cannot use the password parameter
and an empty password never matches.

A password a person chooses (signup, `user add`, `user set-password` and
invitations) must be 8 to 1024 bytes. The password in the config file is
exempt, so an existing short one keeps working. `user set-password` ends that
account's sessions at once; its API keys stay valid.

### Authentication security posture

The design follows several current best practices, but this is not a security
certification or a claim that every protocol flow fully conforms to its
standard:

- **Phishing-resistant sign-in:** WebAuthn passkeys require user verification.
  Optional OIDC sign-in uses the authorization-code flow with PKCE (S256) and a
  nonce, consistent with the direction of
  [OAuth 2.0 Security Best Current Practice (RFC 9700)](https://www.rfc-editor.org/rfc/rfc9700.html).
- **Password storage:** user passwords use salted Argon2id with 19 MiB memory,
  two iterations and one lane, matching the current
  [OWASP Password Storage Cheat Sheet minimum](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html).
  Login attempts are rate-limited and password hashing concurrency is bounded.
- **Reduced credential exposure:** Subsonic password authentication is off by
  default, HTTPS is required by default, and API keys are stored as hashes,
  expire and can be revoked. Prefer the `X-Api-Key` header; some Subsonic
  clients require a key in the URL, which can leak through client or proxy logs.
- **Device credentials:** device grants have short-lived access tokens bound to
  a device key and rotating refresh tokens. Proofs bind the request method and
  URL and are checked for freshness and replay. The access-token proof
  validation does not currently check the RFC 9449 `ath` claim, so this flow
  should not be described as fully RFC 9449 conformant.

There are also deployment and policy limits to keep in mind. The default
user-chosen password minimum is 8 bytes; the current
[NIST SP 800-63B guidance](https://pages.nist.gov/800-63-4/sp800-63b.html)
specifies 15 characters for a single-factor password (8 when it is used only
as part of multi-factor authentication). Password-failure throttles and the
DPoP replay cache are process-local: they reset on restart and do not
coordinate across multiple server instances.

### Hashing and secret storage

Each kind of secret gets the primitive that fits it. Only hashes are stored,
never the secrets themselves.

| Secret | Stored as | Why |
|---|---|---|
| Passwords | argon2id, per-password salt | People choose them, so guessing is the threat. The slow, salted KDF makes offline guessing expensive. |
| Random tokens (API keys, sessions, pairing and invite codes, device-grant access and refresh tokens) | SHA-256 of the token | They carry 256 random bits, so guessing is infeasible and a slow KDF adds nothing. Switching to a keyed hash would change every stored hash and invalidate every existing key and session. |
| Device-grant device codes | SHA-256 of the code | Random, 256 bits, and not typed by a person. |
| Device-grant user codes (`XXXX-XXXX`) | HMAC-SHA256 under a per-installation key | Only about 38 bits and typed by a person, so an unkeyed hash could be checked offline if the database leaked. The key is what stops that. |

The user-code key is a random 32-byte value, created on first start in
`device-code.key` next to the database, with mode 0600. It is kept out of the
database on purpose: the deploy backup copies `tinysonic.db*`, and a backup then
does not carry the key. Losing the file only cancels grants that are pending at
that moment; delete it and the next start creates a new one. A file that does
not hold a 32-byte key stops the server, so a damaged key is never replaced
silently.

### Hardening the Subsonic API

Subsonic clients send their credentials with every request, including each
stream and cover-art URL. A username and password, or an API key in the URL, is
therefore the weakest part of the server. The protocol offers nothing better:
a Subsonic client cannot ask for a short-lived, per-track link. Our own apps can
(see item 3 under [How auth works](#how-auth-works)), but Subsonic clients stay
on the long-lived key. For a server reachable from the internet:

1. **Serve HTTPS only.** `require_https` is on by default, so plain HTTP gets 426
   on `/rest` and `/api`. A LAN install gets HTTPS too, with `tls_cert` and
   `tls_key` (see [Running over HTTPS](#running-over-https)), so no key or
   password crosses the network in the clear.
2. **Keep password sign-in off for Subsonic clients:** `legacy_password_auth = false`,
   the default. A request with `u` and `p` gets Subsonic error 42, and only API
   keys (or a session) work. A password would otherwise be sent on every call.
3. **Send the key in the `X-Api-Key` header when the client allows it.** A key in
   the query string (`apiKey=`) is written to every proxy access log that records
   the full URL, to the browser history for a link opened in a browser, and to any
   link that is shared. The header keeps it out of all three. Clients that cannot
   set headers have to use the parameter.
4. **Keep query strings out of proxy logs.** The Apache template logs only the
   path (`%U`). nginx's default access log records `$request`, which includes the
   query string; the nginx templates log the path only (`log_format …_nokey`,
   #179): `deploy/nginx.conf` defines the format itself, and
   `deploy/nginx-subpath.conf` needs `deploy/nginx-log-format.conf` in
   `/etc/nginx/conf.d/`. The proxies' error logs still write the full request
   line of a failed request, so keep them readable by root only. The Caddy
   template sets no access log; its comment shows one that drops `p`, `t`, `s`,
   `apiKey`, `sig` and the `X-Api-Key` header.
5. **Use short key lifetimes.** `api_key_ttl_days` (default 365) and
   `api_key_idle_days` (default 180) bound a leaked key. Shorter values suit a
   public server, at the cost of pairing devices again more often. A key can be
   revoked on the account page, and every key shows when it was last used.
6. **Expect the limits to be enforced in code, not left to the client.** Token
   auth (`t` with `s`) is refused with error 41. Repeated wrong passwords are
   slowed and then refused (see [Sign-in limits](#sign-in-limits)). Each refusal
   is logged with a reason code, and the key itself never appears in the log.

A recommended public configuration:

```toml
base_url             = "https://music.example.com"
legacy_password_auth = false
api_key_ttl_days     = 90
api_key_idle_days    = 30
```

**What a leaked Subsonic key can still do.** It can call every Subsonic endpoint
the account may use, until it expires or is revoked: play and read the library,
star, make playlists and scrobble. It cannot create, list or revoke keys, pair
devices, manage passkeys or identities, run library jobs, or mint stream links
(`session_required`). Revoking
the key from the account page ends its access at the next request.

**What is left to do.** A Subsonic client's key is valid for its whole lifetime,
and it reaches the server on every stream and cover-art request. Only our own
apps avoid that, through signed stream links that last 2 hours and cover one
song. Subsonic clients need a shorter key lifetime or a user who revokes the
key after a device is lost.

### Accounts and pairing

**Pairing a device.** The account page shows a QR code for 15 minutes. The app
scans it and creates a key in its Keystore; it sends only the public key with
the token. Like Bluetooth pairing, the phone and the account page (under
"Waiting for confirmation") then show the same six-digit **verification code**,
and the pairing completes only when it is confirmed on **both** sides: with
"Code matches" on the account page, and on the phone, which sends its answer
signed with the new key (`POST /api/pair/confirm`). The order does not matter.

Each side derives the code on its own; it is never sent. The code is the first
four bytes of `SHA-256(token_hash ":" jkt)`, read big-endian, modulo 1,000,000
and zero-padded to six digits. `token_hash` is the lower-case hex SHA-256 of the
token from the QR code and `jkt` the RFC 7638 thumbprint of the device key. Test
vector: token `tsp_example-pairing-token` and jkt
`NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs` give `446284`.

Someone who photographs the QR code and scans it too gets a different code,
because their key differs. A QR code can collect up to three waiting pairings.
The first one confirmed on both sides **uses it up**: every other pairing on it
is rejected (`pairing_rejected`), and further scans get `pairing_token_used`.
Rejecting a pairing on the account page also retires its QR code, so a rejected
device cannot simply scan again; pairings already waiting on it stay open.
The same pairing is also offered as a link, `<base_url>/pair#token=…`, on the
account page beside the QR code. A desktop app with no camera (DanceSonic
Studio) takes the link, or the bare token from it. The token sits in the URL
fragment, so a browser does not send it to the server, and the server's logs
never show it. The `/pair` page only shows the link with a copy button; it does
not complete the pairing. Link and QR code are one token: whichever is used
first counts, and the other is then refused. The link is a pairing secret, like
the QR code.
The account page hides QR code and link as soon as a pairing on them starts
waiting for confirmation, and when their 15 minutes are up; "Show pairing QR
code" makes a new one. Used and expired pairing tokens are deleted a day after
they expire, at the next pairing or in the daily sweep; until then a late
request still learns that the token expired or was used.
Cancelling on the phone leaves the QR code usable. Nothing is granted before
both confirmations, and the wait ends with the QR code's 15 minutes. A paired
device appears under "Devices", where it can be removed at any time. A device
holds no bearer secret, so a copied request or log line is not a key.
`tinysonic device list` and `tinysonic device remove` do the same from the
command line.

The pairing without a device key (an API key for older apps) is refused for a
QR code that a device has already scanned, so it cannot be used to skip the
confirmation. It still works for a fresh QR code.

The JSON endpoints below are described in [`docs/openapi.yaml`](docs/openapi.yaml).

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| POST | `/api/register` | none | Create an account. With `invite` and `password`: active and signed in (returns a session `token`). Without an invite: pending, needs `allow_registration`, and needs a password of 8 to 1024 bytes |
| POST | `/api/keys` | session | Create an API key (shown once). `expires_days` (1 to `api_key_ttl_days`) sets a shorter lifetime; without it the key lives `api_key_ttl_days` |
| GET | `/api/keys` | session | List own keys |
| GET | `/api/stream-url?id=so-…` | session or device grant | Signed stream URL for one song, valid 2 hours. Play it at `/rest/stream.view` or `/rest/download.view` with no other credentials |
| POST | `/api/device/authorize` | none | Start a device grant: returns `device_code`, `user_code` (`XXXX-XXXX`), `interval`, `expires_in` (10 minutes) |
| POST | `/api/device/approve` | session | Approve the `user_code` of a waiting app |
| POST | `/api/device/token` | DPoP proof | Exchange the `device_code` for tokens (`grant_type=urn:ietf:params:oauth:grant-type:device_code`) |
| POST | `/api/device/refresh` | DPoP proof | Rotate the refresh token (`grant_type=refresh_token`) |
| POST | `/api/device/revoke` | session | End every device grant of the account |
| DELETE | `/api/keys/{id}` | session | Revoke an own key |
| POST, DELETE | `/api/keys/{id}/analysis-import` | session, librarian | Allow one own key to fetch analysis jobs and upload results, or take that away; see [Analysis over the API](#analysis-over-the-api) |
| POST | `/api/pair/start` | session | Create a pairing token, its QR payload (`uri`) and its link (`link`) |
| POST | `/api/pair/complete` | token | Redeem a pairing token. With `jwk` (the app's public P-256 key) the pairing waits for both confirmations and no secret is returned (202, `"confirm": true`). Without `jwk` the legacy form returns an API key, for apps that predate device keys |
| POST | `/api/pair/confirm` | proof of the pending key | The device's answer to the verification code: `{"result": "match"}` or `"cancel"`. 200 with the device once both sides confirmed, 202 while the owner has not |
| GET | `/api/device/me` | device proof | The device this proof belongs to. The app polls it while the pairing waits |
| GET | `/api/pair/pending` | session | Pairings waiting for confirmation, each with its `code`, `clientAddress` and both confirmation flags |
| POST | `/api/pair/pending/{id}/confirm` | session | The owner's answer: `{"result": "match"}` (201 with the device, or 202 while the phone has not confirmed) or `"reject"` (also retires the QR code). 410 once the 15 minutes have run out |
| GET | `/api/devices` | session | The account's paired devices |
| DELETE | `/api/devices/{id}` | session | Remove a device; its next request fails with `device_unknown` |
| POST | `/api/passkey/register/begin` · `/finish` | session | Enrol a passkey |
| POST | `/api/passkey/login/begin` · `/finish` | none | Sign in with a passkey |
| POST | `/api/register/passkey/begin` · `/finish` | none | Sign up with an invite and a passkey, no password. The account is created only after the passkey is verified |
| POST | `/api/login` | none | Sign in with username and password. Refused with 429 when the address has failed too often (`Retry-After`), or `server_busy` when all password checks are in use |
| POST | `/api/logout` | Bearer | End a session |
| GET | `/api/sessions` | session | List own sessions (client label, created, last used). A session lasts at most 30 days and ends after 7 days without use |
| DELETE | `/api/sessions/{id}` | session | End one of them |
| DELETE | `/api/sessions` | session | Sign out everywhere: end all own sessions, this one too |
| GET | `/account` | page | Account page: API keys, pairing QR and link, passkeys and linked identities. Redirects to sign-in when there is no session |
| GET | `/pair` | page | Shows a pairing link with a copy button. The token is read from the URL fragment in the browser and never sent to the server |
| POST | `/api/pair/qr` | session | Create a pairing token and return its QR code, SVG by default; PNG with `Accept: image/png` or `?format=png`. The same token's link is in the `X-Pairing-Link` header |
| GET | `/api/passkeys` | session | List own passkeys (`id`, `label`, `createdAt`) |
| DELETE | `/api/passkeys/{id}` | session | Remove an own passkey. Refused (409) when it is the account's last sign-in method |
| GET | `/api/oidc/status` | none | `{"enabled": bool}`, so the page knows whether to offer single sign-on |
| POST | `/api/oidc/begin` | none (`link` needs user) | Start single sign-on. Body: `mode` (`signin`, `link` or `invite`), `client` (`web` or `app`), and `invite` and `username` for `invite`. Returns the provider's `url` |
| GET | `/api/oidc/callback` | state | Provider redirect target. Ends in the sign-in page with a one-time code, or with an error |
| POST | `/api/oidc/exchange` | one-time code | Trade the code for a session `token` (web) or a device `apiKey` (app) |
| GET | `/library` | page | Library page for librarians: statistics, rescan, BPM calculation, duplicates |
| GET | `/api/library/stats` | session | Totals, BPM coverage (tag / calculated / missing), last scan, running scan or job, ffmpeg availability, analysis assignments and tool availability |
| POST | `/api/library/scan` | session | Rescan the music folders, optionally with `{"confirmRemovals": true}` to [remove many missing songs](#missing-and-deleted-files) (409 while a scan or job runs) |
| POST | `/api/library/bpm` | session | Start BPM calculation with the tool assigned to `bpm`, body `{"mode": "missing"}` or `{"mode": "all"}` (all also recalculates; 503 when the tool is not available) |
| POST | `/api/library/analysis` | session | Recalculate analysis, body `{"ids": ["so-…"]}` or `{"all": true}`, optionally `"features": ["key"]` (409 while a scan or job runs; 503 when a tool is not available) |
| GET | `/api/library/analysis/failed` | session | Tracks whose last analysis failed, with tool and error; `?limit=` up to 1000 (default 200). Retry with the POST above |
| GET | `/api/library/scan/failed` | session | Files the scanner could not index (no audio content, or a parser failed), with the reason; `?limit=` up to 1000 (default 200). See [Unreadable files](#unreadable-files) |
| POST | `/api/library/jobs/cancel` | session | Stop the running job after the current track |
| GET | `/api/analysis?id=` | user | Stored analysis of one track; see [Track analysis](#track-analysis) |
| GET | `/api/analysis/jobs` | librarian session or granted key | Job list for an offline folksentia run; see [Analysis over the API](#analysis-over-the-api) |
| POST | `/api/analysis/results` | librarian session or granted key | Import folksentia's result lines; see [Analysis over the API](#analysis-over-the-api) |
| GET | `/api/duplicates` | user | Groups of songs with matching audio fingerprints, with `?include=songs` also their format, size and path; see [Track analysis](#track-analysis) |
| POST | `/api/duplicates/merge` | librarian session | Merge songs into the one to keep, body `{"keep": "so-…", "merge": ["so-…"], "dryRun": true}`; see [Merging duplicates](#merging-duplicates) |
| GET | `/api/duplicates/hidden` | librarian session | The hidden copies and the songs they were merged into |
| POST | `/api/duplicates/show` | librarian session | Make a hidden copy a song again, body `{"id": "so-…"}` (409 when its file is gone) |
| GET, POST | `/api/smart-playlists` | user | List own smart playlists, or create one; see [Smart playlists](#smart-playlists) |
| GET, PUT | `/api/smart-playlists/{id}` | user | Read one with its number of songs, or replace its rules |
| POST | `/api/smart-playlists/preview` | user | Count the songs of rules without storing them |
| GET | `/api/oidc/identities` | session | List linked identities |
| DELETE | `/api/oidc/identities/{id}` | session | Unlink an identity. Refused (409) when it is the account's last sign-in method |

The QR code encodes `tinysonic://pair?server=<base_url>&token=<token>`. The app
posts the token to `/api/pair/complete` and stores the returned key.

Passkeys need HTTPS (or `localhost`) and `base_url`. Without `base_url` the
passkey endpoints return 503, and every other method keeps working. A passkey
must verify its user (PIN, fingerprint or face) at registration and at every
sign-in; an authenticator that only checks presence is refused (#199).

The endpoints that start a sign-in or a pairing without credentials
(`/api/passkey/login/begin`, `/api/oidc/begin`, `/api/device/authorize`) allow 10
requests per address at once and one more every 5 seconds; above that they
answer 429 `rate_limited` with `Retry-After`. The device token poll allows 30
at once and two a second, and answers `slow_down` above that. IPv6 clients are
counted per /64. Pending passkey ceremonies and OIDC flows are capped at 1000
each; when full, a new one gets 503 `server_busy` (#168, #178).

`/api/passkey/login/begin` answers `no_passkey` for a name without an active
account with passkeys, so it tells whether a name has passkey sign-in; the
limit above bounds how fast names can be tried.

### Account page

`/account` is the place for a signed-in user to connect the Android app and
manage sign-in. After sign-in the browser goes there. It offers:

- **Pairing QR**, generated only when the button is pressed. It is an SVG
  (PNG as fallback) that works once and expires after fifteen minutes.
- **Approve a device**: type the code an app shows (RFC 8628 device grant, #93),
  and end all apps that signed in with a code.
- **API keys**: create one with a label and an optional expiry (shown once),
  list them, and revoke them.
- **Passkeys**: add one with a name, list them, and remove them.
- **Single sign-on identities**, when `oidc` is configured: link and unlink.

The page keeps the session in `sessionStorage` and calls the JSON API with a
Bearer token. It contains no secrets of its own.

### Single sign-on

Set the `[oidc]` table to sign in through an identity provider such as Keycloak
or Authentik. Discovery reads the endpoints from `issuer`, so only the issuer,
`client_id` and (for confidential clients) `client_secret` are needed:

```toml
base_url = "https://music.example.com"

[oidc]
issuer        = "https://auth.example.com/realms/main"
client_id     = "tinysonic"
client_secret = "…"   # optional for public clients
```

Register `<base_url>/api/oidc/callback` as the redirect URI with the provider.
The flow is Authorization Code with PKCE and a nonce, checked on the ID token.

Accounts are never created by the provider on its own:

- **Sign-in** works only for an identity already linked to an account.
- **Linking** (`mode=link`) attaches an identity to the signed-in account.
  An identity held by another account is refused.
- **Invitations** (`mode=invite`) create an account bound to the invited
  username. The invitation is spent only after the identity is verified. Such
  an account has no password and uses the identity, or a passkey, to sign in.

A successful sign-in does not hand tokens to the browser or app. The callback
gives a one-time code, valid for a minute, which the client exchanges: the web
page receives a session, and the app receives its own device API key, as with
QR pairing. The code is in the URL fragment for the web and in the
`tinysonic://oidc` redirect for the app. The provider's tokens are never stored
or put in a URL.

## Sign-in limits

Failed password attempts are limited per client address, and registration
attempts (`POST /api/register`) spend the same budget: a taken username is
answered with 409 `username_taken`, and probing names or invitation codes is
slowed and then refused like password guessing (#190). The first five
attempts from an address are answered at once. After that, one more is allowed
each second, and the rest get HTTP 429 with `Retry-After` before any password
is checked. Each failure also waits 10 ms, doubling for each consecutive
failure up to 100 ms, so guessing gets no faster. The wait is the same whether
the username exists or not. A correct password gives its attempt back, so a
client that sends its password with every request is not throttled. Keys and
sessions are not limited.

Each attempt spends its budget before the password is hashed, so a burst of
parallel guesses cannot all pass. At most two password hashes run at once. When
both are busy, the request gets HTTP 429 with `Retry-After: 1` and error code
`server_busy`, and it is not counted as a failure. A password longer than 1024
bytes is refused without hashing.

Every failed attempt writes one line to the log:

```
WARN auth failed ip=198.51.100.7 reason=password path=/rest/ping
```

`reason` is `password`, `unknown-user`, `not-active`, `rate-limit` or `busy`. The line
never holds the username, the password or the query string.

Behind a reverse proxy, the address is the proxy's unless you say otherwise.
List the proxy in `trusted_proxies`, and tinysonic takes the client address
from the rightmost `X-Forwarded-For` entry that is not itself a trusted proxy.
The nginx examples in `deploy/` append that header. Only list proxies you
control: a header from anywhere else is ignored.

`deploy/fail2ban/` has a filter for that line and a jail: 50 failures in a
minute bans the address for an hour. Apply the ban where clients connect. Behind
a reverse proxy that is the proxy's host, not the tinysonic host.

```toml
trusted_proxies = ["127.0.0.1", "::1"]
```

### Request bodies

A request body is limited to 1 MiB (the analysis results upload has its own
limit); a JSON body over it is answered with 413 `too_large`. A JSON body must
be one JSON value, sent as `application/json` (or without a Content-Type);
other types get 415 and trailing data `invalid_json` (#195). The body is also
limited in how long it may take to arrive (#172): 30 seconds without any
data, 2 minutes in all, or 10 minutes for the analysis results upload. A
client that sends its body more slowly is cut off. Only the body is timed:
streams, long-polls and the device relay may run as long as they need.

## Security headers and pages

Every response carries `X-Frame-Options: DENY` and `X-Content-Type-Options:
nosniff`, so no other site can frame tinysonic, including the sign-in page.
That includes the HTTPS refusals below (#191).
The web pages have no inline script or style. Their scripts and stylesheets
are served from `/static/` and the policy is `'self'` only, with
`base-uri 'none'` and `object-src 'none'` (#201). A reverse proxy
should not add `'unsafe-inline'` to that policy.

Every response also carries `Referrer-Policy: no-referrer`, so the URL of a
page (which can hold a key) is not sent to other sites, and a
`Permissions-Policy` that turns off camera, microphone, geolocation, payment
and USB. Passkeys are not affected by that policy.

The Subsonic and API responses (`/rest/*` and `/api/*`) carry
`Cache-Control: no-store`, except `stream` and `download`
(`private, max-age=3600`) and `getCoverArt` (`private, max-age=86400`). Those
are private, so the client may keep them, but a shared cache may not.
`GET /api/analysis` is the exception that may be kept: `private, no-cache`
with an ETag, so the client revalidates and gets `304 Not Modified` while the
stored analysis is unchanged (#233). Its 202 answers (still pending) carry no
ETag.

## Public pages

Four pages are public, and they describe the server only. The library is never
listed.

- `/` shows an information page to browsers: the name, description, version,
  contact, a link to the source repository, the OpenAPI description and the
  endpoint list (both on GitHub), and links to the Impressum and sign-in. Other
  clients, such as `curl`, still get the plain-text banner.
- `/impressum` renders `impressum_file`, a Markdown file. goldmark converts it,
  and raw HTML in the file is not passed through. Without the setting the page
  is not found.
- `/robots.txt` disallows `/rest/`, `/api/`, `/login`, `/account` and `/library`.
- `/sitemap.xml` lists `/` and `/impressum` with the absolute addresses from
  `base_url`. It is not found when `base_url` is not set.

The sign-in, account and library pages send `X-Robots-Tag: noindex`.

```toml
base_url = "https://music.example.com"

[site]
name          = "Folk Cloud"
description   = "Private library of folk recordings for the dance group."
contact       = "admin@example.com"
impressum_file = "impressum.md"   # relative paths resolve from this file's directory
lang          = "en"              # page language (BCP 47)
impressum_lang = "de"             # the Impressum's, when it differs
```

Under `base_path`, all four pages are served under that prefix. Crawlers only
read `robots.txt` from the host root, so a subpath deployment needs one there:
the nginx, Apache and Caddy templates in `deploy/` have a commented block that
serves tinysonic's at `/robots.txt` for a host without its own. A host with its
own copies the `Disallow` and `Sitemap` lines into it (#201).

With `base_url` set, `/` and `/impressum` carry a canonical link and OpenGraph
tags (title, description, address). All public pages have an icon
(`/static/favicon.svg`). `lang` and `impressum_lang` set the page language
(default `en`; the Impressum follows `lang` unless set). `/` sends
`Vary: Accept`, since browsers get the page and other clients the banner.
Static files carry an `ETag`, so a revalidating browser gets 304.

## Serving under a subpath

Set `base_path` to serve tinysonic under a prefix of an existing site, for
example `https://example.com/folksonic`:

```toml
base_url  = "https://example.com/folksonic"
base_path = "/folksonic"
```

tinysonic then answers at `/folksonic/rest/…`, `/folksonic/api/…` and
`/folksonic/login`. The reverse proxy must pass the prefix through unchanged
(see `deploy/nginx-subpath.conf`, `deploy/apache-subpath.conf` and
`deploy/Caddyfile`); it does not need to
strip it.
Subsonic clients take the full address as the server URL. Passkeys are not
affected, since the RP ID is the hostname only.

The device relay (`/api/relay/connect`) is a WebSocket. The proxy must forward
the `Upgrade` and `Connection` headers for that path alone. Apache needs
`ProxyPass … upgrade=websocket` on that path, placed before the general
`/folksonic` line, and nginx needs an exact `location` with the upgrade headers.
Without this the relay answers 400 (#161). Caddy needs nothing extra. For the
Apache setup of the production server described under Deployment, `make apache HOST=<host>` adds the lines to the
HTTPS vhost (see `deploy/remote.sh`).

## Running over HTTPS

HTTPS can come from a reverse proxy (nginx, Caddy or Apache; templates in
`deploy/`) or from tinysonic itself. Passkeys require HTTPS.

**On a LAN, tinysonic serves HTTPS itself.** Run `tinysonic cert`. It makes a
self-signed certificate for the host in `base_url` with its own key, which is
not shared with other installs, and prints the lines to add to the config:

```toml
base_url = "https://192.168.1.10:4533"
tls_cert = "/etc/tinysonic/tls/cert.pem"
tls_key  = "/etc/tinysonic/tls/key.pem"
```

Browsers and other clients do not trust a self-signed certificate. The pairing
QR code carries the certificate's pin (`pin=sha256/…`), so the app trusts this
server and no other certificate. A device set up by typing an address and
password has no pin: run `tinysonic cert fingerprint` and confirm the value in
the app before trusting the server. The certificate lasts 10 years; renewing it
changes the pin, so devices pair again. Use `--force` only for that.

With `tls_cert` set, the server accepts only HTTPS. A plain HTTP request gets
the TLS listener's own refusal, not a 426.

**Behind a proxy.** Bind tinysonic to `127.0.0.1` so only the proxy can reach
it, set `base_url` to the proxy's public address, and list the proxy in
`trusted_proxies`. Leave `tls_cert` unset.

**Enforcement.** `require_https` refuses plain HTTP on every endpoint. It is on
by default. A request counts as HTTPS if it arrived over TLS, or if a trusted
proxy says `X-Forwarded-Proto: https`. Refused requests get:

- `/api/*`: HTTP 426 with `{"error": "https_required", …}`;
- `/rest/*`: HTTP 426 with the Subsonic envelope, error 0;
- browser pages (GET): HTTP 301 to the same path on the `base_url` address,
  without the query parameters that carry secrets (`u`, `p`, `t`, `s`,
  `apiKey`, `sig`, `uid`, `exp`, `invite`, `token`, `code`). When `base_url`
  is not an `https://` address there is nowhere safe to send the browser, and
  the answer is HTTP 403: the request's own `Host` header is never used.

The paths are matched below `base_path`, so `/folksonic/rest/…` is answered
as `/rest/…` (#191).

With `require_https` on, every HTTPS response carries
`Strict-Transport-Security: max-age=31536000` (#180), whether the server
terminates TLS itself or a trusted proxy says `X-Forwarded-Proto: https`. It
has no `includeSubDomains`. Under a subpath the header still applies to the
whole host name, as HSTS always does.

A request from the server itself (loopback, with no `X-Forwarded-For` header,
as the deploy health check sends) is allowed. A request a proxy passed on
carries `X-Forwarded-For`, so it is never treated as local.

**Rollout on an existing public server.** Before turning enforcement on, the
proxy must send `X-Forwarded-Proto` (the Apache snippet does, with
`RequestHeader set`) and `trusted_proxies` must list it. Otherwise every
request through the proxy is refused, and the server logs a warning at start.
Every proxy template sends `Strict-Transport-Security` as well, so browsers
keep to HTTPS once they have used it. Apache and Caddy replace tinysonic's
header; the nginx templates hide it (`proxy_hide_header`), so it is not sent
twice.

Request logs record the path only; credentials in the query string or form
body are never written to the log.

## Deployment

Example files are in [`deploy/`](deploy/):

- `tinysonic.service`: systemd unit with a dedicated `tinysonic` user, a state
  directory under `/var/lib/tinysonic`, and sandboxing. Verify with
  `systemd-analyze verify deploy/tinysonic.service`. It sets
  `OOMPolicy=continue`, so when the kernel kills an analysis tool for memory,
  the kill is recorded as a failed run and the server keeps running. Without
  it, systemd stops the whole service. `MemoryHigh=` and `MemoryMax=` are
  commented out; they cap the service and its tools together, so set them
  only with room for the other services on the host.
- `tinysonic-watch.sh`, `tinysonic-watch.service`, `tinysonic-watch.timer`:
  a timer that runs every 10 minutes and logs a `tinysonic-watch` line at
  priority crit when `tinysonic.service` restarts or its last result changes
  (for example to `oom-kill`). Set `NOTIFY_CMD` in a drop-in to send the same
  message elsewhere, such as by mail or ntfy. Check with
  `journalctl -t tinysonic-watch`.
- `folksonic.toml`: config for serving under `/folksonic` of an existing site
  (`base_path`, `host = "127.0.0.1"`, `port = 4534`, state under
  `/var/lib/tinysonic`).
- `nginx-subpath.conf`: nginx locations to `include` in an existing site's
  `server` block, for `/folksonic` next to other services, with gzip for
  JSON responses.
- `apache-subpath.conf`: the same for Apache, including gzip for JSON (a
  `<Location>` type list replaces the global one, so it lists the text types
  too).
- `nginx.conf`: TLS reverse proxy for a domain of its own, with streaming
  enabled and the same 1 MiB body limit as tinysonic.
- `Caddyfile`: the same proxy with automatic certificates, plus the subpath
  block as a commented snippet.

The deploy examples use port 4534 so tinysonic can share a host with
Navidrome, whose default is 4533 (also tinysonic's built-in default). Keep
`host` at `127.0.0.1` so only the proxy can reach tinysonic, and set
`base_url` to the proxy's public address.

### Logging

The server logs to stderr at four levels, and `log_level` (or `--log-level`)
sets the lowest one written:

| Level   | What |
|---------|------|
| `debug` | Scan progress (`scan: walking <dir>`), song cache preload |
| `info`  | One line per request, startup (`listening on`), `scan complete`, migrations, files the watcher adds, updates or removes |
| `warn`  | Unreadable files or directories, a missing music directory, disabled passkeys, a config with a secret readable by others, BPM and analysis failures for single songs, 5xx answers |
| `error` | Database errors, files that cannot be streamed, failed scans or watcher, startup failures |

Under systemd (detected through `JOURNAL_STREAM`) each line starts with its
syslog priority and has no timestamp of its own, so journald stores the level
and the time:

```bash
journalctl -u tinysonic -o short-iso        # with times
journalctl -u tinysonic -p warning          # warnings and errors only
```

Elsewhere each line starts with the local time, and every level but `info` is
named (`2026/11/04 21:29:14 WARN …`). The startup banner is printed only when
stdout is a terminal. Query strings are never logged, because they can carry
credentials. A request that has an `id` parameter also shows it (`id=so-…`), so
stream lines name their track; only a plain token is shown.

A refused credential is logged as `auth failed ip=… reason=… path=…`, which the
Fail2ban filter in `deploy/fail2ban` reads. The reason is one of the refusal
codes below. A revoked key is logged at warn, the others at info; a password
failure keeps its existing reasons (`password`, `unknown-user`, `not-active`,
`rate-limit`) at warn.

For a revoked, idle or expired key the line also names the key's id and label
(`key=7 label="old phone"`), so an administrator can find it with
`tinysonic user keys`. The key itself is never logged.

### Refusal codes

A refused request says why, with a code clients can branch on. On the JSON
API the body is `{"error": "<code>", "message": "<text>"}`. On Subsonic
endpoints the answer keeps the envelope with error 40 and the message
(43 for `credentials_conflict`). The
message text is for people; apps should not parse it.

Every other JSON API error has the same shape (#194). Errors clients may need
to tell apart have a code of their own (`database_error`, `invalid_json`,
`librarian_required`, `registration_disabled`, `passkeys_unavailable`,
`no_passkey`, `ceremony_expired`, `sso_not_configured`, `sso_unavailable`,
`last_sign_in_method`, `job_running`, `no_job_running`, `import_running`,
`tool_unavailable`, `username_taken`, `too_many_players`); the rest have the generic code of their
status: `bad_request`, `unauthorized`, `forbidden`, `not_found`,
`method_not_allowed` (with `Allow`), `conflict`,
`too_large`, `unsupported_media_type`, `rate_limited`, `internal_error` or
`unavailable`. Before #194, these errors had only `error`, holding the text.
A 401 carries `WWW-Authenticate: Bearer realm="tinysonic"`, and an unknown
`/api` path is a JSON 404 (#193). The device flow's `/api/device/token` and
`/api/device/refresh` keep the RFC 8628 shape (`{"error": "authorization_pending"}` and so on).

| Code | Meaning |
|---|---|
| `credentials_required` | No credentials were sent |
| `credentials_conflict` | An API key was sent together with `u`, `p`, `t` or `s` (Subsonic error 43) |
| `key_unknown` | The API key does not match any key |
| `key_revoked` | The key was revoked |
| `key_idle` | The key was revoked for going unused (`api_key_idle_days`) |
| `key_expired` | The key is past its lifetime |
| `session_unknown`, `session_expired` | The web session token is unknown, or expired (30 days, or 7 days unused) |
| `user_disabled` | The account is disabled |
| `scope_forbidden` | The key may not be used for this request (a key with a scope, such as the removed analysis worker keys) |
| `session_required` | The request needs a signed-in session, not an API key (account and library management) |
| `analysis_import_required` | `/api/analysis/jobs` and `/api/analysis/results` take a librarian's session, or the key a librarian allowed to import analysis results, in `X-Api-Key`: a key without that grant, a key in the URL or a device is refused (403). Logged as a refused credential |
| `stream_url_expired` | The signed stream link is past its expiry; ask `/api/stream-url` for a new one (403) |
| `token_expired` | The device grant's access token is past its 15 minutes; refresh it with `/api/device/refresh`. Logged as a failed credential; the response is 401 |
| `token_invalid` | The device grant's access token is unknown, belongs to another key, or its grant was revoked; sign in on the device again. Logged as a failed credential; the response is 401 |
| `stream_url_invalid` | The signed stream link was changed, is for another song, or its key was rotated (403) |
| `proof_invalid` | A device proof is malformed, signed by another key, or for another method or URL (401) |
| `proof_replayed` | A device proof's `jti` was used before (401) |
| `pairing_pending` | The pairing waits for its confirmation on the phone, the account page, or both (401) |
| `pairing_rejected` | The pairing was rejected on the account page or on the phone, or another device used the QR code first (401, 409) |
| `pairing_token_used` | The QR code was used up by a confirmed device or retired by a rejection; create a new one (409) |
| `pairing_busy` | Three devices already wait on this QR code (429) |
| `device_unknown` | The device was removed, or its key was never paired (401) |
| `password_invalid`, `rate_limited` | Subsonic `u`/`p` sign-in failed, or too many failures |
| `server_busy` | The server is checking other passwords right now; retry after `Retry-After` (429). The attempt is not counted as a failure |
| `pairing_expired`, `pairing_invalid` | A pairing code is past its 15 minutes, or unknown or already used |
| `invite_expired`, `invite_invalid` | An invitation code is past its 7 days, or unknown, used or revoked |
| `https_required` | Plain HTTP while `require_https` is on |

Access logs written by Apache leave out query strings too. See the comments in
`deploy/apache-subpath.conf`, which also say which host settings are needed.

A request line ends with the client name (`c`), the signed-in user and, for a
failed Subsonic answer (which is still HTTP 200), its error code, each only
when known:

```
GET /folksonic/rest/getAlbum.view 200 1801B 3.1ms minimal client=DanceSonic user=ademin
GET /folksonic/rest/ping.view 200 162B 210ms client=DSub err=40
```

Client names are cut to 64 characters, and characters other than letters,
digits and `._-+/:@` become `_`.

### Deploying with make

The `Makefile` builds a static Linux binary and installs it over ssh. The ssh
user needs sudo rights on the server; the server needs `curl` and systemd,
but no Go.

```bash
make setup  HOST=me@music.example.com   # once
make deploy HOST=me@music.example.com   # every release
```

- `setup` creates the `tinysonic` user and `/etc/tinysonic`, installs and
  enables the unit, and installs `deploy/folksonic.toml` as
  `/etc/tinysonic/tinysonic.toml` unless a config already exists. Edit
  `music_dirs` and `base_url` there, then add `deploy/nginx-subpath.conf` to
  the site's nginx config (and `deploy/nginx-log-format.conf` to
  `/etc/nginx/conf.d/`). Re-running it updates the unit and keeps the config.
  The installed config sets `trusted_proxies` for a proxy on the same host.
- `deploy` runs `make check` (build, vet, gofmt, tests), builds
  `dist/tinysonic`, installs it as `/usr/local/bin/tinysonic` (keeping the old
  one as `tinysonic.prev`), restarts the service and waits for
  `<base_path>/rest/ping` to answer on the configured host and port. Behind a
  proxy (`host` on loopback) it also sends the ping as the proxy passes it on,
  with `X-Forwarded-For` and `X-Forwarded-Proto: https`, which only works
  when `trusted_proxies` lists the proxy. If either fails, the previous binary
  is restored. Finally it pings the public `base_url` and warns if that fails,
  since the proxy is outside its reach (#174).
- `deploy` refuses, before installing anything, a config that serves behind
  a proxy (`host` on loopback, or `base_path` set) without `trusted_proxies`:
  `require_https` would refuse every proxied request, and every client would
  share the proxy's address in the sign-in limits and in fail2ban (#174).
- `rollback` restores `tinysonic.prev`; `status` and `logs` show the unit's
  state and journal.

Set `GOARCH=arm64` for an ARM server. The reverse proxy is never changed by
`make`. The server-side steps are in `deploy/remote.sh`.

The Makefile builds with `GOGC=20 GOFLAGS='-p=1 -gcflags=all=-c=1'`, which
keeps the compiler under about 750 MB of RAM. With Go's defaults, compiling the
SQLite package needs well over 1 GB and is killed on small servers. Settings
from the environment take precedence; `make build GOFLAGS= GOGC=` builds at
full speed on a bigger machine.

## Format coverage

Tag extraction (title, artist, album, genre, year, track, disc, embedded art)
covers everything dhowden/tag supports: `mp3`, `m4a`/`mp4`/`aac`/`alac`,
`flac`, `ogg` (Vorbis).

Duration + bitrate are decoded per format:

| Format             | Duration / bitrate |
| ------------------ | ------------------ |
| `mp3`              | ✅ frame scan      |
| `flac`             | ✅ StreamInfo      |
| `ogg` (Vorbis)     | ✅ OGG granule     |
| `opus`             | ✅ OGG granule (48 kHz) |
| `m4a`/`mp4`/`alac` | ✅ moov/mvhd       |
| `aac`              | ✅ frame scan (ADTS) or moov/mvhd (MP4) |
| `wav`              | ✅ format chunk    |
| `aiff`             | ✅ COMM chunk      |
| `wv`               | ✅ block headers (not DSD) |
| `wma`              | ✅ file properties |
| `ape`/`mpc`        | ⚠️ duration shown as 0 — files still index + stream fine |

For the unsupported formats the file is still registered and streamed; only the
UI duration display degrades.

### Leaving files out

These are not part of the library (#269, #281):

- A folder with a file named `.tinysonicignore`, and everything below it.
- What matches a pattern in `scan_exclude`. A pattern without a slash matches the
  name of a file or folder at any depth; one with a slash matches the path from
  the music folder, where `*` stands for one part of it. Everything below a
  matching folder is left out. Upper and lower case differ.
- Names that start with a dot, such as `.Trash-1000` and `.stversions`, unless
  `scan_hidden` is set, and always the `._` files of macOS. Names that go on with
  another dot or a digit (`...And Justice for All`, `.38 Special`) are titles and
  not hidden.
- MP4 files with a video track. Covers and chapter images do not count as video.
  The file is listed among the unreadable ones with the reason `video file`.

A folder listed in `music_dirs` is scanned in any case, unless the marker is in the
folder itself.

**Songs already in the library that are left out from now on are removed by the
next scan, with their stars and playlist entries**, like songs whose files were
deleted. The watcher follows a marker file within a second. Removing the marker
brings the songs back, without their stars and playlist entries.

### Unreadable files

The scanner reads a file's first bytes before any tag or audio parser sees it
(#219). The content must be one of the formats above, whatever the name says:

- A file with an audio name but other content (text, an image, a broken
  download) is not indexed.
- Audio under another format's extension, such as FLAC named `.mp3`, is
  indexed as what it is, with that format's content type and duration probe,
  and the scan logs a warning. Ogg Opus named `.ogg` is indexed as `opus`
  without a warning.

A parser that fails on a file (a Go panic in a tag, duration or cover reader)
no longer stops the server: the file is skipped and the scan goes on. Tags
larger than 36 MiB are ignored, and the file is indexed with names from its
path.

Such files are recorded with their size and modification time, and neither
the scan nor the watcher tries them again until they change. A song indexed
before its file became unreadable keeps its entry. `getScanStatus` reports the
count as `scanFailures`, and librarians list the files with
`GET /api/library/scan/failed`.

## Development

```sh
make check                  # build, vet, gofmt and tests (what CI runs)
go run ./cmd/tinysonic --config smolsonic.toml
```

`make` sets `GOGC=20` and `GOFLAGS=-p=1 -gcflags=all=-c=1`, which the
SQLite-to-WebAssembly package needs to compile on a machine with a few gigabytes
of RAM. Without `make`, set the same variables yourself. On a larger machine,
`make build GOFLAGS= GOGC=` builds at full speed.

Project layout:

```
cmd/tinysonic/                 entry point and subcommands (user, invite, pair, analysis, device, stream, cert)
internal/
  cli/                         flag parsing, startup banner
  config/                      TOML loader and defaults
  db/                          schema, numbered migrations (user_version), FTS5, SQLite pragmas
  models/                      Artist / Album / Song / Playlist row types
  audioinfo/                   per-format duration and bitrate probers
  lyrics/                      LRC parser for timed lyrics
  scanner/                     WalkDir scan, tag extraction, cover art, watcher, IDs
  logging/                     leveled logging (log/slog), journald priorities
  bpm/                         built-in tempo estimator, ffmpeg decoding
  analysis/                    per-track analysis: tool adapters, job selection, stored values
  users/                       accounts, API keys, invites, pairing, sessions, passkeys, device grants
  passwords/                   argon2id password hashing
  dpop/                        DPoP proofs (RFC 9449) for device requests
  tlscert/                     self-signed certificates for `tinysonic cert`
  server/
    server.go                  routing, CORS, request logging, song cache
    auth.go                    caller resolution: API key, session, device proof, Subsonic credentials
    handlers.go                Subsonic endpoint handlers
    repo.go                    database/sql queries
    response.go                Subsonic JSON envelope helpers
    library.go                 /library page, /api/library/*, background analysis jobs
    analysis.go                GET /api/analysis
    cover_size.go              getCoverArt size steps, scaled copies cached under sized/
    ratelimit.go               sign-in failure limit, stream slots, client address
    site.go                    public pages: info, Impressum, robots.txt, sitemap
    …                          passkeys, single sign-on, device relay, remote playback, grants
```

## Authors

- **Tsiry Sandratraina** ([@tsirysndr](https://github.com/tsirysndr)) wrote the
  upstream [tinysonic](https://github.com/tsirysndr/tinysonic) and its
  [smolsonic](https://github.com/tsirysndr/smolsonic) predecessor, which this
  project is ported from.
- **[@ademant](https://github.com/ademant)** maintains this repository and
  wrote most changes since the port, including accounts, sign-in and pairing, the
  librarian and analysis features, the release packaging and the documentation.

Contributions are welcome; see [CONTRIBUTING.md](CONTRIBUTING.md). Dependabot
updates dependencies automatically.

## License

MIT.
