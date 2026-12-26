package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/settingscontract"
	"github.com/Silo-Server/silo-server/internal/settingskeys"
	"github.com/Silo-Server/silo-server/internal/userdb"
	"github.com/Silo-Server/silo-server/internal/userstore"
	"github.com/Silo-Server/silo-server/internal/watchsync"
)

type testUserStoreProvider struct {
	store userstore.UserStore
}

func (p testUserStoreProvider) ForUser(context.Context, int) (userstore.UserStore, error) {
	return p.store, nil
}

func (p testUserStoreProvider) Close() error { return nil }

type testPlaybackFileResolver struct {
	file *models.MediaFile
}

type firstBlockingSessionManager struct {
	*playback.SessionManager
	blocked atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (m *firstBlockingSessionManager) UpdateStreamState(sessionID string, state playback.SessionStreamState) error {
	return m.SessionManager.UpdateStreamState(sessionID, state)
}

func (m *firstBlockingSessionManager) ApplyReplacementIfRoute(
	sessionID string,
	expected playback.TranscodeRoute,
	replacement playback.SessionReplacement,
) (playback.SessionReplacementRollback, bool, error) {
	if m.blocked.CompareAndSwap(false, true) {
		close(m.entered)
		<-m.release
	}
	return m.SessionManager.ApplyReplacementIfRoute(sessionID, expected, replacement)
}

func (m *firstBlockingSessionManager) ApplyReplacement(
	sessionID string,
	replacement playback.SessionReplacement,
) (playback.SessionReplacementRollback, error) {
	if m.blocked.CompareAndSwap(false, true) {
		close(m.entered)
		<-m.release
	}
	return m.SessionManager.ApplyReplacement(sessionID, replacement)
}

func (r testPlaybackFileResolver) GetByID(context.Context, int) (*models.MediaFile, error) {
	return r.file, nil
}

type mapPlaybackFileResolver struct {
	files map[int]*models.MediaFile
}

func (r mapPlaybackFileResolver) GetByID(_ context.Context, id int) (*models.MediaFile, error) {
	return r.files[id], nil
}

type testPlaybackFileVersionFetcher struct {
	byContent map[string][]*models.MediaFile
	byEpisode map[string][]*models.MediaFile
}

func (f testPlaybackFileVersionFetcher) GetByContentID(_ context.Context, id string) ([]*models.MediaFile, error) {
	return f.byContent[id], nil
}

func (f testPlaybackFileVersionFetcher) GetByEpisodeID(_ context.Context, id string) ([]*models.MediaFile, error) {
	return f.byEpisode[id], nil
}

type allowAllPlaybackItemAccess struct{}

func (allowAllPlaybackItemAccess) EnsureAccessible(
	context.Context,
	string,
	catalog.AccessFilter,
) error {
	return nil
}

type recordingPlaybackWatchScrobbler struct {
	starts []watchsync.ScrobbleEvent
	pauses []watchsync.ScrobbleEvent
	stops  []watchsync.ScrobbleEvent
}

func (s *recordingPlaybackWatchScrobbler) ScrobbleStart(_ context.Context, event watchsync.ScrobbleEvent) error {
	s.starts = append(s.starts, event)
	return nil
}

func (s *recordingPlaybackWatchScrobbler) ScrobblePause(_ context.Context, event watchsync.ScrobbleEvent) error {
	s.pauses = append(s.pauses, event)
	return nil
}

func (s *recordingPlaybackWatchScrobbler) ScrobbleStop(_ context.Context, event watchsync.ScrobbleEvent) error {
	s.stops = append(s.stops, event)
	return nil
}

type testEpisodeLookup struct {
	episode *models.Episode
}

func (l testEpisodeLookup) GetByID(context.Context, string) (*models.Episode, error) {
	return l.episode, nil
}

func newPlaybackTestStore(t *testing.T) userstore.UserStore {
	t.Helper()

	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	// An in-memory SQLite database belongs to one connection. A second pooled
	// connection opens a fresh, schema-less database, so any concurrent or
	// interleaved query would see missing tables; pin the pool to one.
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = db.Close()
	})

	if err := userdb.InitSchema(db); err != nil {
		t.Fatalf("init schema: %v", err)
	}

	store := userdb.NewSQLiteUserStore(db)
	if err := store.CreateProfile(context.Background(), userstore.Profile{ID: "profile-1", Name: "Main"}); err != nil {
		t.Fatalf("create profile: %v", err)
	}

	return store
}

func newAuthorizedPlaybackContext() context.Context {
	ctx := context.Background()
	ctx = apimw.SetClaims(ctx, &auth.Claims{UserID: 1, Role: "user", TokenType: auth.TokenTypeAccess})
	return apimw.SetProfileID(ctx, "profile-1")
}

func TestHeaderAuthenticatedMediaEnforcesHLSOwnerOnEveryRequest(t *testing.T) {
	manager := playback.NewSessionManager(0, 0)
	manager.RegisterReconstructed(&playback.Session{
		ID:                        "secure-hls-session",
		UserID:                    1,
		PlayMethod:                playback.PlayTranscode,
		RequireMediaAuthorization: true,
	})
	manager.RegisterReconstructed(&playback.Session{
		ID:         "legacy-hls-session",
		UserID:     1,
		PlayMethod: playback.PlayTranscode,
	})
	handler := NewPlaybackHandler(manager)

	type endpoint struct {
		name   string
		handle func(http.ResponseWriter, *http.Request)
		path   func(string) string
		params func(string) map[string]string
	}
	endpoints := []endpoint{
		{
			name:   "manifest",
			handle: handler.HandleGetTranscodeManifest,
			path: func(id string) string {
				return "/api/v1/playback/transcode/" + id + "/master.m3u8"
			},
			params: func(id string) map[string]string { return map[string]string{"session_id": id} },
		},
		{
			name:   "segment",
			handle: handler.HandleGetTranscodeSegment,
			path: func(id string) string {
				return "/api/v1/playback/transcode/" + id + "/segment/seg_00001.m4s"
			},
			params: func(id string) map[string]string {
				return map[string]string{"session_id": id, "name": "seg_00001.m4s"}
			},
		},
	}

	request := func(endpoint endpoint, sessionID string, userID int) *http.Request {
		req := httptest.NewRequest(http.MethodGet, endpoint.path(sessionID), nil)
		if userID != 0 {
			ctx := apimw.SetClaims(req.Context(), &auth.Claims{
				UserID: userID, Role: "user", TokenType: auth.TokenTypeAccess,
			})
			req = req.WithContext(ctx)
		}
		routeCtx := chi.NewRouteContext()
		for key, value := range endpoint.params(sessionID) {
			routeCtx.URLParams.Add(key, value)
		}
		return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	}

	for _, endpoint := range endpoints {
		t.Run(endpoint.name, func(t *testing.T) {
			for _, test := range []struct {
				name      string
				sessionID string
				userID    int
				want      int
			}{
				{name: "secure missing auth", sessionID: "secure-hls-session", want: http.StatusUnauthorized},
				{name: "secure wrong owner", sessionID: "secure-hls-session", userID: 2, want: http.StatusForbidden},
				// The media process is intentionally absent in this unit fixture;
				// reaching 404 proves the authenticated owner passed the gate.
				{name: "secure owner accepted", sessionID: "secure-hls-session", userID: 1, want: http.StatusNotFound},
				// Legacy UUID-bearer behavior remains unchanged.
				{name: "legacy missing auth accepted", sessionID: "legacy-hls-session", want: http.StatusNotFound},
			} {
				t.Run(test.name, func(t *testing.T) {
					rr := httptest.NewRecorder()
					endpoint.handle(rr, request(endpoint, test.sessionID, test.userID))
					if rr.Code != test.want {
						t.Fatalf("status = %d body=%s, want %d", rr.Code, rr.Body.String(), test.want)
					}
				})
			}
		})
	}
}

func withPlaybackRouteParam(req *http.Request, key, value string) *http.Request {
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add(key, value)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
}

func writePlaybackTestFFmpeg(t *testing.T) string {
	return writePlaybackTestFFmpegSleep(t, "30")
}

func writePlaybackTestFFmpegSleep(t *testing.T, sleepSeconds string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "fake-ffmpeg.sh")
	// Discovery and one-frame smoke commands finish immediately. Only a
	// transport stays alive; exec keeps it one process so cancellation closes
	// its pipes without waiting for an orphaned shell child.
	// A generation may append a second output after the playlist (a copy
	// remux's first-video-packet framecrc), so find the playlist anywhere in
	// the arguments instead of assuming it is last.
	script := "#!/bin/sh\n" +
		"playlist=\"\"\n" +
		"for arg in \"$@\"; do case \"$arg\" in *.m3u8) playlist=\"$arg\" ;; esac; done\n" +
		"case \" $* \" in *\" -bsfs \"*|*\" -encoders \"*|*\" -f null - \"*) exit 0 ;; esac\n" +
		"case \"$playlist\" in\n" +
		"  *.m3u8) out=\"$(dirname \"$playlist\")\"; mkdir -p \"$out\"; " +
		"printf '\\000\\000\\000\\010ftyp\\000\\000\\000\\010moov' > \"$out/init.mp4\"; printf x > \"$out/seg_0.m4s\"; " +
		"printf x > \"$out/seg_1.m4s\"; printf x > \"$out/seg_2.m4s\"; " +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-TARGETDURATION:2\\n" +
		"#EXT-X-MEDIA-SEQUENCE:0\\n#EXT-X-MAP:URI=\"init.mp4\"\\n" +
		"#EXTINF:2.0,\\nseg_0.m4s\\n#EXTINF:2.0,\\nseg_1.m4s\\n" +
		"#EXTINF:2.0,\\nseg_2.m4s\\n' > \"$playlist\" ;;\n" +
		"esac\n" +
		playbackTestFFmpegProgress +
		"exec sleep " + sleepSeconds + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return path
}

func writePlaybackTestFFmpegFailingAfterFirstStart(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "fake-ffmpeg.sh")
	countPath := filepath.Join(dir, "started")
	script := "#!/bin/sh\n" +
		"if [ -e \"" + countPath + "\" ]; then echo 'intentional successor failure' >&2; exit 1; fi\n" +
		": > \"" + countPath + "\"\n" +
		"last=\"\"\n" +
		"for arg in \"$@\"; do last=\"$arg\"; done\n" +
		"out=\"$(dirname \"$last\")\"; mkdir -p \"$out\"\n" +
		"printf '\\000\\000\\000\\010ftyp\\000\\000\\000\\010moov' > \"$out/init.mp4\"; printf x > \"$out/seg_0.m4s\"; " +
		"printf x > \"$out/seg_1.m4s\"; printf x > \"$out/seg_2.m4s\"\n" +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-TARGETDURATION:2\\n" +
		"#EXT-X-MEDIA-SEQUENCE:0\\n#EXT-X-MAP:URI=\"init.mp4\"\\n" +
		"#EXTINF:2.0,\\nseg_0.m4s\\n#EXTINF:2.0,\\nseg_1.m4s\\n" +
		"#EXTINF:2.0,\\nseg_2.m4s\\n' > \"$last\"\n" +
		playbackTestFFmpegProgress +
		"exec sleep 30\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fail-after-first fake ffmpeg: %v", err)
	}
	return path
}

func writePlaybackTestFFmpegAlwaysFailing(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "failing-ffmpeg.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'intentional startup failure' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write failing fake ffmpeg: %v", err)
	}
	return path
}

func writePlaybackTestFFmpegNeverReady(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "not-ready-ffmpeg.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatalf("write not-ready fake ffmpeg: %v", err)
	}
	return path
}

func playbackTestConfig(ffmpegPath, transcodeDir string) func() config.PlaybackConfig {
	return func() config.PlaybackConfig {
		return config.PlaybackConfig{
			FFmpegPath:       ffmpegPath,
			TranscodeDir:     transcodeDir,
			TranscodeEnabled: true,
		}
	}
}

// playbackTestConfigNoTranscode is playbackTestConfig with server transcoding
// disabled. The planner reads TranscodeEnabled from the config snapshot the
// handler holds (production wires it to the live config), not from the settings
// store, so a test that wants the "transcoding disabled" policy must set it on
// the config rather than in the settings repo.
func playbackTestConfigNoTranscode(transcodeDir string) func() config.PlaybackConfig {
	base := playbackTestConfig("", transcodeDir)
	return func() config.PlaybackConfig {
		cfg := base()
		cfg.TranscodeEnabled = false
		return cfg
	}
}

func requireWorkerRoutingV3(handler *PlaybackHandler) {
	previous := handler.PlaybackConfig
	handler.PlaybackConfig = func() config.PlaybackConfig {
		var cfg config.PlaybackConfig
		if previous != nil {
			cfg = previous()
		}
		cfg.Routing = config.DefaultPlaybackRoutingPolicy()
		cfg.Routing.RemuxExecution = config.PlaybackExecutionWorkerOnly
		cfg.Routing.VideoTranscodeExecution = config.PlaybackExecutionWorkerOnly
		return cfg
	}
}

func writePlaybackTestMediaFile(t *testing.T, name string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir media path: %v", err)
	}
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatalf("write media file: %v", err)
	}
	return path
}

type recordingMissingMarker struct {
	roots []string
	ids   []int
}

func (m *recordingMissingMarker) LibraryRoots(context.Context, int) ([]string, error) {
	return m.roots, nil
}

func (m *recordingMissingMarker) MarkMissing(_ context.Context, id int, _ string, _ time.Time) error {
	m.ids = append(m.ids, id)
	return nil
}

type recordingSessionSyncer struct {
	calls int
}

func (s *recordingSessionSyncer) SyncNow(context.Context) error {
	s.calls++
	return nil
}

type recordingPlaybackAdminStore struct {
	history []AdminPlaybackHistoryEntry
	deleted []string
}

func (s *recordingPlaybackAdminStore) RecordHistory(_ context.Context, entry AdminPlaybackHistoryEntry) error {
	s.history = append(s.history, entry)
	return nil
}

func (s *recordingPlaybackAdminStore) DeleteSession(_ context.Context, sessionID string) error {
	s.deleted = append(s.deleted, sessionID)
	return nil
}

func TestFinalizeSessionStop_UsesProviderLifecycleSemantics(t *testing.T) {
	tests := []struct {
		name               string
		position           float64
		userInitiated      bool
		disablePersistence bool
		wantPauseCalls     int
		wantStopCalls      int
		wantEventPosition  float64
	}{
		{
			name:              "user exit stops below-resume-threshold scrobble",
			position:          120,
			userInitiated:     true,
			wantStopCalls:     1,
			wantEventPosition: 120,
		},
		{
			name:              "system teardown pauses reconstructable scrobble",
			position:          120,
			wantPauseCalls:    1,
			wantEventPosition: 120,
		},
		{
			name:              "system teardown pauses persisted incomplete scrobble",
			position:          600,
			wantPauseCalls:    1,
			wantEventPosition: 600,
		},
		{
			name:              "completed system teardown stops scrobble",
			position:          3500,
			wantStopCalls:     1,
			wantEventPosition: 3500,
		},
		{
			name:              "user exit at zero still stops scrobble",
			userInitiated:     true,
			wantStopCalls:     1,
			wantEventPosition: 0,
		},
		{
			name:               "disabled persistence does not scrobble",
			position:           120,
			userInitiated:      true,
			disablePersistence: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newPlaybackTestStore(t)
			file := &models.MediaFile{
				ID:        42,
				ContentID: "movie-1",
				Duration:  3600,
			}
			scrobbler := &recordingPlaybackWatchScrobbler{}
			handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: file})
			handler.StoreProvider = testUserStoreProvider{store: store}
			handler.WatchScrobbler = scrobbler

			session := &playback.Session{
				ID:                         "session-1",
				UserID:                     1,
				ProfileID:                  "profile-1",
				MediaFileID:                file.ID,
				Position:                   tt.position,
				DisableProgressPersistence: tt.disablePersistence,
				StartedAt:                  time.Now().Add(-time.Minute),
			}
			handler.finalizeSessionStop(context.Background(), session, false, "", tt.userInitiated)

			if got := len(scrobbler.pauses); got != tt.wantPauseCalls {
				t.Fatalf("pause calls = %d, want %d", got, tt.wantPauseCalls)
			}
			if got := len(scrobbler.stops); got != tt.wantStopCalls {
				t.Fatalf("stop calls = %d, want %d", got, tt.wantStopCalls)
			}
			if len(scrobbler.pauses)+len(scrobbler.stops) == 1 {
				event := scrobbler.pauses
				if len(event) == 0 {
					event = scrobbler.stops
				}
				if event[0].MediaItemID != file.ContentID {
					t.Fatalf("media item ID = %q, want %q", event[0].MediaItemID, file.ContentID)
				}
				if event[0].PositionSeconds != tt.wantEventPosition {
					t.Fatalf("position = %v, want %v", event[0].PositionSeconds, tt.wantEventPosition)
				}
			}
		})
	}
}

func TestPersistStopAndHistory_SkipsZeroProgressStops(t *testing.T) {
	store := newPlaybackTestStore(t)
	if err := store.SetProgress(context.Background(), "profile-1", "movie-1", 900, 3600, userstore.ProgressThresholds{}); err != nil {
		t.Fatalf("seed progress: %v", err)
	}

	file := &models.MediaFile{
		ID:         42,
		ContentID:  "movie-1",
		FilePath:   "/media/movie.mkv",
		Resolution: "1080p",
		Duration:   3600,
	}
	handler := newKeyedPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: file})
	handler.StoreProvider = testUserStoreProvider{store: store}

	handler.persistStopAndHistory(context.Background(), &playback.Session{
		ID:          "session-1",
		UserID:      1,
		ProfileID:   "profile-1",
		MediaFileID: 42,
		Position:    0,
	})

	progress, err := store.GetProgress(context.Background(), "profile-1", "movie-1")
	if err != nil {
		t.Fatalf("get progress: %v", err)
	}
	if progress == nil || progress.PositionSeconds != 900 {
		t.Fatalf("position after zero stop = %v, want 900", progress)
	}

	history, err := store.ListHistory(context.Background(), "profile-1", 10, 0)
	if err != nil {
		t.Fatalf("list history: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("history len = %d, want 0", len(history))
	}
}

// A stop inside an episode's end credits finishes it below the % threshold.
// The episode runs 1440 s; a stop at 1220 s is 85%, under the default 90%.
// Credits outside the end-credits window, such as an occurrence over the
// opening, never finish it.
func TestPersistStopAndHistory_CreditsFinishTheItem(t *testing.T) {
	credits := func(start, end float64) []models.MarkerSegment {
		return []models.MarkerSegment{{Kind: models.MarkerSegmentCredits, StartSeconds: start, EndSeconds: end}}
	}
	for _, tc := range []struct {
		name          string
		segments      []models.MarkerSegment
		position      float64
		playingFileID int
		wantCompleted bool
	}{
		{name: "stop inside end credits", segments: credits(1200, 1410), position: 1220, wantCompleted: true},
		{name: "stop before end credits", segments: credits(1200, 1410), position: 1150},
		{name: "credits outside the end window", segments: credits(300, 400), position: 1220},
		// The session streams another version than the requested file whose
		// credits these are, so they don't apply to its position.
		{name: "another version streams", segments: credits(1200, 1410), position: 1220, playingFileID: 43},
		// A detached stop that only guessed its version leaves the streamed
		// file unknown.
		{name: "streamed version unknown", segments: credits(1200, 1410), position: 1220, playingFileID: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newPlaybackTestStore(t)
			file := &models.MediaFile{
				ID:             42,
				ContentID:      "series-1",
				EpisodeID:      "episode-1",
				FilePath:       "/media/Show/Season 01/Show - S01E01.mkv",
				Duration:       1440,
				MarkerSegments: tc.segments,
			}
			handler := newKeyedPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: file})
			handler.StoreProvider = testUserStoreProvider{store: store}

			session := &playback.Session{
				ID:          "session-1",
				UserID:      1,
				ProfileID:   "profile-1",
				MediaFileID: 42,
				Position:    tc.position,
			}
			if tc.playingFileID != 0 {
				session.RequestedMediaFileID, session.MediaFileID = 42, max(tc.playingFileID, 0)
			}
			result := handler.persistStopAndHistory(context.Background(), session)

			progress, err := store.GetProgress(context.Background(), "profile-1", "episode-1")
			if err != nil {
				t.Fatalf("get progress: %v", err)
			}
			if progress == nil || progress.Completed != tc.wantCompleted || result.Completed != tc.wantCompleted {
				t.Fatalf("progress = %+v, stop completed = %v, want completed %v", progress, result.Completed, tc.wantCompleted)
			}
			history, err := store.ListHistory(context.Background(), "profile-1", 10, 0)
			if err != nil {
				t.Fatalf("list history: %v", err)
			}
			if len(history) != 1 || history[0].Completed != tc.wantCompleted {
				t.Fatalf("history = %+v, want one entry completed %v", history, tc.wantCompleted)
			}
		})
	}
}

// A v3 client sends a track identity only when the viewer picked one. With none
// sent, the server resolves this profile's audio language through the settings
// contract — the same resolution the catalog publishes as
// effective_audio_track_index — instead of falling to ordinal zero.
//
// The legacy user_profiles.language column always carries a different track's
// language than the canonical answer, so a regression to reading it flips the
// selected index.
func TestHandleStartPlaybackV3_AudioLanguageResolvesCanonically(t *testing.T) {
	newFile := func(t *testing.T) *models.MediaFile {
		file := v3HandlerFixtureFile(t)
		file.AudioTracks = []models.AudioTrack{
			{Language: "eng", Codec: "aac", Channels: 2, Layout: "stereo", Default: true},
			{Language: "jpn", Codec: "aac", Channels: 2, Layout: "stereo"},
			{Language: "spa", Codec: "aac", Channels: 2, Layout: "stereo"},
			{Language: "fra", Codec: "aac", Channels: 2, Layout: "stereo"},
		}
		return file
	}

	setLegacyLanguage := func(t *testing.T, store userstore.UserStore, language string) {
		t.Helper()
		if err := store.UpdateProfile(context.Background(), "profile-1", userstore.UpdateProfileInput{
			Language: &language,
		}); err != nil {
			t.Fatalf("seed legacy language column: %v", err)
		}
	}

	setCanonicalLanguage := func(t *testing.T, store userstore.UserStore, identity userstore.SettingIdentity, language string) {
		t.Helper()
		identity.Key = settingskeys.PlaybackAudioLanguage
		identity.ProfileID = "profile-1"
		encoded, err := json.Marshal(language)
		if err != nil {
			t.Fatalf("encode canonical audio language: %v", err)
		}
		if _, err := store.UpsertSettingValue(context.Background(), identity, encoded); err != nil {
			t.Fatalf("seed canonical audio language: %v", err)
		}
	}

	// The item's original language from its metadata; empty means unknown.
	itemOriginalLanguage := ""
	startPlayback := func(
		t *testing.T,
		store userstore.UserStore,
		file *models.MediaFile,
		deviceID string,
		mutate func(*playback.StartRequestV3),
	) int {
		t.Helper()
		manager := playback.NewSessionManager(0, 0)
		handler := NewPlaybackHandler(manager, testPlaybackFileResolver{file: file})
		handler.SettingsRepo = &mutablePlaybackSettingsV3{values: map[string]string{}}
		handler.StoreProvider = testUserStoreProvider{store: store}
		handler.ItemAccess = allowAllPlaybackItemAccess{}
		handler.OriginalLangLookup = staticOriginalLanguage(itemOriginalLanguage)
		if file.EpisodeID != "" {
			handler.EpisodeLookup = testEpisodeLookup{episode: &models.Episode{ContentID: file.EpisodeID, SeriesID: "series-1"}}
		}

		startRequest := v3HandlerStartRequest()
		startRequest.ClientPlaybackContext.Deliveries[playback.DeliveryClassProgressiveV3] = playback.DeliveryCapabilityV3{Enabled: true, SupportedOnDevice: true}
		if mutate != nil {
			mutate(&startRequest)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/playback/start",
			strings.NewReader(marshalV3StartRequest(t, startRequest))).WithContext(newAuthorizedPlaybackContext())
		// A client name or user agent is not a stable settings identity. Only
		// the explicit device header may select a profile_device row.
		req.Header.Set("User-Agent", "SiloTV/apple-tv")
		if deviceID != "" {
			req.Header.Set(deviceIDHeader, deviceID)
		}
		rr := httptest.NewRecorder()
		handler.HandleStartPlayback(rr, req)
		if rr.Code != http.StatusCreated {
			t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
		}
		var response playback.DecisionResponseV3
		if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if response.PlaybackPlan == nil {
			t.Fatalf("response = %#v", response)
		}
		session, err := manager.GetSession(response.PlaybackPlan.SessionID)
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		return session.AudioTrackIndex
	}

	t.Run("device value applies only to the identified device", func(t *testing.T) {
		store := newPlaybackTestStore(t)
		setCanonicalLanguage(t, store, userstore.SettingIdentity{Scope: settingscontract.ScopeProfile}, "en")
		setCanonicalLanguage(t, store, userstore.SettingIdentity{
			Scope:    settingscontract.ScopeProfileDevice,
			DeviceID: "apple-tv",
		}, "ja")

		if index := startPlayback(t, store, newFile(t), "apple-tv", nil); index != 1 {
			t.Fatalf("AudioTrackIndex = %d, want 1 (device \"ja\" track)", index)
		}
		if index := startPlayback(t, store, newFile(t), "", nil); index != 0 {
			t.Fatalf("AudioTrackIndex = %d, want 0 (profile \"en\" track without device identity)", index)
		}
		if index := startPlayback(t, store, newFile(t), "iphone", nil); index != 0 {
			t.Fatalf("AudioTrackIndex = %d, want 0 (profile \"en\" track on another device)", index)
		}
	})

	t.Run("series and library values outrank device value", func(t *testing.T) {
		store := newPlaybackTestStore(t)
		setCanonicalLanguage(t, store, userstore.SettingIdentity{Scope: settingscontract.ScopeProfile}, "en")
		setCanonicalLanguage(t, store, userstore.SettingIdentity{
			Scope:    settingscontract.ScopeProfileDevice,
			DeviceID: "apple-tv",
		}, "ja")
		setCanonicalLanguage(t, store, userstore.SettingIdentity{
			Scope:     settingscontract.ScopeProfileLibrary,
			LibraryID: 12,
		}, "es")
		setCanonicalLanguage(t, store, userstore.SettingIdentity{
			Scope:    settingscontract.ScopeProfileSeries,
			SeriesID: "series-1",
		}, "fr")

		movie := newFile(t)
		movie.MediaFolderID = 12
		if index := startPlayback(t, store, movie, "apple-tv", nil); index != 2 {
			t.Fatalf("AudioTrackIndex = %d, want 2 (library \"es\" track)", index)
		}

		episode := newFile(t)
		episode.MediaFolderID = 12
		episode.EpisodeID = "episode-1"
		if index := startPlayback(t, store, episode, "apple-tv", nil); index != 3 {
			t.Fatalf("AudioTrackIndex = %d, want 3 (series \"fr\" track)", index)
		}
	})

	t.Run("unset plays the original language over the default-flagged track", func(t *testing.T) {
		itemOriginalLanguage = "fr"
		t.Cleanup(func() { itemOriginalLanguage = "" })
		store := newPlaybackTestStore(t)
		// The legacy column is a migration source only; it must not count as a
		// preference.
		setLegacyLanguage(t, store, "eng")

		if index := startPlayback(t, store, newFile(t), "", nil); index != 3 {
			t.Fatalf("AudioTrackIndex = %d, want 3 (original \"fr\" track)", index)
		}
		if err := store.DeleteAudioPreference(context.Background(), "profile-1", "movie-1"); err != nil {
			t.Fatalf("DeleteAudioPreference: %v", err)
		}
		// A specific language that matches no track keeps the file's default,
		// not the original language.
		setCanonicalLanguage(t, store, userstore.SettingIdentity{Scope: settingscontract.ScopeProfile}, "de")
		if index := startPlayback(t, store, newFile(t), "", nil); index != 0 {
			t.Fatalf("AudioTrackIndex = %d, want 0 (default track for an unmatched \"de\")", index)
		}
	})
}

// An omitted start_position asks the server for its resume policy; an explicit
// zero means "start over". The distinction is settled before planning, because
// the plan's timeline is cut at the start position — a route chosen for zero
// and then seeked to the resume point is a different route.
func TestHandleStartPlaybackV3_ResumePolicyAppliesOnlyToAnOmittedStartPosition(t *testing.T) {
	zero := 0.0
	multipart := func(file *models.MediaFile) {
		file.PresentationKind = "multipart"
		file.PresentationGroupKey = file.ContentID
		file.PresentationPartIndex = 4
		file.PresentationPartTotal = 6
	}

	for _, tc := range []struct {
		name          string
		startPosition *float64
		mutate        func(*models.MediaFile)
		wantPosition  float64
	}{
		{name: "omitted start position restores the saved resume point", wantPosition: 900},
		{name: "explicit zero starts over", startPosition: &zero, wantPosition: 0},
		// Every part of a multipart item shares one resume point with the item,
		// so a part-local seek to it would land somewhere arbitrary.
		{name: "a multipart part does not resume into itself", mutate: multipart, wantPosition: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newPlaybackTestStore(t)
			if err := store.SetProgress(context.Background(), "profile-1", "movie-1", 900, 3600, userstore.ProgressThresholds{}); err != nil {
				t.Fatalf("seed progress: %v", err)
			}
			file := v3HandlerFixtureFile(t)
			if tc.mutate != nil {
				tc.mutate(file)
			}

			manager := playback.NewSessionManager(0, 0)
			handler := NewPlaybackHandler(manager, testPlaybackFileResolver{file: file})
			handler.SettingsRepo = &mutablePlaybackSettingsV3{values: map[string]string{}}
			handler.StoreProvider = testUserStoreProvider{store: store}
			handler.ItemAccess = allowAllPlaybackItemAccess{}

			request := v3HandlerStartRequest()
			request.StartPosition = tc.startPosition
			req := httptest.NewRequest(http.MethodPost, "/api/v1/playback/start",
				strings.NewReader(marshalV3StartRequest(t, request))).WithContext(newAuthorizedPlaybackContext())
			rr := httptest.NewRecorder()
			handler.HandleStartPlayback(rr, req)
			if rr.Code != http.StatusCreated {
				t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
			}
			var response playback.DecisionResponseV3
			if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.PlaybackPlan == nil {
				t.Fatalf("response = %#v", response)
			}
			// The plan and the session have to agree on where playback begins.
			if got := response.PlaybackPlan.Timeline.SourceStartSeconds; got != tc.wantPosition {
				t.Fatalf("plan source start = %v, want %v", got, tc.wantPosition)
			}
			session, err := manager.GetSession(response.PlaybackPlan.SessionID)
			if err != nil {
				t.Fatalf("GetSession: %v", err)
			}
			if session.Position != tc.wantPosition {
				t.Fatalf("session position = %v, want %v", session.Position, tc.wantPosition)
			}
		})
	}
}

// A missing backing file is not something a client can be handed a plan for,
// and it must not leave a session behind that nothing will ever stop. The file
// is marked missing only when its library root shows it was deleted: under a
// root that is gone or empty, as a lost mount leaves it, the title stays listed.
func TestStartPlaybackV2MarksMissingFileAndSkipsSessionCreation(t *testing.T) {
	healthyRoot, emptyRoot := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(healthyRoot, "Other Movie"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		root       string
		wantMarked []int
	}{
		{"root still has other entries", healthyRoot, []int{42}},
		{"root is empty", emptyRoot, nil},
		{"root is gone", filepath.Join(emptyRoot, "unmounted"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessionMgr := playback.NewSessionManager(0, 0)
			// Another library root being offline says nothing about this file.
			marker := &recordingMissingMarker{roots: []string{"/nonexistent/other-root", tc.root}}
			file := v3HandlerFixtureFile(t)
			file.FilePath = filepath.Join(tc.root, "Movie", "missing.mkv")

			handler := newKeyedPlaybackHandler(sessionMgr, testPlaybackFileResolver{file: file})
			handler.SettingsRepo = &mutablePlaybackSettingsV3{values: map[string]string{}}
			handler.ItemAccess = allowAllPlaybackItemAccess{}
			handler.MissingMarker = marker

			req := httptest.NewRequest(http.MethodPost, "/api/v2/playback/start",
				strings.NewReader(marshalV3StartRequest(t, v3HandlerStartRequest()))).WithContext(newAuthorizedPlaybackContext())
			rr := httptest.NewRecorder()
			serveStartPlaybackV2(t, handler, rr, req)

			if rr.Code != http.StatusNotFound {
				t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
			}
			if got := len(sessionMgr.AllSessions()); got != 0 {
				t.Fatalf("session count = %d, want 0", got)
			}
			if !slices.Equal(marker.ids, tc.wantMarked) {
				t.Fatalf("marked ids = %v, want %v", marker.ids, tc.wantMarked)
			}
		})
	}
}

func TestBuildAdminHistoryEntry_UsesRequestedMediaFileID(t *testing.T) {
	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), mapPlaybackFileResolver{
		files: map[int]*models.MediaFile{
			42: {
				ID:         42,
				ContentID:  "movie-1",
				FilePath:   "/media/movie-4k.mkv",
				Resolution: "2160p",
				CodecVideo: "hevc",
				Duration:   3600,
			},
			99: {
				ID:         99,
				ContentID:  "movie-1",
				FilePath:   "/media/movie-1080p.mkv",
				Resolution: "1080p",
				CodecVideo: "h264",
				Duration:   3600,
			},
		},
	})
	handler.AdminStore = noopPlaybackAdminStore{}

	entry, err := handler.buildAdminHistoryEntry(context.Background(), &playback.Session{
		ID:                   "session-1",
		UserID:               1,
		ProfileID:            "profile-1",
		MediaFileID:          99,
		RequestedMediaFileID: 42,
		PlayMethod:           playback.PlayTranscode,
		Position:             120,
		StartedAt:            time.Now().Add(-2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("buildAdminHistoryEntry: %v", err)
	}
	if entry == nil {
		t.Fatal("expected admin history entry")
	}
	if entry.MediaFileID != 42 {
		t.Fatalf("MediaFileID = %d, want 42", entry.MediaFileID)
	}
	if entry.MediaItemID != "movie-1" {
		t.Fatalf("MediaItemID = %q, want movie-1", entry.MediaItemID)
	}
}

func TestPersistStopAndHistory_SkipsZeroProgressStops(t *testing.T) {
	store := newPlaybackTestStore(t)
	if err := store.SetProgress(context.Background(), "profile-1", "movie-1", 900, 3600, userstore.ProgressThresholds{}); err != nil {
		t.Fatalf("seed progress: %v", err)
	}

	file := &models.MediaFile{
		ID:         42,
		ContentID:  "movie-1",
		FilePath:   "/media/movie.mkv",
		Resolution: "1080p",
		Duration:   3600,
	}
	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: file})
	handler.StoreProvider = testUserStoreProvider{store: store}

	handler.persistStopAndHistory(context.Background(), &playback.Session{
		ID:          "session-1",
		UserID:      1,
		ProfileID:   "profile-1",
		MediaFileID: 42,
		Position:    0,
	}, "")

	progress, err := store.GetProgress(context.Background(), "profile-1", "movie-1")
	if err != nil {
		t.Fatalf("get progress: %v", err)
	}
	if progress == nil || progress.PositionSeconds != 900 {
		t.Fatalf("position after zero stop = %v, want 900", progress)
	}

	history, err := store.ListHistory(context.Background(), "profile-1", 10, 0)
	if err != nil {
		t.Fatalf("list history: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("history len = %d, want 0", len(history))
	}
}

func TestPersistStopAndHistory_PersistsPositiveProgressStops(t *testing.T) {
	store := newPlaybackTestStore(t)

	file := &models.MediaFile{
		ID:         42,
		ContentID:  "movie-1",
		FilePath:   "/media/movie.mkv",
		Resolution: "1080p",
		Duration:   3600,
	}
	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: file})
	handler.StoreProvider = testUserStoreProvider{store: store}

	handler.persistStopAndHistory(context.Background(), &playback.Session{
		ID:          "session-2",
		UserID:      1,
		ProfileID:   "profile-1",
		MediaFileID: 42,
		Position:    240,
	}, "")

	progress, err := store.GetProgress(context.Background(), "profile-1", "movie-1")
	if err != nil {
		t.Fatalf("get progress: %v", err)
	}
	if progress == nil || progress.PositionSeconds != 240 {
		t.Fatalf("position after positive stop = %v, want 240", progress)
	}

	history, err := store.ListHistory(context.Background(), "profile-1", 10, 0)
	if err != nil {
		t.Fatalf("list history: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("history len = %d, want 1", len(history))
	}
	if history[0].Source != userstore.WatchHistorySourcePlayback {
		t.Fatalf("history source = %q, want %q", history[0].Source, userstore.WatchHistorySourcePlayback)
	}
}

// A retried stop reuses the history row the first attempt recorded, so the
// replay repairs the rest of the cleanup without adding a second row for one
// stop. The native rule still records a fresh row per stop when no prior id is
// supplied (a session resumed after expiry under the same id).
func TestPersistStopAndHistory_RetryReusesTheRecordedRow(t *testing.T) {
	store := newPlaybackTestStore(t)
	file := &models.MediaFile{
		ID:         42,
		ContentID:  "movie-1",
		FilePath:   "/media/movie.mkv",
		Resolution: "1080p",
		Duration:   3600,
	}
	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: file})
	handler.StoreProvider = testUserStoreProvider{store: store}
	session := &playback.Session{
		ID:          "session-retry",
		UserID:      1,
		ProfileID:   "profile-1",
		MediaFileID: 42,
		Position:    240,
	}

	first, err := handler.persistStopAndHistory(context.Background(), session, "")
	if err != nil {
		t.Fatalf("first stop: %v", err)
	}
	if first.HistoryID == "" || first.AlreadyRecorded {
		t.Fatalf("first stop result = %+v, want a fresh recorded row", first)
	}

	retry, err := handler.persistStopAndHistory(context.Background(), session, first.HistoryID)
	if err != nil {
		t.Fatalf("retried stop: %v", err)
	}
	if !retry.AlreadyRecorded || retry.HistoryID != first.HistoryID {
		t.Fatalf("retried stop result = %+v, want AlreadyRecorded under %s", retry, first.HistoryID)
	}

	history, err := store.ListHistory(context.Background(), "profile-1", 10, 0)
	if err != nil {
		t.Fatalf("list history: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("history len = %d, want 1: a retried stop duplicated the row", len(history))
	}
}

// virtualProgressFixture returns a neutral requested virtual row plus the
// working candidate row it resolves to, matching the post-resolve shape where
// the session keeps RequestedMediaFileID on the neutral row while
// VirtualSourceURI names the candidate that actually played.
func virtualProgressFixture() (requested, candidate *models.MediaFile) {
	requested = &models.MediaFile{
		ID:         42,
		ContentID:  "movie-1",
		FilePath:   "virtual://movie/tt1234567",
		Resolution: "VIRTUAL",
		Duration:   3600,
	}
	candidate = &models.MediaFile{
		ID:         84,
		ContentID:  "movie-1",
		FilePath:   "virtual://movie/tt1234567?result=working",
		Resolution: "1080p",
		CodecVideo: "h264",
		Duration:   3600,
	}
	return requested, candidate
}

// A virtual session must record the candidate row it actually played, not the
// neutral requested row: last_file_id drives the media page's version
// preference, so recording the neutral row leaves the page stuck on VIRTUAL.
func TestPersistProgressRecordsEffectiveVirtualCandidate(t *testing.T) {
	store := newPlaybackTestStore(t)
	requested, candidate := virtualProgressFixture()

	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: requested})
	handler.StoreProvider = testUserStoreProvider{store: store}
	handler.VirtualFileLookup = func(_ context.Context, path string) (*models.MediaFile, error) {
		if path != candidate.FilePath {
			t.Fatalf("VirtualFileLookup(%q), want %q", path, candidate.FilePath)
		}
		return candidate, nil
	}

	handler.persistProgress(context.Background(), &playback.Session{
		ID:                   "session-virtual",
		UserID:               1,
		ProfileID:            "profile-1",
		MediaFileID:          candidate.ID,
		RequestedMediaFileID: requested.ID,
		VirtualSourceURI:     candidate.FilePath,
		Position:             240,
	}, playback.ProgressSampleV3{Position: 240}, time.Now().UTC())

	progress, err := store.GetProgress(context.Background(), "profile-1", "movie-1")
	if err != nil {
		t.Fatalf("get progress: %v", err)
	}
	if progress == nil || progress.LastFileID == nil {
		t.Fatalf("progress = %#v, want recorded version hints", progress)
	}
	if *progress.LastFileID != candidate.ID {
		t.Fatalf("last_file_id = %d, want effective candidate %d (requested %d)", *progress.LastFileID, candidate.ID, requested.ID)
	}
}

// When the candidate row cannot be resolved any more (replaced between resolve
// and persist), progress falls back to the requested row rather than dropping.
func TestPersistProgressFallsBackWhenVirtualCandidateMissing(t *testing.T) {
	store := newPlaybackTestStore(t)
	requested, candidate := virtualProgressFixture()

	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: requested})
	handler.StoreProvider = testUserStoreProvider{store: store}
	handler.VirtualFileLookup = func(context.Context, string) (*models.MediaFile, error) {
		return nil, nil
	}

	handler.persistProgress(context.Background(), &playback.Session{
		ID:                   "session-virtual-missing",
		UserID:               1,
		ProfileID:            "profile-1",
		MediaFileID:          candidate.ID,
		RequestedMediaFileID: requested.ID,
		VirtualSourceURI:     candidate.FilePath,
		Position:             240,
	}, playback.ProgressSampleV3{Position: 240}, time.Now().UTC())

	progress, err := store.GetProgress(context.Background(), "profile-1", "movie-1")
	if err != nil {
		t.Fatalf("get progress: %v", err)
	}
	if progress == nil || progress.LastFileID == nil || *progress.LastFileID != requested.ID {
		t.Fatalf("progress = %#v, want fallback to requested file %d", progress, requested.ID)
	}
}

// persistStopAndHistory uses the same resolution, so the final history entry
// also adopts the candidate that played.
func TestPersistStopAndHistoryRecordsEffectiveVirtualCandidate(t *testing.T) {
	store := newPlaybackTestStore(t)
	requested, candidate := virtualProgressFixture()

	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: requested})
	handler.StoreProvider = testUserStoreProvider{store: store}
	handler.VirtualFileLookup = func(context.Context, string) (*models.MediaFile, error) {
		return candidate, nil
	}

	handler.persistStopAndHistory(context.Background(), &playback.Session{
		ID:                   "session-virtual-stop",
		UserID:               1,
		ProfileID:            "profile-1",
		MediaFileID:          candidate.ID,
		RequestedMediaFileID: requested.ID,
		VirtualSourceURI:     candidate.FilePath,
		Position:             240,
	}, "")

	progress, err := store.GetProgress(context.Background(), "profile-1", "movie-1")
	if err != nil {
		t.Fatalf("get progress: %v", err)
	}
	if progress == nil || progress.LastFileID == nil || *progress.LastFileID != candidate.ID {
		t.Fatalf("progress = %#v, want effective candidate %d", progress, candidate.ID)
	}
}

func TestFindAlternateFile_DoesNotCrossEdition(t *testing.T) {
	source := &models.MediaFile{
		ID:         1,
		ContentID:  "movie-1",
		Resolution: "2160p",
		HDR:        true,
		Bitrate:    30_000_000,
		EditionKey: "final_cut",
	}

	handler := &PlaybackHandler{
		FileVersionFetcher: testPlaybackFileVersionFetcher{
			byContent: map[string][]*models.MediaFile{
				"movie-1": {
					source,
					{
						ID:         2,
						ContentID:  "movie-1",
						Resolution: "1080p",
						HDR:        false,
						Bitrate:    12_000_000,
						EditionKey: "theatrical",
					},
					{
						ID:         3,
						ContentID:  "movie-1",
						Resolution: "1080p",
						HDR:        false,
						Bitrate:    10_000_000,
						EditionKey: "final_cut",
					},
				},
			},
		},
	}

	alternate, err := handler.findAlternateFile(context.Background(), source, catalog.AccessFilter{})
	if err != nil {
		t.Fatalf("findAlternateFile: %v", err)
	}
	if alternate == nil {
		t.Fatal("expected alternate file")
	}
	if alternate.ID != 3 {
		t.Fatalf("alternate.ID = %d, want 3", alternate.ID)
	}
}

func TestFindAlternateFile_PrefersNon4KAcrossLabelsAndDimensions(t *testing.T) {
	source := &models.MediaFile{
		ID:         1,
		ContentID:  "movie-1",
		Resolution: "2160p",
		HDR:        true,
		Bitrate:    30_000_000,
	}

	handler := &PlaybackHandler{
		FileVersionFetcher: testPlaybackFileVersionFetcher{
			byContent: map[string][]*models.MediaFile{
				"movie-1": {
					source,
					{ID: 6, ContentID: "movie-1", Resolution: "8K", Bitrate: 40_000_000},
					{ID: 2, ContentID: "movie-1", Resolution: "4K", Bitrate: 28_000_000},
					{ID: 3, ContentID: "movie-1", Resolution: " uhd ", Bitrate: 26_000_000},
					{ID: 4, ContentID: "movie-1", Resolution: "1080p", Bitrate: 24_000_000, VideoTracks: []models.VideoTrack{{Width: 3840, Height: 1626}}},
					{ID: 5, ContentID: "movie-1", Resolution: "1080p", Bitrate: 12_000_000, VideoTracks: []models.VideoTrack{{Width: 1920, Height: 1080}}},
				},
			},
		},
	}

	alternate, err := handler.findAlternateFile(context.Background(), source, catalog.AccessFilter{})
	if err != nil {
		t.Fatalf("findAlternateFile: %v", err)
	}
	if alternate == nil {
		t.Fatal("expected alternate file")
	}
	if alternate.ID != 5 {
		t.Fatalf("alternate.ID = %d (resolution %q), want 5", alternate.ID, alternate.Resolution)
	}
}

func TestFindAlternateFile_Returns4KVersionWhenItIsTheOnlyAlternate(t *testing.T) {
	source := &models.MediaFile{ID: 1, ContentID: "movie-1", Resolution: "2160p", Bitrate: 30_000_000}

	handler := &PlaybackHandler{
		FileVersionFetcher: testPlaybackFileVersionFetcher{
			byContent: map[string][]*models.MediaFile{
				"movie-1": {
					source,
					{ID: 2, ContentID: "movie-1", Resolution: "uhd", Bitrate: 26_000_000},
				},
			},
		},
	}

	alternate, err := handler.findAlternateFile(context.Background(), source, catalog.AccessFilter{})
	if err != nil {
		t.Fatalf("findAlternateFile: %v", err)
	}
	if alternate == nil {
		t.Fatal("expected 4K alternate to reach the planner")
	}
	if alternate.ID != 2 {
		t.Fatalf("alternate.ID = %d, want 2", alternate.ID)
	}
}

func TestTranscodeResolutionHeight(t *testing.T) {
	tests := []struct {
		resolution string
		wantHeight int
		wantKnown  bool
	}{
		{resolution: transcodeResolution2160p, wantHeight: 2160, wantKnown: true},
		{resolution: transcodeResolution1080p, wantHeight: 1080, wantKnown: true},
		{resolution: transcodeResolution720p, wantHeight: 720, wantKnown: true},
		{resolution: transcodeResolution480p, wantHeight: 480, wantKnown: true},
		{resolution: transcodeResolution420p, wantHeight: 420, wantKnown: true},
		{resolution: transcodeResolution328p, wantHeight: 328, wantKnown: true},
		{resolution: "unrecognized-tier", wantHeight: 0, wantKnown: false},
	}

	for _, tt := range tests {
		t.Run(tt.resolution, func(t *testing.T) {
			gotHeight, gotKnown := transcodeResolutionHeight(tt.resolution)
			if gotHeight != tt.wantHeight || gotKnown != tt.wantKnown {
				t.Fatalf(
					"transcodeResolutionHeight(%q) = (%d, %t), want (%d, %t)",
					tt.resolution,
					gotHeight,
					gotKnown,
					tt.wantHeight,
					tt.wantKnown,
				)
			}
		})
	}
}

// staticOriginalLanguage answers every item's original language with itself.
type staticOriginalLanguage string

func (s staticOriginalLanguage) GetOriginalLanguage(context.Context, string) (string, error) {
	return string(s), nil
}
