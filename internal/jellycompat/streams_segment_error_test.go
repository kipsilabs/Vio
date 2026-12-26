package jellycompat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/noderouting"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/tonemap"
)

func TestHandleHLSSegmentRecoversNetworkRouteRecordedAfterRecipe(t *testing.T) {
	for _, provider := range []string{"", "tailscale"} {
		t.Run("provider="+provider, func(t *testing.T) {
			const upstreamID = "upstream-network"
			source := PlaybackMediaSource{ID: "source-42", FileID: 42, Version: catalog.FileVersion{FileID: 42}}
			sessions := playback.NewSessionManager(0, 0)
			sessions.RegisterReconstructed(&playback.Session{
				ID: upstreamID, UserID: 7, ProfileID: "profile-1", MediaFileID: 42, PlayMethod: playback.PlayTranscode,
			})
			store := NewPlaybackSessionStore(time.Hour, nil)
			store.Put(PlaybackSession{
				ID: "play-network", CompatToken: "compat-token", RouteItemID: "item", UpstreamSessionID: upstreamID,
				UpstreamPlayMethod: "transcode", MediaSources: []PlaybackMediaSource{source},
			})
			handler := &PlaybackHandler{playbackStore: store, sessionMgr: sessions}
			// Startup persists the executable recipe before the master manifest binds
			// its route. Recovery must use that later assignment, not the old card.
			if err := handler.persistTranscodeRecipe(t.Context(), "play-network", upstreamID, playback.TranscodeOpts{
				SessionID: upstreamID, InputPath: "/media/movie.mkv", TargetCodecVideo: "h264", TargetCodecAudio: "aac",
				AudioTrackIndex: compatAudioTrackIndexOrDefault(source), SegmentDuration: 2,
			}); err != nil {
				t.Fatal(err)
			}
			ctx := netaccess.WithPath(t.Context(), netaccess.Path{Provider: provider})
			if err := handler.recordNodeRoutingAssignment(ctx, "play-network", upstreamID, *compatLocalVideoAPIRoutingAssignment()); err != nil {
				t.Fatal(err)
			}
			stored, _ := store.Get("play-network")
			if stored.Recipe.RoutingNetworkProvider != nil {
				t.Fatal("fixture must retain the recipe written before route assignment")
			}

			// A restart leaves only the durable compat row and cached HLS bytes.
			recovered := playback.NewSessionManager(0, 0)
			tm := playback.NewTranscodeManager()
			tm.Sessions = recovered
			root := t.TempDir()
			output := filepath.Join(root, upstreamID)
			if err := os.MkdirAll(output, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(output, "seg_00000.ts"), []byte("cached HLS segment"), 0o644); err != nil {
				t.Fatal(err)
			}
			ffmpegPath := writeCompatTestFFmpeg(t)
			tm.Config = func() playback.TranscodeRuntimeConfig {
				return playback.TranscodeRuntimeConfig{TranscodeDir: root, FFmpegPath: ffmpegPath, HWAccel: playback.HWAccelNone}
			}
			t.Cleanup(func() { tm.CloseTranscodeSession(upstreamID, "") })
			handler.sessionMgr, handler.tm = recovered, tm
			req := httptest.NewRequest(http.MethodGet, "/Videos/item/hls/play-network/seg_00000.ts", nil)
			routeCtx := chi.NewRouteContext()
			routeCtx.URLParams.Add("playlistId", "play-network")
			routeCtx.URLParams.Add("segmentId", "seg_00000")
			routeCtx.URLParams.Add("segmentContainer", "ts")
			requestCtx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
			requestCtx = context.WithValue(requestCtx, compatSessionKey, &Session{Token: "compat-token", StreamAppUserID: 7})
			recorder := httptest.NewRecorder()
			handler.HandleHLSSegment(recorder, req.WithContext(requestCtx))
			if recorder.Code != http.StatusOK || recorder.Body.String() != "cached HLS segment" {
				t.Fatalf("segment response = %d %s", recorder.Code, recorder.Body.String())
			}
			current, err := recovered.GetSession(upstreamID)
			if err != nil {
				t.Fatal(err)
			}
			if current.RoutingNetworkProvider == nil || *current.RoutingNetworkProvider != provider || current.RoutingWorkload != "video_transcode" || current.RoutingExecution != "api" || current.RoutingEgress != "api" {
				t.Fatalf("recovered route = %#v", current)
			}
		})
	}
}

// TestHLSSegmentErrorResponse pins the never-500 contract for the HLS segment
// handler: a segment that will never materialize (absent, or whose transcode
// process started then died) maps to 404 like Jellyfin, and only genuinely
// unexpected errors keep the 500.
func TestHLSSegmentErrorResponse(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"segment not found", playback.ErrSegmentNotFound, http.StatusNotFound, "NotFound"},
		{"tone-map source changed", tonemap.ErrSourceRevisionChanged, http.StatusUnsupportedMediaType, "TranscodeUnsupported"},
		{"tone-map validation unavailable", playback.ErrToneMapSourceValidationUnavailable, http.StatusServiceUnavailable, "TranscodeUnavailable"},
		{"tone-map executor unavailable", playback.ErrToneMapExecutorUnavailable, http.StatusServiceUnavailable, "TranscodeUnavailable"},
		{"tone-map preflight rejected", tonemap.ErrSourcePreflightRejected, http.StatusUnsupportedMediaType, "TranscodeUnsupported"},
		{
			name:       "wrapped manifest not ready from recovery",
			err:        fmt.Errorf("restart segment: %w", playback.ErrManifestNotReady),
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "NotReady",
		},
		{
			// WaitForSegment wraps the ffmpeg exit error as
			// fmt.Errorf("%w: %v", ErrTranscodeFailed, waitErr) — this is exactly the
			// error that hit the catch-all 500 in production (Fire TV, seg_00000.ts).
			name:       "wrapped transcode failed",
			err:        fmt.Errorf("%w: exit status 1", playback.ErrTranscodeFailed),
			wantStatus: http.StatusNotFound,
			wantCode:   "NotFound",
		},
		{
			name:       "unexpected error stays 500",
			err:        errors.New("stat segment: permission denied"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "ServerError",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, code, _ := hlsSegmentErrorResponse(tt.err)
			if status != tt.wantStatus || code != tt.wantCode {
				t.Fatalf("hlsSegmentErrorResponse(%v) = (%d, %q), want (%d, %q)",
					tt.err, status, code, tt.wantStatus, tt.wantCode)
			}
		})
	}
}

// A Jellyfin segment is playback progress once its bytes reach the client. A
// playlist, an init segment and a segment the node fails are not, however often
// the client asks.
func TestHLSSegmentDeliveryIsPlaybackProgress(t *testing.T) {
	var status atomic.Int64
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte("media"))
	}))
	t.Cleanup(node.Close)
	f := newCompatMoveFixtureOn(t, node.URL, false, noderouting.EgressAPI)
	for _, tc := range []struct {
		name, segment, container string
		status                   int
		want                     []int
	}{
		{"init segment", "init", "mp4", http.StatusOK, nil},
		{"failed segment", "seg_00019", "ts", http.StatusNotFound, nil},
		{"segment", "seg_00019", "ts", http.StatusOK, []int{19}},
	} {
		status.Store(int64(tc.status))
		f.sessions.delivered = nil
		routeCtx := chi.NewRouteContext()
		routeCtx.URLParams.Add("id", "item-1")
		routeCtx.URLParams.Add("playlistId", "play-1")
		routeCtx.URLParams.Add("segmentId", tc.segment)
		routeCtx.URLParams.Add("segmentContainer", tc.container)
		ctx := context.WithValue(t.Context(), chi.RouteCtxKey, routeCtx)
		ctx = context.WithValue(ctx, compatSessionKey, &Session{Token: "compat-token", StreamAppUserID: 7})
		recorder := httptest.NewRecorder()
		f.handler.HandleHLSSegment(recorder, httptest.NewRequest(http.MethodGet, "/Videos/item-1/hls/play-1/"+tc.segment+"."+tc.container, nil).WithContext(ctx))
		if recorder.Code != tc.status {
			t.Fatalf("%s: status = %d %s, want %d", tc.name, recorder.Code, recorder.Body.String(), tc.status)
		}
		if !slices.Equal(f.sessions.delivered, tc.want) {
			t.Errorf("%s: delivered %v, want %v", tc.name, f.sessions.delivered, tc.want)
		}
	}
}

func TestHandleAudioV2HLSSegmentRejectsLiveRuntimeForDifferentAudioFacts(t *testing.T) {
	version := testCompatVersion()
	version.AudioTracks[0].Channels = 2
	version.AudioTracks[1].Channels = 6
	stereo := testCompatSource(NewResourceIDCodec(), version)
	stereo.SelectedAudioStreamIndex = intPtr(len(version.VideoTracks))
	inputPath := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(inputPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewPlaybackSessionStore(time.Hour, nil)
	store.Put(PlaybackSession{
		ID: "play-v2", CompatToken: "compat-token", RouteItemID: "item", UpstreamSessionID: "upstream-1",
		UpstreamPlayMethod: "transcode", MediaSources: []PlaybackMediaSource{stereo},
		RoutingAssignment: compatLocalVideoAPIRoutingAssignment(),
	})
	sessions := playback.NewSessionManager(0, 0)
	sessions.RegisterReconstructed(&playback.Session{
		ID: "upstream-1", UserID: 7, ProfileID: "profile-1", MediaFileID: version.FileID, PlayMethod: playback.PlayTranscode,
	})
	handler := &PlaybackHandler{
		playbackStore: store,
		sessionMgr:    sessions,
		fileResolver:  testCompatFileResolver{file: &models.MediaFile{ID: version.FileID, FilePath: inputPath}},
		TranscodeDir:  t.TempDir(),
		FFmpegPath:    writeCompatTestFFmpeg(t),
		HWAccel:       playback.HWAccelNone,
		tm:            playback.NewTranscodeManager(),
	}
	handler.tm.Sessions = sessions
	live, err := handler.ensureTranscodeSession(t.Context(), "play-v2", "upstream-1", stereo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Close() })
	if err := store.Update("play-v2", func(current *PlaybackSession) error {
		current.MediaSources[0].SelectedAudioStreamIndex = intPtr(len(version.VideoTracks) + 1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/Videos/item/audio-v2/hls/play-v2/0.ts?MediaSourceId="+stereo.ID, nil)
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", "item")
	routeCtx.URLParams.Add("playlistId", "play-v2")
	routeCtx.URLParams.Add("segmentId", "0")
	routeCtx.URLParams.Add("segmentContainer", "ts")
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
	ctx = context.WithValue(ctx, compatSessionKey, &Session{Token: "compat-token", StreamAppUserID: 7})
	recorder := httptest.NewRecorder()
	handler.HandleAudioV2HLSSegment(recorder, req.WithContext(ctx))

	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), `"Error":"TranscodeUnavailable"`) {
		t.Fatalf("response = %d %s, want live-recipe mismatch 503", recorder.Code, recorder.Body.String())
	}
	if opts := live.Opts(); opts.AudioTrackIndex != 0 || opts.SourceAudioChannels != 0 {
		t.Fatalf("mismatched runtime was mutated: track %d channels %d", opts.AudioTrackIndex, opts.SourceAudioChannels)
	}
}
