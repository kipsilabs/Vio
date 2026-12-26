package transcodenode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/downloadprepare"
	"github.com/Silo-Server/silo-server/internal/mediaprobe"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/nodeauth/nodeauthtest"
	"github.com/Silo-Server/silo-server/internal/nodeconfig"
	"github.com/Silo-Server/silo-server/internal/noderouting"
	"github.com/Silo-Server/silo-server/internal/nodesessions"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/streamtoken"
	"github.com/Silo-Server/silo-server/internal/tonemap"
)

const testSecret = "node-reconstruct-test-secret"

type allowInputPaths struct{}

func (allowInputPaths) Allowed(context.Context, string) (bool, error) {
	return true, nil
}

type blockingSessionTracker struct {
	trackStarted  chan struct{}
	trackRelease  chan struct{}
	removeStarted chan struct{}

	mu                sync.Mutex
	events            []string
	tracked           nodesessions.SessionInfo
	trackHasDeadline  bool
	removeHasDeadline bool
}

type recordingSessionTracker struct {
	mu      sync.Mutex
	tracked []nodesessions.SessionInfo
	removed []string
}

func (t *recordingSessionTracker) Track(_ context.Context, info nodesessions.SessionInfo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tracked = append(t.tracked, info)
}

func (t *recordingSessionTracker) Remove(_ context.Context, sessionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.removed = append(t.removed, sessionID)
}

func (*recordingSessionTracker) Cleanup(context.Context) {}
func (*recordingSessionTracker) NodeURL() string         { return "http://node" }
func (*recordingSessionTracker) NodeName() string        { return "node" }

// newTestServer builds a transcode Server on a test configuration, whose
// opener opens the path a job's grant names. The tracker is left nil: the
// guard-rejection cases never reach the spawn/track path.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	w := nodeconfig.NewWatcher(nil, nil, nil, nodeconfig.BootstrapOverrides{})
	cfg := &config.Config{}
	cfg.Auth.JWTSecret = testSecret
	cfg.Playback.TranscodeDir = t.TempDir()
	cfg.Download.ArtifactDir = filepath.Join(cfg.Playback.TranscodeDir, downloadprepare.ArtifactDirectoryName)
	w.SetConfigForTest(cfg)
	return &Server{
		watcher:                   w,
		inputPaths:                allowInputPaths{},
		transcodeDir:              cfg.Playback.TranscodeDir,
		artifactRoot:              filepath.Join(cfg.Playback.TranscodeDir, downloadprepare.ArtifactDirectoryName),
		sessions:                  make(map[string]*playback.TranscodeSession),
		progressiveRemuxes:        make(map[string]progressiveRemuxRequest),
		stoppedProgressiveRemuxes: make(map[string]time.Time),
		lastAccess:                make(map[string]time.Time),
	}
}

func nodeToneMapTrack() models.VideoTrack {
	return models.VideoTrack{
		Codec: "hevc", Profile: "Main 10", BitDepth: 10, PixelFormat: "yuv420p10le",
		ColorRange: "tv", ColorPrimaries: "bt2020", ColorTransfer: "smpte2084", ColorSpace: "bt2020nc",
	}
}

func writeNodeToneMapFFprobe(t *testing.T, ffmpegPath string, track models.VideoTrack) {
	t.Helper()
	stream := map[string]any{
		"index": 0, "codec_name": track.Codec, "codec_type": "video", "profile": track.Profile,
		"level": track.Level, "width": track.Width, "height": track.Height, "avg_frame_rate": track.FrameRate,
		"pix_fmt": track.PixelFormat, "bits_per_raw_sample": track.BitDepth, "color_range": track.ColorRange,
		"color_primaries": track.ColorPrimaries, "color_transfer": track.ColorTransfer, "color_space": track.ColorSpace,
	}
	output, err := json.Marshal(map[string]any{"streams": []any{stream}})
	if err != nil {
		t.Fatal(err)
	}
	probePath := mediaprobe.FFprobePathFromFFmpeg(ffmpegPath)
	script := "#!/bin/sh\nprintf '%s' '" + strings.ReplaceAll(string(output), "'", "'\\''") + "'\n"
	if err := os.WriteFile(probePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// useFakeFFmpeg installs script as the server's FFmpeg binary and returns its
// path.
func useFakeFFmpeg(t *testing.T, server *Server, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	server.watcher.Config().Playback.FFmpegPath = path
	return path
}

// toneMapFFmpegScript is a fake FFmpeg that advertises software tone mapping,
// passes its smoke encode, and otherwise runs body.
func toneMapFFmpegScript(body string) string {
	return "#!/bin/sh\n" +
		"case \" $* \" in\n" +
		"  *\" -filters \"*) printf ' T.. zscale V->V scale\\n T.. tonemapx V->V tone-map\\n T.. sidedata V->V metadata\\n'; exit 0;;\n" +
		"  *\" -encoders \"*) printf ' V..... libx264 H.264\\n'; exit 0;;\n" +
		"  *\" -f null \"*) exit 0;;\n" +
		"esac\n" + body
}

// useToneMapFFmpeg installs toneMapFFmpegScript(body) with software encoding
// and an FFprobe that reports nodeToneMapTrack.
func useToneMapFFmpeg(t *testing.T, server *Server, body string) {
	t.Helper()
	ffmpegPath := useFakeFFmpeg(t, server, toneMapFFmpegScript(body))
	server.watcher.Config().Playback.HWAccel = playback.HWAccelNone
	writeNodeToneMapFFprobe(t, ffmpegPath, nodeToneMapTrack())
}

// nodeToneMapRevision is the source revision of a size-byte file whose only
// video track is nodeToneMapTrack.
func nodeToneMapRevision(size int64) tonemap.SourceRevision {
	return tonemap.RevisionForFile(&models.MediaFile{ID: 1, FileSize: size, VideoTracks: []models.VideoTrack{nodeToneMapTrack()}})
}

// toneMapPrepareRequest is a software tone-mapped H.264 download of inputPath.
func toneMapPrepareRequest(artifactID, inputPath string, revision tonemap.SourceRevision) downloadprepare.Request {
	return downloadprepare.Request{
		ArtifactID: artifactID, InputPath: inputPath,
		TargetCodecVideo: "h264", TargetCodecAudio: "aac", AudioTrackIndex: -1,
		ToneMapPolicy: tonemap.PolicySoftwareOnly, ToneMapMode: tonemap.ModeSoftware,
		ToneMapSourceKind: tonemap.SourcePQ, ToneMapRecipeVersion: playback.TransformationHDRToSDRToneMapRecipeVersionV3,
		ToneMapSourceRevision: revision,
	}
}

// writeNodeSource writes content as a media source and returns its path and
// size.
func writeNodeSource(t *testing.T, content string) (string, int64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.mkv")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, int64(len(content))
}

// writeArtifact writes content as the artifact file name under the server's
// artifact root and returns its path.
func writeArtifact(t *testing.T, server *Server, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(server.artifactRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(server.artifactRoot, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// jsonRequest posts body to path. A start or preparation request without a
// source grant is granted its input path, which the test server's opener
// opens as the source.
func jsonRequest(t *testing.T, path string, body any) *http.Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
}

func postStartRequest(t *testing.T, server *Server, body any) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.handleStart(recorder, jsonRequest(t, "/transcode/start", body))
	return recorder
}

func postPrepare(t *testing.T, server *Server, body any) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.handleDownloadPrepare(recorder, jsonRequest(t, "/downloads/prepare", body))
	return recorder
}

// startRegisteredSession starts request, requires 202, and returns the
// response with the session it registered. The session is closed on cleanup.
func startRegisteredSession(t *testing.T, server *Server, request TranscodeStartRequest) (*httptest.ResponseRecorder, *playback.TranscodeSession) {
	t.Helper()
	recorder := postStartRequest(t, server, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", recorder.Code, recorder.Body.String())
	}
	server.mu.RLock()
	session := server.sessions[request.SessionID]
	server.mu.RUnlock()
	if session == nil {
		t.Fatal("session was not registered")
	}
	t.Cleanup(func() { _ = session.CloseProcess() })
	return recorder, session
}

// progressiveRemuxClaims is a stream token for a progressive remux that node 11
// executes.
func progressiveRemuxClaims(sessionID, mediaPath, transportID string) streamtoken.Claims {
	return streamtoken.Claims{
		SessionID: sessionID, MediaPath: mediaPath, PlayMethod: string(playback.PlayRemux),
		TranscodeNode: "http://node", TranscodeTransportID: transportID,
		RoutingWorkload: string(noderouting.WorkloadRemux), RoutingExecution: string(noderouting.ExecutionTranscode),
		RoutingExecutionNodeID: 11, RoutingEgress: string(noderouting.EgressProxy),
	}
}

// remuxRequest is a progressive remux request for the claims' transport that
// carries the signed claims as its stream token.
func remuxRequest(t *testing.T, method string, claims streamtoken.Claims) *http.Request {
	t.Helper()
	token, err := streamtoken.Sign(claims, testSecret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := withNodeRouteParams(httptest.NewRequest(method, "/remux/"+claims.TranscodeTransportID, nil),
		map[string]string{"session_id": claims.TranscodeTransportID})
	request.Header.Set("X-Silo-Stream-Token", token)
	return request
}

func stopRequest(id string) *http.Request {
	return withNodeRouteParams(httptest.NewRequest(http.MethodDelete, "/transcode/"+id, nil), map[string]string{"session_id": id})
}

func withNodeRouteParams(req *http.Request, values map[string]string) *http.Request {
	routeCtx := chi.NewRouteContext()
	for key, value := range values {
		routeCtx.URLParams.Add(key, value)
	}
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
}

func TestHandleDownloadPrepareKeepsStartupArtifactRootAcrossReload(t *testing.T) {
	server := newTestServer(t)
	artifactDir := server.artifactRoot
	server.watcher.Config().Download.ArtifactDir = t.TempDir()
	server.watcher.Config().Playback.TranscodeDir = t.TempDir()
	useFakeFFmpeg(t, server, "#!/bin/sh\nfor last; do :; done\nprintf artifact > \"$last\"\n")
	server.watcher.Config().Playback.HWAccel = "none"
	outputPath := filepath.Join(artifactDir, "artifact-1.mp4")
	rr := postPrepare(t, server, downloadprepare.Request{
		ArtifactID: "artifact-1", InputPath: "/media/movie.mkv",
		TargetCodecVideo: "copy", TargetCodecAudio: "copy", AudioTrackIndex: -1,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	info, err := os.Stat(outputPath)
	if err != nil {
		t.Fatalf("prepared output: %v", err)
	}
	responseBody := rr.Body.String()
	var result downloadprepare.Result
	if err := json.Unmarshal([]byte(responseBody), &result); err != nil {
		t.Fatal(err)
	}
	if result.ArtifactID != "artifact-1" || result.FileSize != info.Size() || strings.Contains(responseBody, artifactDir) {
		t.Fatalf("prepare result = %+v body=%s", result, responseBody)
	}
	if got := server.activeJobs.Load(); got != 0 {
		t.Fatalf("active jobs after prepare = %d, want 0", got)
	}
}

func TestHandleDownloadPreparePublishesToneMapReceiptAndStatusAttestation(t *testing.T) {
	server := newTestServer(t)
	inputPath, size := writeNodeSource(t, "source")
	useToneMapFFmpeg(t, server, "for last; do :; done\nprintf artifact > \"$last\"\n")
	revision := nodeToneMapRevision(size)
	prepareRequest := toneMapPrepareRequest("artifact-tone-map", inputPath, revision)

	recorder := postPrepare(t, server, prepareRequest)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	want := downloadprepare.Result{
		ArtifactID:                       "artifact-tone-map",
		FileSize:                         int64(len("artifact")),
		ToneMapRecipeVersion:             playback.TransformationHDRToSDRToneMapRecipeVersionV3,
		ToneMapMode:                      tonemap.ModeSoftware,
		ToneMapSourceRevisionFingerprint: revision.Fingerprint(),
		ExecutionFingerprint:             prepareRequest.ExecutionFingerprint(),
	}
	var result downloadprepare.Result
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result != want {
		t.Fatalf("prepare result = %+v, want %+v", result, want)
	}
	outputPath := filepath.Join(server.artifactRoot, "artifact-tone-map.mp4")
	receiptBytes, err := os.ReadFile(outputPath + ".receipt.json")
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	var receipt downloadprepare.Result
	if err := json.Unmarshal(receiptBytes, &receipt); err != nil {
		t.Fatalf("decode receipt: %v", err)
	}
	if receipt != want {
		t.Fatalf("stored receipt = %+v, want %+v", receipt, want)
	}
	if _, err := os.Stat(outputPath + ".receipt.json.part"); !os.IsNotExist(err) {
		t.Fatalf("receipt partial remains after publication: %v", err)
	}

	head := httptest.NewRequest(http.MethodHead, "/downloads/artifacts/artifact-tone-map", nil)
	nodeauthtest.Sign(t, head, testSecret)
	headRecorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(headRecorder, head)
	if headRecorder.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, body = %s", headRecorder.Code, headRecorder.Body.String())
	}
	if got := headRecorder.Header().Get("X-Vio-Tone-Map-Recipe-Version"); got != want.ToneMapRecipeVersion {
		t.Fatalf("recipe header = %q, want %q", got, want.ToneMapRecipeVersion)
	}
	if got := headRecorder.Header().Get("X-Vio-Tone-Map-Mode"); got != string(want.ToneMapMode) {
		t.Fatalf("mode header = %q, want %q", got, want.ToneMapMode)
	}
	if got := headRecorder.Header().Get("X-Vio-Tone-Map-Source-Revision-Fingerprint"); got != want.ToneMapSourceRevisionFingerprint {
		t.Fatalf("source revision header = %q, want %q", got, want.ToneMapSourceRevisionFingerprint)
	}
}

func TestHandleDownloadPrepareReexecutesValidRecipeAfterMissingOrMismatchedReceipt(t *testing.T) {
	for _, test := range []struct {
		name          string
		writeMismatch bool
	}{
		{name: "missing receipt"},
		{name: "mismatched receipt", writeMismatch: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newTestServer(t)
			inputPath, size := writeNodeSource(t, "source")
			useToneMapFFmpeg(t, server, "for last; do :; done\nprintf newbytes > \"$last\"\n")
			outputPath := writeArtifact(t, server, "artifact-reexecute.mp4", "oldbytes")
			if test.writeMismatch {
				if err := writeDownloadArtifactReceipt(outputPath, downloadprepare.Result{
					ArtifactID: "artifact-reexecute", FileSize: int64(len("oldbytes")),
					ToneMapRecipeVersion: "stale", ToneMapMode: tonemap.ModeSoftware,
					ToneMapSourceRevisionFingerprint: "wrong",
				}); err != nil {
					t.Fatal(err)
				}
			}
			revision := nodeToneMapRevision(size)
			request := toneMapPrepareRequest("artifact-reexecute", inputPath, revision)
			recorder := postPrepare(t, server, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			if got, err := os.ReadFile(outputPath); err != nil || string(got) != "newbytes" {
				t.Fatalf("artifact = %q, %v; want re-executed bytes", got, err)
			}
			receipt, err := readDownloadArtifactReceipt(outputPath)
			if err != nil || receipt.ToneMapRecipeVersion != request.ToneMapRecipeVersion ||
				receipt.ToneMapMode != request.ToneMapMode || receipt.ToneMapSourceRevisionFingerprint != revision.Fingerprint() {
				t.Fatalf("replacement receipt = %+v, %v", receipt, err)
			}
		})
	}
}

func TestHandleDownloadPrepareConcurrentSameArtifactPublishesOnce(t *testing.T) {
	server := newTestServer(t)
	inputPath, size := writeNodeSource(t, "source")
	counterPath := filepath.Join(t.TempDir(), "prepare-count")
	useToneMapFFmpeg(t, server, fmt.Sprintf("printf x >> %q\n", counterPath)+
		"sleep 0.1\n"+
		"for last; do :; done\n"+
		"printf newbytes > \"$last\"\n")
	request := toneMapPrepareRequest("artifact-concurrent", inputPath, nodeToneMapRevision(size))
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		prepare := jsonRequest(t, "/downloads/prepare", request)
		go func() {
			<-start
			recorder := httptest.NewRecorder()
			server.handleDownloadPrepare(recorder, prepare)
			results <- recorder
		}()
	}
	close(start)
	for range 2 {
		recorder := <-results
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
	}
	if count, err := os.ReadFile(counterPath); err != nil || string(count) != "x" {
		t.Fatalf("prepare executions = %q, %v; want one", count, err)
	}
}

// Requests the node cannot execute as written are refused with 400 before
// anything runs.
func TestHandleStartAndPrepareRejectInvalidRequests(t *testing.T) {
	for _, test := range []struct {
		name         string
		prepare      bool
		catalogPaths bool
		artifactDir  string // relative to the transcode root; empty keeps the default
		body         any
	}{
		{name: "start with unversioned source audio recipe", body: TranscodeStartRequest{
			SessionID: "unversioned-downmix", InputPath: "/media/movie.mkv",
			SourceAudioChannels: 6,
		}},
		{name: "start with unversioned copy fMP4 recipe", body: TranscodeStartRequest{
			SessionID: "unversioned-copy", InputPath: "/media/movie.mkv",
			TargetCodecVideo: "copy",
		}},
		{name: "start with session id outside the transcode root", body: TranscodeStartRequest{
			SessionID: "../sibling", InputPath: "/media/movie.mkv",
			TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2,
		}},
		{name: "start with session id naming the transcode root", body: TranscodeStartRequest{
			SessionID: ".", InputPath: "/media/movie.mkv",
			TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2,
		}},
		{name: "start with session id naming the prepared-download store", body: TranscodeStartRequest{
			SessionID: downloadprepare.ArtifactDirectoryName, InputPath: "/media/movie.mkv",
			TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2,
		}},
		{name: "start with session id naming the prepared-download store in another case", body: TranscodeStartRequest{
			SessionID: "Download-Artifacts", InputPath: "/media/movie.mkv",
			TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2,
		}},
		{name: "start with session id naming a configured prepared-download store", artifactDir: "prepared/store",
			body: TranscodeStartRequest{
				SessionID: "prepared", InputPath: "/media/movie.mkv",
				TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2,
			}},
		{name: "start with unapproved input path", catalogPaths: true,
			body: json.RawMessage(`{"session_id":"unsafe-input","input_path":"http://example.test/movie.mkv"}`)},
		{name: "prepare with partial stereo downmix recipe", prepare: true, body: downloadprepare.Request{
			ArtifactID: "artifact-unversioned-downmix", InputPath: "/media/movie.mkv",
			TargetCodecAudio: "aac", SourceAudioChannels: 6,
		}},
		{name: "prepare with invalid artifact id", prepare: true, body: downloadprepare.Request{
			ArtifactID: "../artifact-2", InputPath: "/media/movie.mkv",
			TargetCodecVideo: "h264", TargetCodecAudio: "aac",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newTestServer(t)
			if test.catalogPaths {
				server.inputPaths = NewCatalogPathAuthorizer(staticCatalogPaths{})
			}
			if test.artifactDir != "" {
				server.artifactRoot = filepath.Join(server.transcodeDir, test.artifactDir)
			}
			post := postStartRequest
			if test.prepare {
				post = postPrepare
			}
			if recorder := post(t, server, test.body); recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestHandleStartAttestsRecipeVersions(t *testing.T) {
	for _, test := range []struct {
		name    string
		request TranscodeStartRequest
		receipt func(TranscodeStartResponse) string
		want    string
	}{
		{
			name: "stereo downmix",
			request: TranscodeStartRequest{
				SessionID: "attested-downmix", InputPath: "/media/movie.mkv",
				SourceAudioChannels: 6, AudioRecipeVersion: playback.TransformationAudioToAACRecipeVersionV3,
				TargetCodecVideo: "h264", TargetCodecAudio: "aac", TargetAudioChannels: 2, SegmentDuration: 2,
			},
			receipt: func(response TranscodeStartResponse) string { return response.AudioRecipeVersion },
			want:    playback.TransformationAudioToAACRecipeVersionV3,
		},
		{
			name: "copy fMP4",
			request: TranscodeStartRequest{
				SessionID: "attested-copy", InputPath: "/media/movie.mkv",
				SourceVideoCodec: "hevc", TargetCodecVideo: "copy", TargetCodecAudio: "copy",
				CopyFMP4RecipeVersion: playback.CopyFMP4RecipeVersion, SegmentDuration: 2,
			},
			receipt: func(response TranscodeStartResponse) string { return response.CopyFMP4RecipeVersion },
			want:    playback.CopyFMP4RecipeVersion,
		},
		{
			// Without the echo the API refuses the node rather than publish
			// fMP4 under a plan that promises MPEG-TS.
			name: "copy MPEG-TS",
			request: TranscodeStartRequest{
				SessionID: "attested-copy-ts", InputPath: "/media/movie.mkv",
				SourceVideoCodec: "hevc", TargetCodecVideo: "copy", TargetCodecAudio: "copy",
				CopyFMP4RecipeVersion: playback.CopyFMP4RecipeVersion, CopyVideoMPEGTS: true, SegmentDuration: 2,
			},
			receipt: func(response TranscodeStartResponse) string { return strconv.FormatBool(response.CopyVideoMPEGTS) },
			want:    "true",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newLoopingFFmpegServer(t)
			// The session is registered and closed by the helper.
			recorder, _ := startRegisteredSession(t, server, test.request)
			var response TranscodeStartResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if got := test.receipt(response); got != test.want {
				t.Fatalf("recipe receipt = %q, want %q", got, test.want)
			}
		})
	}
}

func TestDownloadArtifactRoutesServeRangeAndDeleteNodeLocalFile(t *testing.T) {
	server := newTestServer(t)
	if _, protected := server.activeSessionIDs()[downloadprepare.ArtifactDirectoryName]; !protected {
		t.Fatal("artifact directory is not protected from the orphan transcode sweep")
	}
	path := writeArtifact(t, server, "artifact-range.mp4", "0123456789")
	if err := os.WriteFile(path+".receipt.json", []byte(`{"artifact_id":"artifact-range"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/downloads/artifacts/artifact-range", nil)
	nodeauthtest.Sign(t, req, testSecret)
	req.Header.Set("Range", "bytes=3-6")
	rr := httptest.NewRecorder()
	server.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent || rr.Body.String() != "3456" {
		t.Fatalf("GET status=%d body=%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "bytes 3-6/10" {
		t.Fatalf("Content-Range = %q", got)
	}

	deleteReq := httptest.NewRequest(http.MethodDelete, "/downloads/artifacts/artifact-range", nil)
	nodeauthtest.Sign(t, deleteReq, testSecret)
	deleteRR := httptest.NewRecorder()
	server.Handler().ServeHTTP(deleteRR, deleteReq)
	if deleteRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE status=%d body=%s", deleteRR.Code, deleteRR.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("artifact still exists: %v", err)
	}
	if _, err := os.Stat(path + ".receipt.json"); !os.IsNotExist(err) {
		t.Fatalf("artifact receipt still exists: %v", err)
	}
}

// The core decides every progressive remux; the node answers its refusals as
// it answered the same conditions when it checked the token itself, and
// starts nothing. A transport this process stopped is refused before the core
// is asked.
func TestHandleProgressiveRemuxAnswersCoreRefusals(t *testing.T) {
	for _, test := range []struct {
		err  error
		want int
	}{
		{refusal(http.StatusForbidden, nodecontrol.ResolveInvalidToken), http.StatusUnauthorized},
		{refusal(http.StatusForbidden, nodecontrol.ResolveWrongRoute), http.StatusServiceUnavailable},
		{refusal(http.StatusGone, nodecontrol.ResolveDenied), http.StatusGone},
		{refusal(http.StatusGone, nodecontrol.ResolveStopped), http.StatusGone},
		{refusal(http.StatusGone, nodecontrol.ResolveSourceChanged), http.StatusBadRequest},
		{refusal(http.StatusNotFound, nodecontrol.ResolveNotFound), http.StatusNotFound},
		{&nodecontrol.StatusError{Path: nodecontrol.PathResolve, Status: http.StatusServiceUnavailable}, http.StatusServiceUnavailable},
		{errors.New("connection refused"), http.StatusServiceUnavailable},
	} {
		server := newTestServer(t)
		claims := progressiveRemuxClaims("playback-1", "/media/movie.mkv", "transport-1")
		request := remuxRequest(t, server, http.MethodGet, claims)
		coreOf(server).refuse("transport-1", test.err)
		rr := httptest.NewRecorder()

		server.handleRemux(rr, request)

		if rr.Code != test.want {
			t.Fatalf("%v: status = %d, want %d (body %s)", test.err, rr.Code, test.want, rr.Body.String())
		}
		if got := server.activeJobs.Load(); got != 0 || len(sourcesOf(server).opened) != 0 {
			t.Fatalf("%v: active jobs = %d, sources opened = %d, want neither", test.err, got, len(sourcesOf(server).opened))
		}
	}

	server := newTestServer(t)
	claims := progressiveRemuxClaims("playback-1", "/media/movie.mkv", "transport-1")
	claims.RoutingExecution = string(noderouting.ExecutionProxy)
	claims.RoutingExecutionNodeID = 0
	rr := httptest.NewRecorder()

	server.handleRemux(rr, remuxRequest(t, http.MethodGet, claims))

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if got := server.activeJobs.Load(); got != 0 {
		t.Fatalf("active jobs = %d, want no FFmpeg start", got)
	}
}

func TestHandleStopCancelsProgressiveRemux(t *testing.T) {
	server := newTestServer(t)
	tracker := &recordingSessionTracker{}
	server.tracker = tracker
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	releaseHandler := make(chan struct{})
	server.activeJobs.Add(1)
	server.progressiveRemuxes["transport-1"] = progressiveRemuxRequest{
		id: 1, playbackSessionID: "playback-1", cancel: cancel, done: done,
	}
	req := stopRequest("transport-1")
	rr := httptest.NewRecorder()
	waitCtx, cancelWait := context.WithTimeout(t.Context(), time.Second)
	defer cancelWait()
	go func() {
		<-ctx.Done()
		<-releaseHandler
		server.activeJobs.Add(-1)
		server.mu.Lock()
		delete(server.progressiveRemuxes, "transport-1")
		server.mu.Unlock()
		close(done)
	}()
	stopDone := make(chan struct{})
	go func() {
		server.handleStop(rr, req)
		close(stopDone)
	}()

	select {
	case <-ctx.Done():
	case <-waitCtx.Done():
		t.Fatal("progressive remux was not canceled")
	}
	server.mu.RLock()
	_, retained := server.progressiveRemuxes["transport-1"]
	server.mu.RUnlock()
	if !retained {
		t.Fatal("stop discarded the progressive remux completion handle before its handler exited")
	}
	select {
	case <-stopDone:
		t.Fatal("stop returned before the progressive remux handler exited")
	default:
	}
	close(releaseHandler)
	select {
	case <-stopDone:
	case <-waitCtx.Done():
		t.Fatal("stop did not return after the progressive remux handler exited")
	}
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if got := server.activeJobs.Load(); got != 0 {
		t.Fatalf("active jobs after stop = %d, want 0", got)
	}
	// A running remux is tracked under the viewer's playback session id.
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if len(tracker.removed) != 1 || tracker.removed[0] != "playback-1" {
		t.Fatalf("removed sessions = %v, want playback session %q", tracker.removed, "playback-1")
	}
}

// A force reload asks the core to revoke this node's recipes before it tears
// its sessions down, under the reload gate. A revocation the core refuses
// fails the reload, which the operator retries; the sessions go regardless.
func TestForceReloadRevokesThroughTheCoreFirst(t *testing.T) {
	for _, revokeErr := range []error{nil, &nodecontrol.StatusError{Path: nodecontrol.PathRevokeRecipes, Status: http.StatusServiceUnavailable}} {
		server := newTestServer(t)
		session := &playback.TranscodeSession{}
		server.sessions["live"] = session
		server.activeJobs.Store(1)
		core := &revokeCheckingCore{server: server, err: revokeErr}
		server.core = core
		rr := httptest.NewRecorder()

		server.handleForceReload(rr, httptest.NewRequest(http.MethodPost, "/admin/force-reload", nil))

		want := http.StatusNoContent
		if revokeErr != nil {
			want = http.StatusInternalServerError
		}
		if rr.Code != want || !core.sawLiveSession {
			t.Fatalf("revoke error %v: status = %d (want %d), revoked while the session was live = %v",
				revokeErr, rr.Code, want, core.sawLiveSession)
		}
		if server.hostsSession("live") {
			t.Fatalf("revoke error %v: the force reload left the session running", revokeErr)
		}
	}
}

// revokeCheckingCore records whether the node still ran its session when it
// asked for the revocation.
type revokeCheckingCore struct {
	fakeCore
	server         *Server
	err            error
	sawLiveSession bool
}

func (c *revokeCheckingCore) RevokeRecipes(context.Context) error {
	c.server.mu.RLock()
	c.sawLiveSession = len(c.server.sessions) > 0
	c.server.mu.RUnlock()
	return c.err
}

func requestWithToken(sessionID, token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/transcode/"+sessionID+"/master.m3u8", nil)
	if token != "" {
		r.Header.Set("X-Silo-Stream-Token", token)
	}
	return r
}

// A client that negotiated hls_variable_substitution_v1 gets EXT-X-DEFINE in
// the playlists the node builds itself from its first fetch, and the same bytes
// after a restart rebuilds the session from its recipe.
func TestNodePlaylistsKeepTheSubstitutionOptInAcrossARestart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request TranscodeStartRequest
	}{
		{name: "encoded transcode, synthetic VOD", request: TranscodeStartRequest{
			InputPath: "/media/movie.mkv", TargetCodecVideo: "h264", TargetCodecAudio: "aac",
		}},
		{name: "copy remux, keyframe playlist", request: TranscodeStartRequest{
			// A relayed source has no local revision, so the plan record
			// below is accepted without an indexed media file.
			InputPath:        "http://127.0.0.1:1/src/" + strings.Repeat("0", 32),
			SourceVideoCodec: "h264", TargetCodecVideo: "copy", TargetCodecAudio: "copy",
			CopyFMP4RecipeVersion: playback.CopyFMP4RecipeVersion, KeyframePlaylist: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sid = "substituting-session"
			const segments = 300
			server := newLoopingFFmpegServer(t)
			request := tc.request
			request.SessionID, request.SegmentDuration, request.TotalDuration = sid, 2, 2*segments
			request.HLSVariableSubstitution = true
			if request.KeyframePlaylist {
				record := map[string]any{"planned": true, "input_start": 0,
					"durations": slices.Repeat([]float64{2}, segments)}
				keys, first := make([]float64, segments), make([]int, segments)
				for i := range segments {
					keys[i], first[i] = float64(2*i), i
				}
				record["keyframes"], record["first_key"] = keys, first
				data, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				dir := server.sessionOutputDir(sid)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "keyframe-plan.json"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			manifest := func() string {
				t.Helper()
				req := requestWithToken(sid, "")
				req.URL.RawQuery = "token=" + strings.Repeat("a", 1000)
				rec := httptest.NewRecorder()
				server.handleManifest(rec, withNodeRouteParams(req, map[string]string{"session_id": sid}))
				if rec.Code != http.StatusOK {
					t.Fatalf("manifest = %d %s", rec.Code, rec.Body)
				}
				return rec.Body.String()
			}

			_, session := startRegisteredSession(t, server, request)
			if session.Opts().KeyframePlanned != request.KeyframePlaylist {
				t.Fatalf("keyframe planned = %v, want %v", session.Opts().KeyframePlanned, request.KeyframePlaylist)
			}
			fresh := manifest()

			// The API records the negotiated opt-in in the recipe itself.
			card := playback.NewRecipeCard(7, "profile-1", 42, "", session.Opts())
			card.HLSVariableSubstitution = true
			server.mu.Lock()
			server.forgetSessionLocked(sid)
			server.mu.Unlock()
			_ = session.CloseProcess()
			coreOf(server).resolve(sid, resolutionOf(card))
			rebuilt := manifest()
			server.mu.RLock()
			restarted := server.sessions[sid]
			server.mu.RUnlock()
			if restarted == nil || restarted == session {
				t.Fatal("the manifest request did not rebuild the session")
			}
			t.Cleanup(func() { _ = restarted.CloseProcess() })

			if !strings.Contains(fresh, "#EXT-X-DEFINE:") || strings.Count(fresh, "?{$silo_query}\n") != segments {
				t.Fatalf("fresh start repeats the query on its URIs despite the opt-in:\n%.300s", fresh)
			}
			if fresh != rebuilt {
				t.Fatalf("playlist changed across the restart:\nfresh: %.300s\nrebuilt: %.300s", fresh, rebuilt)
			}
		})
	}
}

// stubRecipeStore is a recipeStore for the jellycompat node-restart fetch path.
type stubRecipeStore struct {
	card            *playback.RecipeCard
	ok              bool
	hits            int
	deletes         []string
	revokedNodes    []string
	revokedNodeIDs  []int
	delErr          error
	revokeErr       error
	revokeErrs      map[string]error
	revokeNodeIDErr error
	getHit          chan struct{}
}

func (s *stubRecipeStore) Get(context.Context, string) (*playback.RecipeCard, bool) {
	s.hits++
	if s.getHit != nil {
		select {
		case s.getHit <- struct{}{}:
		default:
		}
	}
	return s.card, s.ok
}

func (s *stubRecipeStore) DeleteUnlessMoved(_ context.Context, sessionID string, executor playback.RecipeExecutor) (bool, error) {
	if s.card != nil && executor.NamesAnotherNode(*s.card) {
		return true, nil
	}
	s.deletes = append(s.deletes, sessionID)
	if s.delErr != nil {
		return false, s.delErr
	}
	s.card = nil
	s.ok = false
	return false, nil
}

func (s *stubRecipeStore) RevokeNode(_ context.Context, nodeURL string) error {
	s.revokedNodes = append(s.revokedNodes, nodeURL)
	if err := s.revokeErrs[nodeURL]; err != nil {
		return err
	}
	return s.revokeErr
}

func (s *stubRecipeStore) RevokeNodeID(_ context.Context, nodeID int) error {
	s.revokedNodeIDs = append(s.revokedNodeIDs, nodeID)
	return s.revokeNodeIDErr
}

// When the forwarded token is recipe-less (jellycompat), the node consults the
// recipe store. A miss or an incomplete recipe must yield a clean nil (404) with
// no ffmpeg spawn — these assert the resolve guards without needing ffmpeg.
func TestReconstructFromToken_JellycompatRecipeFetch(t *testing.T) {
	const sid = "compat-sess-1"
	recipeLessToken := func(t *testing.T) string {
		return signCard(t, playback.RecipeCard{
			SessionID:  sid,
			UserID:     7,
			PlayMethod: playback.PlayTranscode,
			InputPath:  "/media/movie.mkv",
		})
	}

	t.Run("store miss -> nil", func(t *testing.T) {
		s := newTestServer(t)
		store := &stubRecipeStore{ok: false}
		s.SetRecipeStore(store)
		if got, _ := s.reconstructFromToken(requestWithToken(sid, recipeLessToken(t)), sid, 5); got != nil {
			t.Fatalf("expected nil on store miss, got %v", got)
		}
		if store.hits != 1 {
			t.Fatalf("recipe store consulted %d times, want 1", store.hits)
		}
	})

	t.Run("incomplete fetched recipe -> nil", func(t *testing.T) {
		s := newTestServer(t)
		// Right session id but missing encode params: must not spawn.
		s.SetRecipeStore(&stubRecipeStore{ok: true, card: &playback.RecipeCard{SessionID: sid, PlayMethod: playback.PlayTranscode}})
		if got, _ := s.reconstructFromToken(requestWithToken(sid, recipeLessToken(t)), sid, 5); got != nil {
			t.Fatalf("expected nil for incomplete fetched recipe, got %v", got)
		}
	})

	t.Run("fetched recipe for wrong session -> nil", func(t *testing.T) {
		s := newTestServer(t)
		s.SetRecipeStore(&stubRecipeStore{ok: true, card: &playback.RecipeCard{
			SessionID: "other", PlayMethod: playback.PlayTranscode, SegmentDuration: 6, TargetCodecVideo: "h264",
		}})
		if got, _ := s.reconstructFromToken(requestWithToken(sid, recipeLessToken(t)), sid, 5); got != nil {
			t.Fatalf("expected nil for wrong-session recipe, got %v", got)
		}
	})
}

// nativeTransportCard is the shape central stores for a header-authenticated
// remote transcode: the recipe is keyed by the plan-scoped TRANSPORT id the node
// serves it under, which is not the playback session id.
func nativeTransportCard(sessionID, transportID string) *playback.RecipeCard {
	return &playback.RecipeCard{
		SessionID:            sessionID,
		TranscodeTransportID: transportID,
		PlayMethod:           playback.PlayTranscode,
		InputPath:            "/media/movie.mkv",
		TargetCodecVideo:     "h264",
		TargetCodecAudio:     "aac",
		SegmentDuration:      2,
	}
}

// A header-authenticated attempt publishes no stream token, so nothing forwards
// one to this node — the request that arrives after a node restart carries only
// the static bearer that already authorized it. The stored recipe is then the
// only reconstruct source, and it is keyed by the transport id in the URL, so
// the node must accept the native (TranscodeTransportID) card shape too.
func TestReconstructFromToken_TokenlessRebuildsFromTheStoredTransportRecipe(t *testing.T) {
	const sessionID = "sess-tokenless-1"
	const transportID = sessionID + "-plan1234-abcd1234"

	s := newLoopingFFmpegServer(t)
	store := &stubRecipeStore{ok: true, card: nativeTransportCard(sessionID, transportID)}
	s.SetRecipeStore(store)

	session, err := s.reconstructFromToken(requestWithToken(transportID, ""), transportID, 5)
	if err != nil {
		t.Fatalf("reconstructFromToken() error = %v", err)
	}
	if session == nil {
		t.Fatal("tokenless request did not reconstruct; a node restart would 404 this session until the client replans")
	}
	defer func() { _ = session.CloseProcess() }()
	if store.hits != 1 {
		t.Fatalf("recipe store consulted %d times, want 1", store.hits)
	}
	if got := session.Opts().SessionID; got != transportID {
		t.Fatalf("rebuilt session id = %q, want the transport id %q the node serves under", got, transportID)
	}
	if got := session.Opts().StartSegmentNumber; got != 5 {
		t.Fatalf("rebuilt start segment = %d, want the segment the client is fetching", got)
	}
}

func TestReconstructFromTokenKeepsSubtitleRenditionMetadata(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*playback.RecipeCard)
		hydrate bool
	}{
		{name: "matching record", change: func(c *playback.RecipeCard) { c.SubtitleRenditionTracks[0].Default = false }, hydrate: true},
		{name: "different source", change: func(c *playback.RecipeCard) { c.SubtitleRenditionSource.Size++ }},
		{name: "different track", change: func(c *playback.RecipeCard) { c.SubtitleRenditionTracks[0].TrackNumber++ }},
		{name: "different owner", change: func(c *playback.RecipeCard) { c.UserID++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sessionID = "sess-rendition-metadata"
			const transportID = sessionID + "-plan1234-abcd1234"
			s := newLoopingFFmpegServer(t)
			card := nativeTransportCard(sessionID, transportID)
			card.SubtitleRendition = true
			card.SubtitleRenditionSource = playback.SubtitleRenditionSource{Size: 100, ModTimeUnixNano: 10}
			card.SubtitleRenditionTracks = []playback.SubtitleRenditionTrack{{StreamIndex: 2, TrackNumber: 3, Codec: "subrip", Name: "English forced", Language: "en", Forced: true, Default: true}}
			stored := *card
			stored.SubtitleRenditionTracks = slices.Clone(card.SubtitleRenditionTracks)
			tc.change(&stored)
			s.SetRecipeStore(&stubRecipeStore{ok: true, card: &stored})
			session, err := s.reconstructFromToken(requestWithToken(transportID, signCard(t, *card)), transportID, 5)
			if err != nil || session == nil {
				t.Fatalf("reconstruct: %v, %v", session, err)
			}
			t.Cleanup(func() { _ = session.CloseProcess() })
			want := playback.RecipeCardFromClaims(new(card.ToClaims())).SubtitleRenditionTracks
			if tc.hydrate {
				want = card.SubtitleRenditionTracks
			}
			opts := session.Opts()
			if !slices.Equal(opts.SubtitleRenditionTracks, want) {
				t.Fatalf("reconstructed rendition metadata = %+v, want %+v", opts.SubtitleRenditionTracks, want)
			}
			if opts.SubtitleRenditionSource != card.SubtitleRenditionSource {
				t.Fatalf("reconstruction changed token source: %+v", opts.SubtitleRenditionSource)
			}
		})
	}
}

// Without a recipe to rebuild from, a tokenless request is still a genuine
// not-found: the node must never spawn ffmpeg on a guess.
func TestReconstructFromToken_TokenlessWithoutARecipeIsNotFound(t *testing.T) {
	const transportID = "sess-tokenless-2-plan1234-abcd1234"

	t.Run("no recipe store wired", func(t *testing.T) {
		s := newTestServer(t)
		if got, _ := s.reconstructFromToken(requestWithToken(transportID, ""), transportID, 5); got != nil {
			t.Fatalf("expected nil without a recipe store, got %v", got)
		}
	})

	t.Run("store miss", func(t *testing.T) {
		s := newTestServer(t)
		store := &stubRecipeStore{ok: false}
		s.SetRecipeStore(store)
		if got, _ := s.reconstructFromToken(requestWithToken(transportID, ""), transportID, 5); got != nil {
			t.Fatalf("expected nil on store miss, got %v", got)
		}
		if store.hits != 1 {
			t.Fatalf("recipe store consulted %d times, want 1", store.hits)
		}
	})

	t.Run("stored recipe for another transport", func(t *testing.T) {
		s := newTestServer(t)
		s.SetRecipeStore(&stubRecipeStore{ok: true, card: nativeTransportCard("sess-tokenless-2", "some-other-transport")})
		if got, _ := s.reconstructFromToken(requestWithToken(transportID, ""), transportID, 5); got != nil {
			t.Fatalf("expected nil for a recipe keyed to another transport, got %v", got)
		}
	})
}

// handleStop is a deliberate teardown, so it must drop the session's recipe to
// stop a buffered/retrying post-restart request from reconstructing a brand-new
// ffmpeg for an already-stopped session. A zero-value TranscodeSession needs no
// ffmpeg or media file to Close, so this asserts the wiring without a real spawn.
func TestHandleStop_DeletesRecipe(t *testing.T) {
	const sid = "stop-sess-1"
	s := newTestServer(t)
	s.tracker = nodesessions.NewTracker(nil, "node-url", "node-name", nodeTypeTranscode)
	store := &stubRecipeStore{}
	s.SetRecipeStore(store)

	s.sessions[sid] = &playback.TranscodeSession{}
	s.activeJobs.Store(1)

	rec := httptest.NewRecorder()
	s.handleStop(rec, stopRequest(sid))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("handleStop status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if len(store.deletes) != 1 || store.deletes[0] != sid {
		t.Fatalf("recipe deletes = %v, want [%q]", store.deletes, sid)
	}
	if _, ok := s.sessions[sid]; ok {
		t.Fatalf("session %q still registered after stop", sid)
	}
}

// A stop that stalls on a hung node can run after the API has moved the
// transport to another node and stored that node's card under the same
// transport id. The stop deletes this node's own card, never the successor's.
func TestHandleStop_KeepsRecipeMovedToAnotherNode(t *testing.T) {
	const sid = "stop-moved-1"
	for _, tc := range []struct {
		name       string
		nodeRowID  int
		card       playback.RecipeCard
		wantDelete bool
	}{
		{"own card", 1, playback.RecipeCard{TranscodeNodeURL: "http://old:9000", RoutingExecutionNodeID: 1}, true},
		{"moved to another node", 1, playback.RecipeCard{TranscodeNodeURL: "http://new:9000", RoutingExecutionNodeID: 2}, false},
		// Without a row id on the card a move cannot be told from a URL edit,
		// so the stop deletes it as before.
		{"card without a row id", 1, playback.RecipeCard{TranscodeNodeURL: "http://new:9000"}, true},
		// A node deleted and added again gets a new row; the cards it issued
		// before still name its URL.
		{"node re-added under a new row", 3, playback.RecipeCard{TranscodeNodeURL: "http://old:9000", RoutingExecutionNodeID: 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			s.tracker = nodesessions.NewTracker(nil, "node-url", "node-name", nodeTypeTranscode)
			s.nodeRowID = func() (int, bool) { return tc.nodeRowID, true }
			s.registeredNodeURL = func() (string, bool) { return "http://old:9000", true }
			card := tc.card
			store := &stubRecipeStore{card: &card, ok: true}
			s.SetRecipeStore(store)
			s.sessions[sid] = &playback.TranscodeSession{}
			s.activeJobs.Store(1)

			r := httptest.NewRequest(http.MethodDelete, "/transcode/"+sid, nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("session_id", sid)
			r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
			rec := httptest.NewRecorder()
			s.handleStop(rec, r)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("handleStop status = %d, want %d", rec.Code, http.StatusNoContent)
			}
			if deleted := len(store.deletes) == 1; deleted != tc.wantDelete {
				t.Fatalf("recipe deletes = %v, want delete %v", store.deletes, tc.wantDelete)
			}
		})
	}
}

// The node's registration can change while a job runs. A stop judges the
// stored card against the identity the job was registered under, so a node
// re-created under a new row and URL still deletes its own card, and one whose
// registration is no longer resolved still keeps the card of the node the
// transport moved to.
func TestHandleStop_JudgesRecipeByTheIdentityTheJobStartedUnder(t *testing.T) {
	const sid = "stop-started-as-1"
	startedAs := playback.RecipeExecutor{NodeID: 1, NodeURL: "http://old:9000"}
	for _, tc := range []struct {
		name       string
		currentID  int
		currentURL string
		card       playback.RecipeCard
		wantDelete bool
	}{
		{"re-created under a new row and URL", 5, "http://alias:9000", playback.RecipeCard{TranscodeNodeURL: "http://old:9000", RoutingExecutionNodeID: 1}, true},
		{"registration unresolved since, card moved", 0, "", playback.RecipeCard{TranscodeNodeURL: "http://new:9000", RoutingExecutionNodeID: 2}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			s.tracker = nodesessions.NewTracker(nil, "node-url", "node-name", nodeTypeTranscode)
			s.nodeRowID = func() (int, bool) { return tc.currentID, tc.currentID > 0 }
			s.registeredNodeURL = func() (string, bool) { return tc.currentURL, tc.currentURL != "" }
			card := tc.card
			store := &stubRecipeStore{card: &card, ok: true}
			s.SetRecipeStore(store)
			s.sessions[sid] = &playback.TranscodeSession{}
			s.noteStartedAsLocked(sid, startedAs)
			s.activeJobs.Store(1)

			r := httptest.NewRequest(http.MethodDelete, "/transcode/"+sid, nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("session_id", sid)
			r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
			rec := httptest.NewRecorder()
			s.handleStop(rec, r)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("handleStop status = %d, want %d", rec.Code, http.StatusNoContent)
			}
			if deleted := len(store.deletes) == 1; deleted != tc.wantDelete {
				t.Fatalf("recipe deletes = %v, want delete %v", store.deletes, tc.wantDelete)
			}
			if _, recorded := s.startedAs[sid]; recorded {
				t.Fatal("the stop left the job's start identity behind")
			}
		})
	}
}

// A hung node that resumes keeps the transport it lost in its session map
// when the API's late stop is refused. A force reload of that node tears the
// job down but leaves the card of the node the transport moved to.
func TestForceReloadTeardownKeepsRecipeMovedToAnotherNode(t *testing.T) {
	const sid = "reload-moved-1"
	for _, tc := range []struct {
		name       string
		card       playback.RecipeCard
		wantDelete bool
	}{
		{"own card", playback.RecipeCard{TranscodeNodeURL: "http://old:9000", RoutingExecutionNodeID: 1}, true},
		{"moved to another node", playback.RecipeCard{TranscodeNodeURL: "http://new:9000", RoutingExecutionNodeID: 2}, false},
		// The node's URL was edited since it started this transport.
		{"own URL-only card under an edited URL", playback.RecipeCard{TranscodeNodeURL: "http://before-edit:9000"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			s.tracker = nodesessions.NewTracker(nil, "node-url", "node-name", nodeTypeTranscode)
			s.nodeRowID = func() (int, bool) { return 1, true }
			s.registeredNodeURL = func() (string, bool) { return "http://old:9000", true }
			card := tc.card
			store := &stubRecipeStore{card: &card, ok: true}
			s.SetRecipeStore(store)
			s.sessions[sid] = &playback.TranscodeSession{}
			s.activeJobs.Store(1)

			if err := s.teardownForForceReload(t.Context(), "http://old:9000", 1); err != nil {
				t.Fatalf("teardown: %v", err)
			}
			if _, running := s.sessions[sid]; running {
				t.Fatal("force reload left the job running")
			}
			if deleted := len(store.deletes) == 1; deleted != tc.wantDelete {
				t.Fatalf("recipe deletes = %v, want delete %v", store.deletes, tc.wantDelete)
			}
		})
	}
}

// Regression for #2265: a stop kills the job, and a segment request for the
// same transport that was already in flight reaches the node right after. The
// node must answer it 410 rather than rebuild the job from the request's
// stream token, which would encode for nobody until the idle reaper. A node
// that lost the job some other way (a restart) must still rebuild it.
func TestHandleStop_LateSegmentDoesNotRebuildStoppedTranscode(t *testing.T) {
	const sessionID = "sess-late-segment"
	const transportID = sessionID + "-plan1234-abcd1234"

	ffmpegPath := filepath.Join(t.TempDir(), "looping-ffmpeg.sh")
	if err := os.WriteFile(ffmpegPath, []byte("#!/bin/sh\nwhile :; do sleep 0.1; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	newNode := func() *Server {
		s := newTestServer(t)
		s.tracker = nodesessions.NewTracker(nil, "http://node", "node", nodeTypeTranscode)
		s.watcher.Config().Playback.FFmpegPath = ffmpegPath
		return s
	}
	token := signCard(t, *nativeTransportCard(sessionID, transportID))
	segmentRequest := func() *http.Request {
		const name = "seg_00005.ts"
		r := httptest.NewRequest(http.MethodGet, "/transcode/"+transportID+"/segment/"+name, nil)
		r.Header.Set("X-Silo-Stream-Token", token)
		return withNodeRouteParams(r, map[string]string{"session_id": transportID, "name": name})
	}
	registered := func(s *Server) *playback.TranscodeSession {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.sessions[transportID]
	}

	s := newNode()
	running, err := s.reconstructFromToken(requestWithToken(transportID, token), transportID, 5)
	if err != nil || running == nil {
		t.Fatalf("set up running job: session = %v, err = %v", running, err)
	}

	stop := withNodeRouteParams(httptest.NewRequest(http.MethodDelete, "/transcode/"+transportID, nil), map[string]string{"session_id": transportID})
	stopRec := httptest.NewRecorder()
	s.handleStop(stopRec, stop)
	if stopRec.Code != http.StatusNoContent {
		t.Fatalf("stop status = %d, want %d", stopRec.Code, http.StatusNoContent)
	}

	late := httptest.NewRecorder()
	s.handleSegment(late, segmentRequest())
	if late.Code != http.StatusGone {
		t.Fatalf("late segment status = %d, want %d (body %q)", late.Code, http.StatusGone, late.Body.String())
	}
	if got := registered(s); got != nil {
		_ = got.CloseProcess()
		t.Fatal("late segment rebuilt the stopped transcode")
	}

	// A request that found no job while the stop held the lifecycle lock reaches
	// spawnReconstruct past the early check; the fence must hold there too.
	if got, err := s.spawnReconstruct(segmentRequest(), transportID, 5, *nativeTransportCard(sessionID, transportID)); got != nil || !errors.Is(err, errTranscodeStopped) {
		if got != nil {
			_ = got.CloseProcess()
		}
		t.Fatalf("spawnReconstruct after stop = (%v, %v), want (nil, errTranscodeStopped)", got, err)
	}

	// A replacement process has no record of the stop and still recovers the
	// client's session from its token.
	restarted := newNode()
	rebuilt, err := restarted.reconstructFromToken(segmentRequest(), transportID, 5)
	if err != nil || rebuilt == nil {
		t.Fatalf("restarted node did not rebuild the session: session = %v, err = %v", rebuilt, err)
	}

	// A release moves the transport to another node under the same id. A
	// replica whose copy still names this node must still be able to rebuild it.
	release := withNodeRouteParams(httptest.NewRequest(http.MethodDelete, "/transcode/"+transportID+"?fence=0", nil), map[string]string{"session_id": transportID})
	releaseRec := httptest.NewRecorder()
	restarted.handleStop(releaseRec, release)
	if releaseRec.Code != http.StatusNoContent {
		t.Fatalf("release status = %d, want %d", releaseRec.Code, http.StatusNoContent)
	}
	rebuilt, err = restarted.reconstructFromToken(segmentRequest(), transportID, 5)
	if err != nil || rebuilt == nil {
		t.Fatalf("released transport was not rebuilt: session = %v, err = %v", rebuilt, err)
	}
	_ = rebuilt.CloseProcess()
}

func TestSpawnReconstructRejectsSessionIDOutsideTranscodeRoot(t *testing.T) {
	server := newTestServer(t)
	logPath := filepath.Join(t.TempDir(), "invocations.log")
	useFakeFFmpeg(t, server, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+logPath+"\nexit 1\n")

	const sessionID = ".."
	card := *nativeTransportCard(sessionID, sessionID)
	session, err := server.spawnReconstruct(httptest.NewRequest(http.MethodGet, "/", nil), sessionID, -1, card)
	if session != nil {
		_ = session.Close()
		t.Fatal("reconstruct registered a session outside the transcode root")
	}
	if err != nil {
		t.Fatalf("spawnReconstruct err = %v, want nil", err)
	}
	if _, statErr := os.Stat(logPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ffmpeg ran for a rejected session id (stat err %v)", statErr)
	}
}

// A rebuild reuses the lost session's output directory, which still holds the
// manifest and segments the previous process wrote. A hardware start that
// dies at startup must not be taken as ready from those: it gets the software
// retry, and when that fails too nothing is registered (#4099).
func TestSpawnReconstructIgnoresThePreviousProcessManifest(t *testing.T) {
	server := newTestServer(t)
	logPath := filepath.Join(t.TempDir(), "invocations.log")
	useFakeFFmpeg(t, server, "#!/bin/sh\n"+
		"printf '%s\\n' \"$*\" >> "+logPath+"\n"+
		"case \"$*\" in\n"+
		"  *-hwaccels*) echo videotoolbox; exit 0 ;;\n"+
		"  *-encoders*) echo ' V..... h264_videotoolbox x'; exit 0 ;;\n"+
		"  *videotoolbox*'-f null'*) exit 0 ;;\n"+
		"  *) exit 1 ;;\n"+
		"esac\n")
	server.watcher.Config().Playback.HWAccel = tonemap.BackendVideoToolbox

	const sessionID = "reconstruct-old-manifest"
	outputDir := server.sessionOutputDir(sessionID)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var manifest strings.Builder
	manifest.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n")
	for i := range 6 {
		name := "segment" + strconv.Itoa(i) + ".ts"
		manifest.WriteString("#EXTINF:2.000000,\n" + name + "\n")
		if err := os.WriteFile(filepath.Join(outputDir, name), []byte("old segment"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outputDir, "stream.m3u8"), []byte(manifest.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	card := playback.NewRecipeCard(7, "profile-1", 42, "", playback.TranscodeOpts{
		SessionID: sessionID, InputPath: "/media/movie.mkv",
		TargetCodecVideo: "h264", TargetCodecAudio: "aac", TargetResolution: "720p", TargetBitrateKbps: 2000,
		SegmentDuration: 2,
	})
	session, err := server.spawnReconstruct(httptest.NewRequest(http.MethodGet, "/", nil), sessionID, -1, resolutionOf(card))
	if session != nil {
		// Its process already exited; report it rather than close it.
		t.Fatal("a rebuild whose processes both died returned a session, ready from the previous manifest")
	}
	if err == nil {
		t.Fatal("gpu_only reconstruct returned no error")
	}
	server.mu.RLock()
	_, registered := server.sessions[sessionID]
	server.mu.RUnlock()
	if registered {
		t.Fatal("dead gpu_only reconstruct was registered")
	}
	logData, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := strings.Count(string(logData), "-f hls"); got != 1 {
		t.Fatalf("real transcode attempts = %d, want only the hardware attempt under gpu_only:\n%s", got, logData)
	}
	if strings.Contains(string(logData), "libx264") {
		t.Fatalf("gpu_only reconstruction attempted the software retry:\n%s", logData)
	}
}

// A fresh /transcode/start must resolve this node's configured hw_device list
// through the shared GPU pool — the same path reconstruction uses — rather
// than bypassing it with an empty device.
func TestHandleStartUsesConfiguredHWDeviceList(t *testing.T) {
	server := newLoopingFFmpegServer(t)
	// Neither device exists, so resolution deterministically lands on the
	// first entry; the point is that the configured list reaches the session.
	server.watcher.Config().Playback.HWDevice = "/dev/dri/renderD888,/dev/dri/renderD889"

	_, session := startRegisteredSession(t, server, TranscodeStartRequest{
		SessionID: "hwdevice-start-1", InputPath: "/media/movie.mkv",
		TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2, HWAccel: "vaapi",
	})
	if got := session.Opts().HWDevice; got != "/dev/dri/renderD888" {
		t.Fatalf("session HWDevice = %q, want one concrete device from the configured list", got)
	}
}

func TestHandleStartAndReconstructArmRequestedThrottle(t *testing.T) {
	for _, test := range []struct {
		name        string
		reconstruct bool
	}{
		{name: "fresh start"},
		{name: "reconstruct", reconstruct: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newLoopingFFmpegServer(t)
			started := make(chan int, 1)
			server.startThrottler = func(_ *playback.TranscodeSession, seconds int) { started <- seconds }

			if test.reconstruct {
				card := nativeTransportCard("session-1", "transport-1")
				card.ThrottleSeconds = 180
				session, err := server.spawnReconstruct(httptest.NewRequest(http.MethodGet, "/", nil), "transport-1", -1, *card)
				if err != nil {
					t.Fatalf("spawnReconstruct: %v", err)
				}
				if session == nil {
					t.Fatal("session was not registered")
				}
				t.Cleanup(func() { _ = session.CloseProcess() })
			} else {
				startRegisteredSession(t, server, TranscodeStartRequest{
					SessionID: "session-1", InputPath: "/media/movie.mkv", TargetCodecVideo: "h264",
					TargetCodecAudio: "aac", SegmentDuration: 2, ThrottleSeconds: 180,
				})
			}
			select {
			case got := <-started:
				if got != 180 {
					t.Fatalf("throttle seconds = %d, want 180", got)
				}
			case <-time.After(time.Second):
				t.Fatal("node did not arm the requested throttle")
			}
		})
	}
}

func TestShutdownDrainsSessionsAndRejectsNewStarts(t *testing.T) {
	server := newTestServer(t)
	for _, id := range []string{"one", "two"} {
		dir := server.sessionOutputDir(id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		server.sessions[id] = playback.NewTranscodeSessionForTest(dir)
		server.activeJobs.Add(1)
	}

	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if got := server.activeJobs.Load(); got != 0 {
		t.Fatalf("active jobs = %d, want 0", got)
	}
	server.mu.RLock()
	remaining := len(server.sessions)
	server.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("remaining sessions = %d, want 0", remaining)
	}
	for _, id := range []string{"one", "two"} {
		if _, err := os.Stat(server.sessionOutputDir(id)); !os.IsNotExist(err) {
			t.Fatalf("session directory %q still exists (err=%v)", id, err)
		}
	}

	rr := postStartRequest(t, server, TranscodeStartRequest{SessionID: "late", InputPath: "/media/movie.mkv", TargetCodecVideo: "h264", SegmentDuration: 2})
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("late start status = %d, want %d", rr.Code, http.StatusServiceUnavailable)
	}
}

// A source the core withdraws ends the session reading it: the process stops
// and nothing is served from it again.
func TestWithdrawnSourceEndsItsSession(t *testing.T) {
	const transportID = "withdrawn-transport"
	server := newTestServer(t)
	useFakeFFmpeg(t, server, "#!/bin/sh\nwhile :; do sleep 0.1; done\n")
	coreOf(server).resolve(transportID, resolutionOf(*nativeTransportCard("viewer", transportID)))
	session, err := server.reconstructLost(requestWithToken(transportID, "relay-token"), transportID, 5)
	if err != nil || session == nil {
		t.Fatalf("set up running job: session = %v, err = %v", session, err)
	}
	t.Cleanup(func() { _ = session.CloseProcess() })
	opened := sourcesOf(server).opened
	if len(opened) != 1 {
		t.Fatalf("sources opened = %d, want 1", len(opened))
	}

	opened[0].cancel(&nodesource.StatusError{Op: "renew", Status: http.StatusGone})

	select {
	case <-session.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the process still runs after the core withdrew its source")
	}
	if server.hostsSession(transportID) {
		t.Fatal("the node still serves a session whose source was withdrawn")
	}
}
