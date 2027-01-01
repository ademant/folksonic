package server

import (
	"context"
	"database/sql"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/tsirysndr/tinysonic/internal/analysis"
	"github.com/tsirysndr/tinysonic/internal/config"
	"github.com/tsirysndr/tinysonic/internal/logging"
	"github.com/tsirysndr/tinysonic/internal/scanner"
	"github.com/tsirysndr/tinysonic/internal/tlscert"
	"github.com/tsirysndr/tinysonic/internal/users"
)

// State is shared by all handlers.
type State struct {
	// codeKey keys the user codes of device grants; see users.LoadOrCreateCodeKey.
	codeKey []byte
	// relay routes frames between a user's devices (#159); the zero value is ready.
	relay     relayHub
	Pool      *sql.DB
	MusicDirs []string
	// stream caches the key that signs stream URLs; see streamurl.go.
	stream streamSecretCache
	// tlsPin is the pin of the served certificate, empty over plain HTTP; the
	// pairing QR carries it (PairURI).
	tlsPin string
	// proofs remembers DPoP proof ids so a proof is used once (devices.go).
	proofs users.ProofReplay
	// nowPlaying holds the players' reports in memory (nowplaying.go).
	nowPlaying nowPlayingStore
	// radios holds the open radio sessions (radio.go, #246).
	radios radioStore
	// SongTags is the allowlist of file tags exposed on songs (song_tags).
	SongTags []string
	// IgnoredArticles are the leading words skipped when indexing artists
	// (ignored_articles). Nil means DefaultIgnoredArticles.
	IgnoredArticles []string
	CoversDir       string
	// FFmpegPath is the configured ffmpeg for BPM calculation (ffmpeg_path).
	FFmpegPath string
	// Analysis assigns analysis features to tools ([analysis]). Nil means
	// the default: built-in BPM on FFmpegPath, started by hand.
	Analysis *analysis.Plan
	// jobs runs background analysis jobs.
	jobs jobRunner
	// imports lets one analysis results upload run at a time (#163);
	// uploadDir is where uploads are spooled ("" for the system temp dir)
	// and analysisUploadMaxMB their limit (analysis_upload_max_mb).
	imports             importGate
	uploadDir           string
	analysisUploadMaxMB int
	// dups is the last duplicate search (GET /api/duplicates).
	dups     duplicateIndex
	Progress *scanner.Progress

	// BaseURL is the public address clients reach the server at; it is
	// embedded in pairing QR codes. Empty means derive it from the request.
	BaseURL string
	// Site describes the server on the public pages (config [site]).
	Site config.Site
	// BasePath is the mount point (base_path), "" for the root.
	BasePath string
	// impressumHTML is the rendered impressum_file; impressumOK is false when
	// there is no usable file, and then /impressum is not found.
	impressumHTML template.HTML
	impressumOK   bool
	// auth throttles failed password attempts per client address.
	auth authLimiter
	// beginLimit and pollLimit throttle the public sign-in and pairing
	// endpoints per address (#168, #178); Start sets their rates.
	beginLimit, pollLimit authLimiter
	// streams counts audio streams in progress. maxStreams and
	// maxStreamsPerUser are its caps (zero means none).
	streams           streamLimiter
	maxStreams        int
	maxStreamsPerUser int
	// transcodeEnabled, transcodeFormats and transcodeSem configure on-request
	// transcoding in stream (#245). The semaphore caps the transcodes at once.
	transcodeEnabled bool
	transcodeFormats []string
	transcodeSem     chan struct{}
	// transcodes keeps finished transcodes, nil when the cache is off.
	transcodes *transcodeCache
	// trusted lists the reverse proxies whose X-Forwarded-For is believed.
	trusted []netip.Prefix
	// httpsRequired refuses plain HTTP on every endpoint; see httpsGate.
	httpsRequired bool
	// legacyPasswordOff refuses Subsonic u+p sign-in (legacy_password_auth).
	// The zero value allows it, as the default does.
	legacyPasswordOff bool
	// AllowRegistration enables self-registration. New accounts stay pending
	// until an administrator approves them with `tinysonic user approve`.
	AllowRegistration bool

	webAuthn   *webauthn.WebAuthn
	ceremonies *ceremonyStore
	// sso is nil unless the oidc block is configured.
	sso *oidcService

	// songCache maps a song id to its (path, content_type). Populated lazily
	// on cache miss and warmed in the background at startup. Bypassing the DB
	// for streams is what keeps first-byte latency under client timeouts on
	// slow hardware (WASM SQLite on armv6 is the dominant cost otherwise).
	songCache sync.Map
	// songCacheGen counts evictions. A reader stores what it read from the
	// database only if no eviction happened since it started reading, so a
	// slow preload or lookup cannot put back a path a scan just removed
	// (#197).
	songCacheGen atomic.Uint64
}

func (s *State) ignoredArticles() []string {
	if s.IgnoredArticles == nil {
		return strings.Fields(DefaultIgnoredArticles)
	}
	return s.IgnoredArticles
}

type songRef struct {
	Path        string
	ContentType string
}

func (s *State) lookupSong(ctx context.Context, id string) (path, contentType string, found bool, err error) {
	if v, ok := s.songCache.Load(id); ok {
		r := v.(songRef)
		return r.Path, r.ContentType, true, nil
	}
	gen := s.songCacheGen.Load()
	song, err := repoFindSong(ctx, s.Pool, id)
	if err != nil {
		return "", "", false, err
	}
	if song == nil {
		// A signed URL for a song that was merged into another one (#288).
		kept, err := repoMergedInto(ctx, s.Pool, []string{id})
		if err != nil || kept[id] == "" {
			return "", "", false, err
		}
		return s.lookupSong(ctx, kept[id])
	}
	s.cacheSong(gen, id, songRef{Path: song.Path, ContentType: song.ContentType})
	return song.Path, song.ContentType, true, nil
}

// cacheSong stores ref unless an eviction happened since gen was read.
// The check and the store are not one step, so an eviction can still slip in
// between; the stream handler's evictSong on a failed open covers that case.
func (s *State) cacheSong(gen uint64, id string, ref songRef) bool {
	if s.songCacheGen.Load() != gen {
		return false
	}
	s.songCache.Store(id, ref)
	return true
}

// evictSong drops a song from the cache. The scanner and the watcher call it
// for every song they insert, update or remove (scanner.Progress.SetSongChanged).
func (s *State) evictSong(id string) {
	s.songCacheGen.Add(1)
	s.songCache.Delete(id)
}

// preloadSongs warms the cache at startup. It stops at the first eviction:
// the rows it is reading may be older than the scan that evicted, and the
// rest of the cache fills on demand.
func (s *State) preloadSongs(ctx context.Context) {
	gen := s.songCacheGen.Load()
	rows, err := s.Pool.QueryContext(ctx, "SELECT id, path, content_type FROM songs")
	if err != nil {
		logging.Errorf("song cache preload: %v", err)
		return
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, path, ct string
		if err := rows.Scan(&id, &path, &ct); err != nil {
			continue
		}
		if !s.cacheSong(gen, id, songRef{Path: path, ContentType: ct}) {
			logging.Debugf("song cache: preload stopped after %d entries, the library changed", n)
			return
		}
		n++
	}
	logging.Debugf("song cache: %d entries preloaded", n)
}

func Start(ctx context.Context, cfg *config.Config, pool *sql.DB, progress *scanner.Progress) error {
	codeKey, err := users.LoadOrCreateCodeKey(filepath.Join(filepath.Dir(cfg.DatabasePath), "device-code.key"))
	if err != nil {
		return fmt.Errorf("device code key: %w", err)
	}
	s := &State{
		codeKey:             codeKey,
		Pool:                pool,
		BaseURL:             cfg.BaseURL,
		Site:                cfg.Site,
		BasePath:            cfg.BasePath,
		AllowRegistration:   cfg.AllowRegistration,
		MusicDirs:           cfg.MusicDirs,
		SongTags:            cfg.SongTags,
		IgnoredArticles:     strings.Fields(cfg.IgnoredArticles),
		FFmpegPath:          cfg.FFmpegPath,
		CoversDir:           cfg.CoversDir,
		Progress:            progress,
		Analysis:            analysis.NewPlan(cfg.Analysis, cfg.FFmpegPath),
		uploadDir:           uploadDirFor(cfg.DatabasePath),
		analysisUploadMaxMB: cfg.AnalysisUploadMaxMB,
	}
	// The duplicate search is not started here: it takes tens of seconds and
	// a few hundred MB on a large library, and nothing needs it at startup.
	// The first GET /api/duplicates starts it (see APIDuplicates).
	// Scans and watcher updates leave songs without a music hash (#282).
	afterChange := func() {
		if err := scanner.HashPending(ctx, pool, progress); err != nil && ctx.Err() == nil {
			logging.Errorf("music hash: %v", err)
		}
	}
	if s.Analysis.Auto {
		// Scans and watcher updates queue analysis of what they changed.
		hash := afterChange
		afterChange = func() { s.queueAnalysis(); hash() }
	}
	progress.SetAfterChange(afterChange)
	go afterChange() // covers a startup scan that finished before this
	progress.SetSongChanged(s.evictSong)
	go s.preloadSongs(ctx)
	if cfg.ScanEvery > 0 {
		go s.scheduleScans(ctx, cfg.ScanEvery, time.Minute)
	}
	s.impressumHTML, s.impressumOK = renderImpressum(cfg.Site.ImpressumFile)
	s.legacyPasswordOff = !cfg.LegacyPasswordAuth
	if cfg.BaseURL == "" {
		logging.Warnf("base_url is not set: signed stream links, pairing codes and the device flow take their address from the request's Host header; set base_url to the address clients use")
	}
	if cfg.LegacyPasswordAuth {
		logging.Warnf("legacy_password_auth = true: Subsonic clients may sign in with u and p, which puts the password in every request URL")
	} else {
		logging.Infof("Subsonic sign-in: API keys only (legacy_password_auth = false); u and p get error 42")
	}
	s.httpsRequired = cfg.HTTPSRequired()
	if s.httpsRequired && len(cfg.TrustedProxies) == 0 {
		logging.Warnf("require_https is on but trusted_proxies is empty: requests from a reverse proxy are refused; list the proxy's address there")
	}
	users.KeyTTL = time.Duration(cfg.APIKeyTTLDays) * 24 * time.Hour
	users.KeyIdle = time.Duration(cfg.APIKeyIdleDays) * 24 * time.Hour
	if err := users.BackfillKeyLifetimes(ctx, pool, users.KeyTTL); err != nil {
		return fmt.Errorf("api key lifetimes: %w", err)
	}
	go s.maintainKeys(ctx)
	s.maxStreams = cfg.MaxStreams
	s.transcodeEnabled = cfg.Transcoding.Enabled
	s.transcodeFormats = cfg.Transcoding.Formats
	s.transcodeSem = make(chan struct{}, transcodeLimit(cfg.Transcoding))
	if t := cfg.Transcoding; t.Enabled && t.CacheMaxMB > 0 {
		c, err := newTranscodeCache(ctx, t.CacheDir, int64(t.CacheMaxMB)<<20, s.transcodeSem)
		if err != nil {
			// Transcoding works without it.
			logging.Errorf("transcode cache is off: %v", err)
		} else {
			s.transcodes = c
		}
	}
	s.maxStreamsPerUser = cfg.MaxStreamsPerUser
	for _, p := range cfg.TrustedProxies {
		if pr, err := config.ParseTrustedProxy(p); err == nil {
			s.trusted = append(s.trusted, pr)
		}
	}

	// A bad base_url disables passkeys but must not stop the server: password
	// and API-key access keep working.
	wa, err := newWebAuthn(cfg.BaseURL)
	if err != nil {
		logging.Warnf("passkeys disabled: %v", err)
	}
	s.webAuthn = wa
	s.ceremonies = &ceremonyStore{m: map[string]ceremony{}}
	s.beginLimit.burst, s.beginLimit.refill = beginBurst, beginRefill
	s.pollLimit.burst, s.pollLimit.refill = pollBurst, pollRefill
	if cfg.OIDC.Enabled() {
		s.sso = newOIDCService(cfg.OIDC, cfg.BaseURL)
	}

	handler := mountAt(cfg.BasePath, cacheDefaults(s.routes()))

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	srv := &http.Server{
		Addr: addr,
		// securityHeaders is outside httpsGate, so refusals carry them too (#191).
		Handler:           requestLogger(securityHeaders(s.httpsGate(corsMiddleware(limitBody(handler))))),
		ReadHeaderTimeout: 15 * time.Second,
		ErrorLog:          logging.StdLogger(slog.LevelWarn),
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if cfg.TLSCert != "" {
		pin, err := tlscert.Pin(cfg.TLSCert)
		if err != nil {
			return fmt.Errorf("tls_cert: %w", err)
		}
		s.tlsPin = pin
		logging.Infof("listening on %s (HTTPS, certificate pin %s)", addr, pin)
		if err := srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey); err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	}
	logging.Infof("listening on %s", addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// corsMiddleware allows any origin, method and header. Credentials travel in
// the query string or form body, never in cookies, so the response does not
// need Access-Control-Allow-Credentials. Reflecting the origin together with
// that header would let any site read responses for anyone who holds the
// credentials, which this avoids.
// corsMethods are the methods browser clients may use (#220). PUT is an API
// method (the device relay registry).
const corsMethods = "GET, HEAD, POST, PUT, DELETE, OPTIONS"

// corsRequestHeaders are the request headers a browser preflight may allow. A
// wildcard does not cover Authorization in a preflight, so they are listed.
const corsRequestHeaders = "Authorization, Content-Type, X-Api-Key, DPoP, Range, Prefer, If-None-Match, If-Modified-Since"

// corsMiddleware sets the CORS headers and answers preflights. An OPTIONS that
// is not a preflight goes to the routes, so an endpoint answers with its own
// Allow header (#220). Subsonic paths keep the 204 with GET, HEAD and POST:
// their handlers accept any method, so the mux cannot tell them apart.
func corsMiddleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Expose-Headers", exposedHeaders)
		if r.Method != http.MethodOptions {
			h.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Methods", corsMethods)
			w.Header().Set("Access-Control-Allow-Headers", corsRequestHeaders)
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// The base path may be in front of /rest/, so match it anywhere.
		if strings.Contains(r.URL.Path, "/rest/") {
			w.Header().Set("Allow", "GET, HEAD, POST, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// limitBody caps request bodies. Subsonic only needs small form posts (playlist
// edits), so anything larger is rejected before it is read into memory. The
// analysis results upload applies its own, configurable limit
// (APIAnalysisResults).
//
// It also bounds how long reading a body may take (boundBodyRead, #172).
func limitBody(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, resultsPath) {
			boundBodyRead(w, r, bodyUploadTimeout)
			h.ServeHTTP(w, r)
			return
		}
		boundBodyRead(w, r, bodyTotalTimeout)
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		h.ServeHTTP(w, r)
	})
}

// requestLogger emits one log line per request: method, path, status, bytes,
// duration, then client, user and Subsonic error code when known (see
// reqLog), at info level (warn for a 5xx). Middleware ordering matters: keep
// this outermost so the recorded status reflects what the client sees.
func requestLogger(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rl := &reqLog{}
		rw := &recordedResponse{ResponseWriter: w, status: http.StatusOK, log: rl}
		h.ServeHTTP(rw, withReqLog(r, rl))
		if rl.client == "" {
			// The request did not authenticate (or failed before it did).
			rl.client = r.URL.Query().Get("c")
		}
		// Path only: the query string carries p=, t= and s= credentials and
		// must never reach the log.
		mode := ""
		if rw.Header().Get("Preference-Applied") != "" {
			mode = " minimal"
		}
		// A 5xx is a server fault; everything else, 4xx included, is normal
		// traffic.
		level := slog.LevelInfo
		if rw.status >= 500 {
			level = slog.LevelWarn
		}
		logging.Logf(level, "%s %s %d %dB %s%s%s%s", r.Method, r.URL.Path, rw.status, rw.bytes, time.Since(start), mode, songIDField(r), rl.fields())
	})
}

// songIDField is " id=<song id>" for the id parameter of a request, so stream
// and analysis lines name their track (the Apache log cannot). Only a plain
// token is logged: the parameter is client input, and no credential is ever
// named id.
func songIDField(r *http.Request) string {
	id := r.URL.Query().Get("id")
	if id == "" || len(id) > 64 {
		return ""
	}
	for _, c := range id {
		if !(c == '-' || c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return ""
		}
	}
	return " id=" + id
}

type recordedResponse struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
	log         *reqLog
}

// Unwrap lets http.ResponseController reach the connection, for the WebSocket
// relay to hijack it (#159).
func (r *recordedResponse) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recordedResponse) WriteHeader(s int) {
	if r.wroteHeader {
		return
	}
	r.status = s
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(s)
}

func (r *recordedResponse) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.wroteHeader = true
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

// Flush passes through to the underlying ResponseWriter for http.ServeContent
// streaming and chunked responses.
func (r *recordedResponse) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ReadFrom delegates to the underlying ResponseWriter's ReadFrom when present,
// which lets net/http use sendfile(2) for stream/cover responses. Without this
// passthrough, io.Copy in http.ServeContent falls back to userspace Read/Write
// loops — a major CPU hit on slow hardware.
func (r *recordedResponse) ReadFrom(src io.Reader) (int64, error) {
	if !r.wroteHeader {
		r.wroteHeader = true
	}
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		n, err := rf.ReadFrom(src)
		r.bytes += n
		return n, err
	}
	n, err := io.Copy(writerOnly{r.ResponseWriter}, src)
	r.bytes += n
	return n, err
}

// writerOnly hides the ResponseWriter's ReadFrom so io.Copy doesn't recurse
// when we fall back to the non-sendfile path.
type writerOnly struct{ io.Writer }

// requireAuth returns true when the request authenticated; it has already
// written the error response when this returns false.
// requireCaller is requireAuth for handlers that act on behalf of a specific
// account (stars, playlists). It returns that account.
func (s *State) requireCaller(w http.ResponseWriter, r *http.Request) (users.User, bool) {
	u, ok := s.authenticate(r)
	if !ok {
		s.writeAuthFailure(w, r)
		return users.User{}, false
	}
	return u, true
}

func (s *State) requireAuth(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := s.authenticate(r); !ok {
		s.writeAuthFailure(w, r)
		return false
	}
	return true
}

// queryFirst is a convenience for endpoints that take many params on the
// query string — both GET and POST are routed identically and the Subsonic
// spec puts params in the query string regardless of method.
func queryFirst(r *http.Request, key string) string {
	return strings.TrimSpace(params(r).Get(key))
}

// queryAll returns every value for the given key, in the order they appeared.
func queryAll(r *http.Request, key string) []string {
	return params(r)[key]
}

// params returns the request parameters from the query string and, for POST,
// the form-encoded body. Subsonic clients may send either, so every handler
// reads through here rather than r.URL.Query().
func params(r *http.Request) url.Values {
	_ = r.ParseForm() // on error, r.Form still holds the query-string values
	return r.Form
}

// routes registers every endpoint at its root-relative path. Start mounts the
// result under base_path when one is set.
func (s *State) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)

	// register adds a JSON endpoint; registerRaw one that returns binary data
	// (audio, images), which minimal mode and Vary: Prefer do not apply to.
	// Each takes GET and POST, HEAD too unless it changes state (#192).
	registerRaw := func(name string, h http.HandlerFunc) {
		h = restMethods(name, s.followMerged(h))
		mux.HandleFunc("/rest/"+name, h)
		mux.HandleFunc("/rest/"+name+".view", h)
	}
	register := func(name string, h http.HandlerFunc) {
		registerRaw(name, subsonicJSON(h))
	}
	// An unknown Subsonic endpoint answers in the envelope, not plain text (#193).
	mux.HandleFunc("/rest/", subsonicJSON(func(w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusNotFound, 70, "Unknown endpoint: "+strings.TrimPrefix(r.URL.Path, "/rest/"))
	}))

	// System
	register("ping", s.Ping)
	register("getLicense", s.GetLicense)
	register("tokenInfo", s.GetTokenInfo)
	register("getOpenSubsonicExtensions", s.GetOpenSubsonicExtensions)
	register("getUser", s.GetUser)
	register("getMusicFolders", s.GetMusicFolders)
	register("getScanStatus", s.GetScanStatus)
	register("startScan", s.StartScan)
	register("tinysonicLibraryInfo", s.TinysonicLibraryInfo)
	register("getLibraryChanges", s.GetLibraryChanges)
	register("tinysonicSkip", s.TinysonicSkip)
	register("startRadio", s.StartRadio)
	register("getRadioSongs", s.GetRadioSongs)

	// Library — tag browsing
	register("getArtists", s.GetArtists)
	register("getArtist", s.GetArtist)
	register("getAlbum", s.GetAlbum)
	register("getSong", s.GetSong)
	register("getAlbumList2", s.GetAlbumList2)
	register("getAlbumList", s.GetAlbumList)

	// Folder browsing
	register("getIndexes", s.GetIndexes)
	register("getMusicDirectory", s.GetMusicDirectory)

	// Genres
	register("getGenres", s.GetGenres)
	register("getSongsByGenre", s.GetSongsByGenre)

	// Lists
	register("getRandomSongs", s.GetRandomSongs)
	register("getStarred", s.GetStarred)
	register("getStarred2", s.GetStarred2)

	// Playback
	registerRaw("stream", s.Stream)
	registerRaw("download", s.Stream)
	registerRaw("getCoverArt", s.GetCoverArt)
	register("scrobble", s.Scrobble)
	register("getNowPlaying", s.GetNowPlaying)
	register("updateNowPlaying", s.UpdateNowPlaying)

	// Search
	register("search3", s.Search3)
	register("search2", s.Search2)

	// Playlists
	register("getPlaylists", s.GetPlaylists)
	register("getPlaylist", s.GetPlaylist)
	register("createPlaylist", s.CreatePlaylist)
	register("updatePlaylist", s.UpdatePlaylist)
	register("deletePlaylist", s.DeletePlaylist)

	// Starring
	register("star", s.Star)
	register("setRating", s.SetRating)
	register("unstar", s.Unstar)

	// Personal BPM
	register("setUserBpm", s.SetUserBpm)

	// Artist / album info stubs
	register("getArtistInfo", s.GetArtistInfo)
	register("getArtistInfo2", s.GetArtistInfo2)
	register("getAlbumInfo", s.GetAlbumInfo)
	register("getAlbumInfo2", s.GetAlbumInfo2)
	register("getSimilarSongs", s.GetSimilarSongs)
	register("getSimilarSongs2", s.GetSimilarSongs2)
	register("getSonicSimilarTracks", s.GetSonicSimilarTracks)
	register("findSonicPath", s.FindSonicPath)
	register("getTopSongs", s.GetTopSongs)
	register("getLyrics", s.GetLyrics)
	register("getLyricsBySongId", s.GetLyricsBySongId)
	register("getBookmarks", s.GetBookmarks)
	register("createBookmark", s.CreateBookmark)
	register("deleteBookmark", s.DeleteBookmark)
	register("getPlayQueue", s.GetPlayQueue)
	register("savePlayQueue", s.SavePlayQueue)
	register("getPlayQueueByIndex", s.GetPlayQueueByIndex)
	register("savePlayQueueByIndex", s.SavePlayQueueByIndex)

	// Account and device management (JSON, not Subsonic)
	mux.HandleFunc("POST /api/register", s.APIRegister)
	mux.HandleFunc("POST /api/keys", s.APICreateKey)
	mux.HandleFunc("GET /api/keys", s.APIListKeys)
	mux.HandleFunc("GET /api/stream-url", s.APIStreamURL)
	mux.HandleFunc("GET /api/device/me", s.APIDeviceMe)
	mux.HandleFunc("POST /api/device/authorize", s.APIDeviceAuthorize)
	mux.HandleFunc("POST /api/device/token", s.APIDeviceToken)
	mux.HandleFunc("POST /api/device/refresh", s.APIDeviceRefresh)
	mux.HandleFunc("POST /api/device/approve", s.APIDeviceApprove)
	mux.HandleFunc("POST /api/device/revoke", s.APIDeviceRevoke)
	mux.HandleFunc("GET /api/remote/players", s.APIRemotePlayers)
	mux.HandleFunc("POST /api/remote/players/{id}/state", s.APIRemoteReport)
	mux.HandleFunc("GET /api/remote/players/{id}/commands", s.APIRemoteCommands)
	mux.HandleFunc("POST /api/remote/players/{id}/commands", s.APIRemoteSend)
	mux.HandleFunc("GET /api/relay/devices", s.APIRelayDevices)
	mux.HandleFunc("PUT /api/relay/devices/{id}", s.APIRelayPutDevice)
	mux.HandleFunc("DELETE /api/relay/devices/{id}", s.APIRelayDeleteDevice)
	mux.HandleFunc("GET /api/relay/connect", s.APIRelayConnect)
	mux.HandleFunc("GET /api/pair/pending", s.APIPendingPairings)
	mux.HandleFunc("POST /api/pair/pending/{id}/confirm", s.APIConfirmPendingPairing)
	mux.HandleFunc("POST /api/pair/confirm", s.APIPairConfirm)
	mux.HandleFunc("GET /api/devices", s.APIListDevices)
	mux.HandleFunc("DELETE /api/devices/{id}", s.APIRemoveDevice)
	mux.HandleFunc("DELETE /api/keys/{id}", s.APIRevokeKey)
	mux.HandleFunc("POST /api/keys/{id}/analysis-import", s.APIGrantAnalysisImport)
	mux.HandleFunc("DELETE /api/keys/{id}/analysis-import", s.APIRemoveAnalysisImport)
	mux.HandleFunc("POST /api/pair/start", s.APIPairStart)
	mux.HandleFunc("POST /api/pair/complete", s.APIPairComplete)
	mux.HandleFunc("POST /api/passkey/register/begin", s.APIPasskeyRegisterBegin)
	mux.HandleFunc("POST /api/passkey/register/finish", s.APIPasskeyRegisterFinish)
	mux.HandleFunc("POST /api/register/passkey/begin", s.APIRegisterPasskeyBegin)
	mux.HandleFunc("POST /api/register/passkey/finish", s.APIRegisterPasskeyFinish)
	mux.HandleFunc("POST /api/passkey/login/begin", s.APIPasskeyLoginBegin)
	mux.HandleFunc("POST /api/passkey/login/finish", s.APIPasskeyLoginFinish)
	mux.HandleFunc("POST /api/login", s.APILogin)
	mux.HandleFunc("POST /api/logout", s.APILogout)
	mux.HandleFunc("GET /api/sessions", s.APIListSessions)
	mux.HandleFunc("DELETE /api/sessions", s.APIRevokeAllSessions)
	mux.HandleFunc("DELETE /api/sessions/{id}", s.APIRevokeSession)
	mux.HandleFunc("POST /api/pair/qr", s.APIPairQR)
	mux.HandleFunc("GET /api/passkeys", s.APIListPasskeys)
	mux.HandleFunc("DELETE /api/passkeys/{id}", s.APIRemovePasskey)
	mux.HandleFunc("GET /api/oidc/status", s.APIOIDCStatus)
	mux.HandleFunc("POST /api/oidc/begin", s.APIOIDCBegin)
	mux.HandleFunc("GET /api/oidc/callback", s.APIOIDCCallback)
	mux.HandleFunc("POST /api/oidc/exchange", s.APIOIDCExchange)
	mux.HandleFunc("GET /api/oidc/identities", s.APIListIdentities)
	mux.HandleFunc("DELETE /api/oidc/identities/{id}", s.APIUnlinkIdentity)
	mux.HandleFunc("GET /login", s.ServeLoginPage)
	mux.HandleFunc("GET /account", s.ServeAccountPage)
	mux.HandleFunc("GET /pair", s.ServePairPage)
	mux.HandleFunc("GET /library", s.ServeLibraryPage)
	mux.HandleFunc("GET /impressum", s.ServeImpressum)
	mux.HandleFunc("GET /static/{name}", s.ServeStatic)
	mux.HandleFunc("GET /robots.txt", s.ServeRobots)
	mux.HandleFunc("GET /sitemap.xml", s.ServeSitemap)
	mux.HandleFunc("GET /api/library/stats", s.APILibraryStats)
	mux.HandleFunc("POST /api/library/scan", s.APILibraryScan)
	mux.HandleFunc("POST /api/library/bpm", s.APILibraryBPM)
	mux.HandleFunc("POST /api/library/analysis", s.APILibraryAnalysis)
	mux.HandleFunc("GET /api/library/analysis/failed", s.APILibraryFailed)
	mux.HandleFunc("GET /api/library/scan/failed", s.APILibraryScanFailed)
	mux.HandleFunc("GET /api/analysis", s.APIAnalysis)
	mux.HandleFunc("GET /api/analysis/jobs", s.APIAnalysisJobs)
	mux.HandleFunc("POST /api/analysis/results", s.APIAnalysisResults) // resultsPath
	mux.HandleFunc("GET /api/duplicates", s.APIDuplicates)
	mux.HandleFunc("POST /api/duplicates/merge", s.APIDuplicatesMerge)
	mux.HandleFunc("GET /api/duplicates/hidden", s.APIDuplicatesHidden)
	mux.HandleFunc("POST /api/duplicates/show", s.APIDuplicatesShow)
	mux.HandleFunc("GET /api/smart-playlists", s.APISmartPlaylists)
	mux.HandleFunc("POST /api/smart-playlists", s.APISmartCreate)
	mux.HandleFunc("POST /api/smart-playlists/preview", s.APISmartPreview)
	mux.HandleFunc("GET /api/smart-playlists/{id}", s.APISmartGet)
	mux.HandleFunc("PUT /api/smart-playlists/{id}", s.APISmartUpdate)
	mux.HandleFunc("POST /api/library/jobs/cancel", s.APILibraryCancel)
	return apiFallback(mux)
}

// mountAt serves h under prefix, so /rest/ping becomes prefix+"/rest/ping". The
// bare prefix redirects to prefix+"/". An empty prefix returns h unchanged.
func mountAt(prefix string, h http.Handler) http.Handler {
	if prefix == "" {
		return h
	}
	outer := http.NewServeMux()
	outer.Handle(prefix+"/", http.StripPrefix(prefix, h))
	outer.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
	})
	return outer
}

// maintainKeys revokes keys that have gone unused for KeyIdle and deletes
// expired pairing tokens, at start and once a day, and logs each revoked key
// so an administrator can see it.
func (s *State) maintainKeys(ctx context.Context) {
	sweep := func() {
		revoked, err := users.RevokeIdleKeys(ctx, s.Pool, users.KeyIdle)
		if err != nil {
			logging.Warnf("api key idle check failed: %v", err)
		}
		for _, k := range revoked {
			logging.Infof("api key revoked: idle id=%d label=%q", k.ID, k.Label)
		}
		if n, err := users.PrunePairingTokens(ctx, s.Pool, time.Now()); err != nil {
			logging.Warnf("pairing token cleanup failed: %v", err)
		} else if n > 0 {
			logging.Infof("pairing tokens: %d expired removed", n)
		}
		if n, err := users.PruneSessions(ctx, s.Pool, time.Now()); err != nil {
			logging.Warnf("session cleanup failed: %v", err)
		} else if n > 0 {
			logging.Infof("sessions: %d expired or idle removed", n)
		}
	}
	sweep()
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweep()
		}
	}
}
