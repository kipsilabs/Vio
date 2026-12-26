package jellycompat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/nodeauth"
	"github.com/Silo-Server/silo-server/internal/nodeauth/nodeauthtest"
	"github.com/Silo-Server/silo-server/internal/nodepool/nodepooltest"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/nodepool"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/streamtoken"
	"github.com/Silo-Server/silo-server/internal/tonemap"
	"github.com/Silo-Server/silo-server/internal/transcodenode"
)

// stubRecipeNodeStore is an in-memory stand-in for the control-plane recipe
// store (*noderecipe.Store) so the round-trip tests can assert what central
// wrote and let the "node" read it back without Redis.
type stubRecipeNodeStore struct {
	mu         sync.Mutex
	cards      map[string]playback.RecipeCard
	putErr     error
	operations []string
}

func (s *stubRecipeNodeStore) Put(_ context.Context, sessionID string, card playback.RecipeCard) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.operations = append(s.operations, "put:"+sessionID)
	if s.putErr != nil {
		return s.putErr
	}
	if s.cards == nil {
		s.cards = make(map[string]playback.RecipeCard)
	}
	s.cards[sessionID] = card
	return nil
}

func TestStartRemoteTranscodeRequiresDurableNodeRecipe(t *testing.T) {
	recipeStore := &stubRecipeNodeStore{putErr: context.DeadlineExceeded}
	node := fakeTranscodeNode(t, nil)
	handler, _, playbackStore := newRemoteTranscodeHandler(t, node.URL, recipeStore)
	playbackStore.Put(PlaybackSession{ID: "play-1", UpstreamSessionID: "upstream-1"})

	err := handler.startRemoteTranscode(context.Background(), "play-1", "upstream-1", testRemoteTranscodeSource(), &models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"}, 0, node.URL)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startRemoteTranscode() error = %v, want recipe-store deadline", err)
	}
	stored, ok := playbackStore.Get("play-1")
	if !ok {
		t.Fatal("playback session missing")
	}
	if stored.TranscodeStarted || stored.Recipe != nil {
		t.Fatalf("failed durable commit published transcode state: %+v", stored)
	}
}

func TestStartRemoteTranscodeCarriesThrottlePolicyIntoReconstructionRecipe(t *testing.T) {
	var received transcodenode.TranscodeStartRequest
	recipeStore := &stubRecipeNodeStore{}
	node := fakeTranscodeNode(t, &received)
	handler, _, playbackStore := newRemoteTranscodeHandler(t, node.URL, recipeStore)
	handler.SettingsRepo = stubSettingsReader{values: map[string]string{
		"enable_transcode_throttle":  "true",
		"transcode_throttle_seconds": "180",
	}}
	playbackStore.Put(PlaybackSession{ID: "play-1", UpstreamSessionID: "upstream-1"})

	if err := handler.startRemoteTranscode(context.Background(), "play-1", "upstream-1", testRemoteTranscodeSource(), &models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"}, 0, node.URL); err != nil {
		t.Fatalf("startRemoteTranscode: %v", err)
	}
	if received.ThrottleSeconds != 180 {
		t.Fatalf("remote throttle seconds = %d, want 180", received.ThrottleSeconds)
	}
	card, ok := recipeStore.Get("upstream-1")
	if !ok {
		t.Fatal("remote reconstruction recipe was not stored")
	}
	if card.ThrottleSeconds != 180 {
		t.Fatalf("stored throttle seconds = %d, want 180", card.ThrottleSeconds)
	}
}

func TestStartRemoteCopyTranscodeDoesNotAdoptUnversionedRecipe(t *testing.T) {
	var received transcodenode.TranscodeStartRequest
	node := fakeTranscodeNode(t, &received)
	recipeStore := &stubRecipeNodeStore{}
	handler, _, playbackStore := newRemoteTranscodeHandler(t, node.URL, recipeStore)
	source := testRemoteTranscodeSource()
	source.HLSRemux = true
	legacy := &playback.RecipeCard{
		SessionID: "upstream-1", UserID: 7, ProfileID: "profile-1", MediaFileID: source.FileID,
		TranscodeNodeURL: node.URL, PlayMethod: playback.PlayTranscode,
		InputPath: "/media/movie.mkv", TargetCodecVideo: "copy", TargetCodecAudio: "copy",
		SegmentDuration: compatSegmentDuration,
		AudioTrackIndex: compatAudioTrackIndexOrDefault(source),
	}
	playbackStore.Put(PlaybackSession{
		ID: "play-1", UpstreamSessionID: "upstream-1", TranscodeStarted: true, Recipe: legacy,
	})

	err := handler.startRemoteTranscode(
		context.Background(), "play-1", "upstream-1", source,
		&models.MediaFile{ID: 42, FilePath: "/media/movie.mkv", CodecVideo: "h264"}, 0, node.URL,
	)
	if err != nil {
		t.Fatalf("startRemoteTranscode: %v", err)
	}
	if received.CopyFMP4RecipeVersion != playback.CopyFMP4RecipeVersion {
		t.Fatalf("replacement request version = %q, want %q", received.CopyFMP4RecipeVersion, playback.CopyFMP4RecipeVersion)
	}
	stored, ok := playbackStore.Get("play-1")
	if !ok || stored.Recipe == nil {
		t.Fatal("replacement recipe was not stored")
	}
	if err := playback.ValidateCopyFMP4RecipeCard(*stored.Recipe); err != nil {
		t.Fatalf("replacement stored an invalid copy recipe: %v", err)
	}
}

func TestStartRemoteTranscodeRedactsInvalidNodeURL(t *testing.T) {
	handler, _, _ := newRemoteTranscodeHandler(t, "http://node.invalid", &stubRecipeNodeStore{})
	err := handler.startRemoteTranscode(
		context.Background(), "play-1", "upstream-1", testRemoteTranscodeSource(),
		&models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"}, 0,
		"http://user:super-secret@%zz",
	)
	if err == nil {
		t.Fatal("startRemoteTranscode() error = nil")
	}
	if strings.Contains(err.Error(), "user") || strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("startRemoteTranscode() leaked credentials: %v", err)
	}
}

func (s *stubRecipeNodeStore) Get(sessionID string) (playback.RecipeCard, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	card, ok := s.cards[sessionID]
	return card, ok
}

func (s *stubRecipeNodeStore) Delete(_ context.Context, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cards, sessionID)
	s.operations = append(s.operations, "delete:"+sessionID)
	return nil
}

func (s *stubRecipeNodeStore) Operations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.operations...)
}

func TestConcurrentRemoteStartsPublishOneTrackedRoute(t *testing.T) {
	firstArrived := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseFirst) }) })
	var starts atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/transcode/start" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if starts.Add(1) == 1 {
			close(firstArrived)
			<-releaseFirst
		}
		writeJSON(w, http.StatusAccepted, transcodenode.TranscodeStartResponse{HWAccel: tonemap.BackendQSV, RequireAudioTrack: true})
	}))
	t.Cleanup(node.Close)

	handler, _, store := newRemoteTranscodeHandler(t, node.URL, &stubRecipeNodeStore{})
	store.Put(PlaybackSession{ID: "play-1", UpstreamSessionID: "upstream-1"})
	start := func() error {
		return handler.startRemoteTranscode(context.Background(), "play-1", "upstream-1", testRemoteTranscodeSource(), &models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"}, 0, node.URL)
	}
	firstResult := make(chan error, 1)
	secondResult := make(chan error, 1)
	go func() { firstResult <- start() }()
	select {
	case <-firstArrived:
	case <-time.After(2 * time.Second):
		t.Fatal("first remote start did not reach node")
	}
	go func() { secondResult <- start() }()
	time.Sleep(50 * time.Millisecond)
	startsBeforePublication := starts.Load()
	releaseOnce.Do(func() { close(releaseFirst) })
	if err := <-firstResult; err != nil {
		t.Fatalf("publishing remote start: %v", err)
	}
	if err := <-secondResult; !errors.Is(err, errRemoteStartAdoptedRemote) {
		t.Fatalf("waiting remote start error = %v, want adopted remote", err)
	}
	if startsBeforePublication != 1 {
		t.Fatalf("concurrent remote starts reached node %d times before publication, want 1", startsBeforePublication)
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("node starts = %d, want one tracked remote runtime", got)
	}
}

func TestStartRemoteTranscodeDoesNotAdoptMismatchedAudioRecipe(t *testing.T) {
	tests := []struct {
		name               string
		oldMediaFileID     int
		oldAudioTrackIndex int
		oldSourceChannels  int
		oldOptionalAudio   bool
	}{
		{name: "media file changed with same audio facts", oldMediaFileID: 41, oldAudioTrackIndex: 1, oldSourceChannels: 0},
		{name: "selected track changed channel layout", oldMediaFileID: 42, oldAudioTrackIndex: 1, oldSourceChannels: 6},
		{name: "selected track changed at same channel layout", oldMediaFileID: 42, oldAudioTrackIndex: 0, oldSourceChannels: 0},
		{name: "legacy optional audio recipe", oldMediaFileID: 42, oldAudioTrackIndex: 1, oldOptionalAudio: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var received transcodenode.TranscodeStartRequest
			node := fakeTranscodeNode(t, &received)
			handler, _, playbackStore := newRemoteTranscodeHandler(t, node.URL, &stubRecipeNodeStore{})
			oldRecipe := playback.NewRecipeCard(7, "profile-1", tt.oldMediaFileID, node.URL, playback.TranscodeOpts{
				SessionID:           "upstream-1",
				InputPath:           "/media/movie.mkv",
				TargetCodecVideo:    compatTargetVideoCodec,
				TargetCodecAudio:    compatTargetAudioCodec,
				SegmentDuration:     compatSegmentDuration,
				AudioTrackIndex:     tt.oldAudioTrackIndex,
				RequireAudioTrack:   !tt.oldOptionalAudio,
				SourceAudioChannels: tt.oldSourceChannels,
			})
			playbackStore.Put(PlaybackSession{
				ID: "play-1", UpstreamSessionID: "upstream-1", TranscodeStarted: true, Recipe: &oldRecipe,
			})

			err := handler.startRemoteTranscode(
				context.Background(), "play-1", "upstream-1", testRemoteTranscodeSource(),
				&models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"}, 0, node.URL,
			)
			if err != nil {
				t.Fatalf("startRemoteTranscode: %v", err)
			}
			if received.AudioTrackIndex != 1 || received.SourceAudioChannels != 0 || !received.RequireAudioTrack {
				t.Fatalf("replacement request = track %d, channels %d; want track 1, channels 0", received.AudioTrackIndex, received.SourceAudioChannels)
			}
			stored, ok := playbackStore.Get("play-1")
			if !ok || stored.Recipe == nil || stored.Recipe.AudioTrackIndex != 1 || stored.Recipe.SourceAudioChannels != 0 || !stored.Recipe.RequireAudioTrack {
				t.Fatalf("replacement recipe = %+v, found=%v; want track 1, channels 0", stored.Recipe, ok)
			}
		})
	}
}

// TestMasterManifestGatesUnhealthyRemoteAdoption verifies the adoption redirect
// only fires while the winner's node is still healthy: a recipe another API
// server published is re-checked against the local pool before the client is
// sent to it.
func TestMasterManifestGatesUnhealthyRemoteAdoption(t *testing.T) {
	adoptedNode := httptest.NewServer(http.NotFoundHandler())
	defer adoptedNode.Close()
	adoptedURL := adoptedNode.URL
	const healthyURL = "http://healthy.invalid"
	newPool := func(adoptedHealthy bool) *nodepool.Planner {
		transcodes := nodepool.NewTranscodePool()
		transcodes.SetNodes([]*nodepool.Node{
			{URL: adoptedURL, Enabled: true, Healthy: adoptedHealthy},
			{URL: healthyURL, Enabled: true, Healthy: true},
		})
		proxies := nodepool.NewProxyPool()
		proxies.SetNodes([]*nodepool.Node{{URL: "https://proxy.example", Enabled: true, Healthy: true}})
		return nodepool.NewPlanner(proxies, transcodes)
	}

	tests := []struct {
		name            string
		adoptedHealthy  bool
		wantStatus      int
		wantRedirectURL string
	}{
		{name: "healthy winner adopts", adoptedHealthy: true, wantStatus: http.StatusTemporaryRedirect, wantRedirectURL: "https://proxy.example/stream/transcode/"},
		{name: "unhealthy winner is rejected", adoptedHealthy: false, wantStatus: http.StatusBadGateway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, _, playbackStore := newRemoteTranscodeHandler(t, adoptedURL, &stubRecipeNodeStore{})
			handler.NodePlanner = newPool(tt.adoptedHealthy)
			requireCompatWorkerRouting(handler)
			source := testRemoteTranscodeSource()
			playbackStore.Put(PlaybackSession{
				ID: "play-1", CompatToken: "compat-token", RouteItemID: "item",
				MediaSources:      []PlaybackMediaSource{source},
				UpstreamSessionID: "upstream-1", UpstreamPlayMethod: "transcode",
				TranscodeStarted: true,
				Recipe: &playback.RecipeCard{
					TranscodeNodeURL:    adoptedURL,
					MediaFileID:         source.FileID,
					AudioTrackIndex:     compatAudioTrackIndexOrDefault(source),
					RequireAudioTrack:   true,
					SourceAudioChannels: compatSourceAudioChannels(source),
				},
			})
			request := httptest.NewRequest(http.MethodGet, "/Videos/item/master.m3u8?PlaySessionId=play-1&MediaSourceId="+source.ID, nil)
			request = request.WithContext(context.WithValue(request.Context(), compatSessionKey, &Session{Token: "compat-token", StreamAppUserID: 7, ProfileID: "profile-1"}))
			recorder := httptest.NewRecorder()
			handler.HandleMasterManifest(recorder, request)
			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
			if tt.wantRedirectURL != "" {
				location := recorder.Header().Get("Location")
				if !strings.HasPrefix(location, tt.wantRedirectURL) {
					t.Fatalf("redirect = %q, want prefix %q", location, tt.wantRedirectURL)
				}
			} else if _, ok := playbackStore.Get("play-1"); ok {
				t.Fatal("rejected adoption left the published session in place")
			}
		})
	}
}

func TestMasterManifestReplansRouteAroundDifferentAdoptedRemote(t *testing.T) {
	const (
		plannedURL      = "http://planned.invalid"
		adoptedURL      = "http://adopted.invalid"
		plannedProxyURL = "https://proxy-a.example"
		adoptedProxyURL = "https://proxy-b.example"
	)
	groupA, groupB := "group-a", "group-b"
	plannedLimit, adoptedLimit := 1, 3
	proxyLimit := 1
	transcodes := nodepool.NewTranscodePool()
	transcodes.SetNodes([]*nodepool.Node{
		{ID: 1, URL: plannedURL, Group: &groupA, Enabled: true, Healthy: true, MaxJobs: &plannedLimit},
		{ID: 2, URL: adoptedURL, Group: &groupB, Enabled: true, Healthy: true, ActiveJobs: 2, MaxJobs: &adoptedLimit},
	})
	proxies := nodepool.NewProxyPool()
	proxies.SetNodes([]*nodepool.Node{
		{ID: 11, URL: plannedProxyURL, Group: &groupA, Enabled: true, Healthy: true, MaxJobs: &proxyLimit},
		{ID: 12, URL: adoptedProxyURL, Group: &groupB, Enabled: true, Healthy: true, MaxJobs: &proxyLimit},
	})
	planner := nodepool.NewPlanner(proxies, transcodes)

	handler, _, playbackStore := newRemoteTranscodeHandler(t, adoptedURL, &stubRecipeNodeStore{})
	handler.NodePlanner = planner
	handler.PlaybackConfig = func() config.PlaybackConfig {
		cfg := config.PlaybackConfig{Routing: config.DefaultPlaybackRoutingPolicy()}
		cfg.Routing.VideoTranscodeExecution = config.PlaybackExecutionWorkerOnly
		cfg.Routing.VideoTranscodeEgress = config.PlaybackEgressProxyOnly
		return cfg
	}
	source := testRemoteTranscodeSource()
	playbackStore.Put(PlaybackSession{
		ID: "play-1", CompatToken: "compat-token", RouteItemID: "item",
		MediaSources:      []PlaybackMediaSource{source},
		UpstreamSessionID: "upstream-1", UpstreamPlayMethod: "transcode",
		TranscodeStarted: true,
		Recipe: &playback.RecipeCard{
			TranscodeNodeURL:    adoptedURL + "/",
			MediaFileID:         source.FileID,
			AudioTrackIndex:     compatAudioTrackIndexOrDefault(source),
			RequireAudioTrack:   true,
			SourceAudioChannels: compatSourceAudioChannels(source),
		},
	})
	request := httptest.NewRequest(http.MethodGet, "/Videos/item/master.m3u8?PlaySessionId=play-1&MediaSourceId="+source.ID, nil)
	request = request.WithContext(context.WithValue(request.Context(), compatSessionKey, &Session{
		Token: "compat-token", StreamAppUserID: 7, ProfileID: "profile-1",
	}))
	recorder := httptest.NewRecorder()

	handler.HandleMasterManifest(recorder, request)

	if recorder.Code != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want 307; body = %s", recorder.Code, recorder.Body.String())
	}
	location := recorder.Header().Get("Location")
	if !strings.HasPrefix(location, adoptedProxyURL+"/stream/transcode/") {
		t.Fatalf("redirect = %q, want adopted node's proxy %q", location, adoptedProxyURL)
	}
	claims, err := streamtoken.Verify(proxyTokenFromRedirect(t, location, string(playback.PlayTranscode)), handler.JWTSecret)
	if err != nil {
		t.Fatal(err)
	}
	if claims.TranscodeNode != adoptedURL {
		t.Fatalf("redirect transcode node = %q, want canonical adopted URL %q", claims.TranscodeNode, adoptedURL)
	}
	stored, ok := playbackStore.Get("play-1")
	if !ok || stored.RoutingAssignment == nil {
		t.Fatalf("stored session = %+v, found=%v, want routing assignment", stored, ok)
	}
	assignment := stored.RoutingAssignment
	if assignment.ExecutionNodeURL != adoptedURL || assignment.ExecutionNodeID != 2 ||
		assignment.EgressNodeURL != adoptedProxyURL || assignment.EgressNodeID != 12 {
		t.Fatalf("routing assignment = %+v, want adopted executor and same-group proxy", assignment)
	}

	availablePlanned := planner.PlanRoute(nodepool.RouteRequest{
		SessionID: "planned-probe", NeedsTranscode: true,
		TranscodeEligible: func(node *nodepool.Node) bool { return node != nil && node.URL == plannedURL },
	})
	if availablePlanned.TranscodeNode == nil {
		t.Fatal("planned executor retained the adopted session reservation")
	}
	fullAdopted := planner.PlanRoute(nodepool.RouteRequest{
		SessionID: "adopted-probe", NeedsTranscode: true,
		TranscodeEligible: func(node *nodepool.Node) bool { return node != nil && node.URL == adoptedURL },
	})
	if fullAdopted.TranscodeNode != nil {
		t.Fatalf("adopted executor bypassed its restored reservation: %+v", fullAdopted)
	}
	fullAdoptedProxy := planner.PlanRoute(nodepool.RouteRequest{
		SessionID: "adopted-proxy-probe", NeedsProxy: true,
		ProxyEligible: func(node *nodepool.Node) bool { return node != nil && node.URL == adoptedProxyURL },
	})
	if fullAdoptedProxy.ProxyNode != nil {
		t.Fatalf("adopted proxy bypassed its restored reservation: %+v", fullAdoptedProxy)
	}
}

func TestMasterManifestWrapsRemoteCopyMediaPlaylistAsVariant(t *testing.T) {
	const adoptedURL = "http://adopted.invalid"
	handler, _, playbackStore := newRemoteTranscodeHandler(t, adoptedURL, &stubRecipeNodeStore{})
	transcodes := nodepool.NewTranscodePool()
	transcodes.SetNodes([]*nodepool.Node{{URL: adoptedURL, Enabled: true, Healthy: true}})
	proxies := nodepool.NewProxyPool()
	proxies.SetNodes([]*nodepool.Node{{URL: "https://proxy.example", Enabled: true, Healthy: true}})
	handler.NodePlanner = nodepool.NewPlanner(proxies, transcodes)

	source := testRemoteTranscodeSource()
	source.HLSRemux = true
	card := playback.NewRecipeCard(7, "profile-1", source.FileID, adoptedURL, playback.TranscodeOpts{
		SessionID: "upstream-1", InputPath: "/media/movie.mkv",
		TargetCodecVideo: "copy", TargetCodecAudio: "copy",
		SegmentDuration:   compatSegmentDuration,
		AudioTrackIndex:   compatAudioTrackIndexOrDefault(source),
		RequireAudioTrack: true,
	})
	playbackStore.Put(PlaybackSession{
		ID: "play-1", CompatToken: "compat-token", RouteItemID: "item",
		MediaSources: []PlaybackMediaSource{source}, UpstreamSessionID: "upstream-1",
		UpstreamPlayMethod: "transcode", TranscodeStarted: true, Recipe: &card,
	})
	request := httptest.NewRequest(http.MethodGet, "/Videos/item/remux-v1/master.m3u8?PlaySessionId=play-1&MediaSourceId="+source.ID, nil)
	request = withCompatRemuxV1Route(request)
	request = request.WithContext(context.WithValue(request.Context(), compatSessionKey, &Session{
		Token: "compat-token", StreamAppUserID: 7, ProfileID: "profile-1",
	}))
	recorder := httptest.NewRecorder()

	handler.HandleMasterManifest(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	if location := recorder.Header().Get("Location"); location != "" {
		t.Fatalf("copy master unexpectedly redirected to %q", location)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "#EXT-X-STREAM-INF:") || !strings.Contains(body, "https://proxy.example/stream/transcode/") {
		t.Fatalf("copy master does not wrap the signed remote media playlist:\n%s", body)
	}
}

// newRemoteTranscodeHandler builds a handler wired for the remote (offloaded)
// transcode path: a fake node that accepts /transcode/start, an upstream
// session carrying the native identity used to build the recipe, and a stub
// recipe store standing in for the control-plane Redis store.
func newRemoteTranscodeHandler(t *testing.T, nodeURL string, recipeStore *stubRecipeNodeStore) (*PlaybackHandler, *testCompatSessionManager, *PlaybackSessionStore) {
	t.Helper()

	playbackStore := NewPlaybackSessionStore(time.Hour, nil)
	sessionMgr := &testCompatSessionManager{
		sessions: map[string]*playback.Session{
			"upstream-1": {
				ID:               "upstream-1",
				UserID:           7,
				ProfileID:        "profile-1",
				MediaFileID:      42,
				PlayMethod:       playback.PlayTranscode,
				BasePlayMethod:   playback.PlayTranscode,
				TranscodeNodeURL: nodeURL,
			},
		},
	}
	handler := &PlaybackHandler{
		playbackStore:   playbackStore,
		sessionMgr:      sessionMgr,
		fileResolver:    testCompatFileResolver{file: &models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"}},
		tm:              playback.NewTranscodeManager(),
		JWTSecret:       "test-secret",
		RecipeNodeStore: recipeStore,
	}
	return handler, sessionMgr, playbackStore
}

// fakeTranscodeNode returns an httptest server that accepts /transcode/start
// with 202 Accepted (the only response the start path inspects) and records
// the request body it received.
func fakeTranscodeNode(t *testing.T, received *transcodenode.TranscodeStartRequest) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/transcode/start" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var request transcodenode.TranscodeStartRequest
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		if received != nil {
			*received = request
		}
		writeJSON(w, http.StatusAccepted, transcodenode.TranscodeStartResponse{
			SessionID: request.SessionID, Status: "started",
			AudioRecipeVersion:    request.AudioRecipeVersion,
			RequireAudioTrack:     request.RequireAudioTrack,
			CopyFMP4RecipeVersion: request.CopyFMP4RecipeVersion,
			ThrottleSeconds:       request.ThrottleSeconds,
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testRemoteTranscodeSource() PlaybackMediaSource {
	codec := NewResourceIDCodec()
	version := testCompatVersion()
	source := testCompatSource(codec, version)
	return source
}

// TestStartRemoteTranscode_UpdateFailureRollsBackNode asserts the local-path
// rollback is mirrored: a compat-store Update failure closes the already-started
// node ffmpeg (DELETE /transcode/{id}) so it isn't leaked.
func TestStartRemoteTranscode_UpdateFailureRollsBackNode(t *testing.T) {
	recipeStore := &stubRecipeNodeStore{}
	deleted := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/transcode/start":
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodDelete:
			deleted <- r.URL.Path
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	handler, _, _ := newRemoteTranscodeHandler(t, srv.URL, recipeStore)
	// No play session put → Update("missing") fails, triggering rollback.
	source := testRemoteTranscodeSource()
	err := handler.startRemoteTranscode(context.Background(), "missing", "upstream-1", source, &models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"}, 0, srv.URL)
	if err == nil {
		t.Fatal("expected error when compat Update fails")
	}
	want := 137*time.Second + playback.ManifestStartupTimeout + tonemap.SourcePreflightTimeout(100) + transcodenode.TranscodeStartReadinessTimeout
	if got := handler.remoteTranscodeStartTimeout(request, (137 * time.Second).Milliseconds()); got != want {
		t.Fatalf("remote transcode start timeout = %v, want %v", got, want)
	}
	// Still bounded — the advertisement comes off the wire from a worker — but
	// at the ceiling the probe formula produces, not a round number a real
	// nine-device node already exceeds.
	maxWant := playback.MaxCapabilityRequestTimeout() + playback.ManifestStartupTimeout + tonemap.SourcePreflightTimeout(100) + transcodenode.TranscodeStartReadinessTimeout
	if got := handler.remoteTranscodeStartTimeout(request, (24 * time.Hour).Milliseconds()); got != maxWant {
		t.Fatalf("bounded remote transcode start timeout = %v, want %v", got, maxWant)
	}
	// Without an advertisement, the local hardware policy can price a cold
	// probe above the fixed fallback, which is a floor rather than a ceiling.
	coldProbeBudget := playback.ColdCapabilityRequestTimeout(nil, handler.HWAccel, "", compatRemoteNodeProbeFallbackTimeout)
	fallbackWant := coldProbeBudget + playback.ManifestStartupTimeout + tonemap.SourcePreflightTimeout(100) + transcodenode.TranscodeStartReadinessTimeout
	if got := handler.remoteTranscodeStartTimeout(request, 0); got != fallbackWant {
		t.Fatalf("missing-budget remote transcode start timeout = %v, want %v", got, fallbackWant)
	}
}

// TestStartRemoteTranscode_NodeRestartReconstruct covers the node-restart leg:
// central persists the recipe to the control-plane store at start, the node
// loses all in-memory state, and a reconstruct fetch via the store's Get
// rebuilds the same recipe the node would re-spawn ffmpeg from (rather than a
// Redis miss → 404).
func TestStartRemoteTranscode_NodeRestartReconstruct(t *testing.T) {
	recipeStore := &stubRecipeNodeStore{}
	node := fakeTranscodeNode(t, nil)
	handler, _, playbackStore := newRemoteTranscodeHandler(t, node.URL, recipeStore)

	playbackStore.Put(PlaybackSession{
		ID:                 "play-1",
		CompatToken:        "token-1",
		UpstreamSessionID:  "upstream-1",
		UpstreamPlayMethod: "transcode",
		MediaSources:       []PlaybackMediaSource{testRemoteTranscodeSource()},
	})

	source := testRemoteTranscodeSource()
	err := handler.startRemoteTranscode(
		context.Background(),
		"play-1",
		"upstream-1",
		source,
		&models.MediaFile{ID: 42, FilePath: "/media/movie.mkv"},
		0,
		node.URL,
	)
	if err != nil {
		t.Fatalf("startRemoteTranscode: %v", err)
	}

	// Node side: it lost its session map; reconstruct reads the recipe central
	// wrote keyed by the upstream session id.
	card, ok := recipeStore.Get("upstream-1")
	if !ok {
		t.Fatal("expected recipe in control-plane store after remote start")
	}
	if card.SessionID != "upstream-1" {
		t.Fatalf("recipe SessionID = %q, want upstream-1", card.SessionID)
	}
	if card.TranscodeNodeURL != node.URL {
		t.Fatalf("recipe TranscodeNodeURL = %q, want %q", card.TranscodeNodeURL, node.URL)
	}
	// The recipe must be reconstruct-complete: the node refuses to rebuild from a
	// recipe lacking encode parameters (server.go reconstructFromToken).
	if card.SegmentDuration <= 0 || card.TargetCodecVideo == "" {
		t.Fatalf("recipe not reconstruct-complete: seg=%d video=%q", card.SegmentDuration, card.TargetCodecVideo)
	}
	if card.UserID != 7 || card.ProfileID != "profile-1" || card.MediaFileID != 42 {
		t.Fatalf("recipe identity wrong: user=%d profile=%q file=%d", card.UserID, card.ProfileID, card.MediaFileID)
	}
	if card.InputPath != "/media/movie.mkv" {
		t.Fatalf("recipe InputPath = %q, want /media/movie.mkv", card.InputPath)
	}
}
