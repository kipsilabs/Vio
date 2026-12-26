package jellycompat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/clientip"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/mediaprobe"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// withCompatSession attaches a compat session carrying tok to req, so the
// ActiveEncodings ownership guard (CompatToken == session.Token) is satisfied.
func withCompatSession(req *http.Request, tok string) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{Token: tok}))
}

func writeMatchingToneMapFFprobe(t *testing.T, ffmpegPath string, track models.VideoTrack) {
	t.Helper()
	stream := map[string]any{
		"index":               0,
		"codec_name":          track.Codec,
		"codec_type":          "video",
		"profile":             track.Profile,
		"level":               track.Level,
		"width":               track.Width,
		"height":              track.Height,
		"avg_frame_rate":      track.FrameRate,
		"pix_fmt":             track.PixelFormat,
		"bits_per_raw_sample": track.BitDepth,
		"color_range":         track.ColorRange,
		"color_primaries":     track.ColorPrimaries,
		"color_transfer":      track.ColorTransfer,
		"color_space":         track.ColorSpace,
	}
	if track.DVConfigPresent {
		sideData := map[string]any{
			"side_data_type":   "DOVI configuration record",
			"dv_profile":       track.DVProfile,
			"dv_level":         track.DVLevel,
			"bl_present_flag":  boolInt(track.DVBLPresent),
			"rpu_present_flag": boolInt(track.DVRPUPresent),
			"el_present_flag":  boolInt(track.DVELPresent),
		}
		if track.DVBLCompatIDPresent {
			sideData["dv_bl_signal_compatibility_id"] = track.DVBLCompatID
		}
		stream["side_data_list"] = []any{sideData}
	}
	output, err := json.Marshal(map[string]any{"streams": []any{stream}})
	if err != nil {
		t.Fatal(err)
	}
	probePath := mediaprobe.FFprobePathFromFFmpeg(ffmpegPath)
	script := "#!/bin/sh\ncase \"$*\" in *format=format_name*) echo matroska,webm; exit 0;; esac\n" +
		"printf '%s' '" + strings.ReplaceAll(string(output), "'", "'\\''") + "'\n"
	if err := os.WriteFile(probePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func writeCompatAudioRecipeFFmpeg(t *testing.T, supportsV2 bool, output string) (ffmpegPath, probeMarker, executionMarker string) {
	t.Helper()
	dir := t.TempDir()
	ffmpegPath = filepath.Join(dir, "ffmpeg")
	probeMarker = filepath.Join(dir, "audio-v2-probed")
	executionMarker = filepath.Join(dir, "media-executed")
	smokeResult := "exit 1"
	if supportsV2 {
		smokeResult = "exit 0"
	}
	execute := "exec sleep 30"
	if output != "" {
		execute = fmt.Sprintf("printf '%%s' %q", output)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$2" in
  -bsfs) exit 0;;
  -encoders) printf ' A....D aac AAC\n'; exit 0;;
esac
case " $* " in
  *" -f lavfi "*) touch %q; %s;;
esac
touch %q
%s
`, probeMarker, smokeResult, executionMarker, execute)
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write audio recipe FFmpeg: %v", err)
	}
	return ffmpegPath, probeMarker, executionMarker
}

func TestEnsureTranscodeSessionDoesNotHoldLifecycleLockWhileWaitingForManifest(t *testing.T) {
	dir := t.TempDir()
	mediaPath := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(mediaPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(mediaPath)
	if err != nil {
		t.Fatal(err)
	}
	startedMarker := filepath.Join(dir, "ffmpeg-started")
	ffmpegPath := filepath.Join(dir, "ffmpeg")
	ffmpegScript := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  case \"$arg\" in\n" +
		"    -filters) printf ' .S. zscale V->V\\n .S. tonemapx V->V\\n .S. sidedata V->V\\n'; exit 0;;\n" +
		"    -encoders) printf 'libx264\\n'; exit 0;;\n" +
		"  esac\n" +
		"done\n" +
		"eval \"last=\\\"\\${$#}\\\"\"\n" +
		"if [ \"$last\" = '-' ]; then exit 0; fi\n" +
		"touch " + startedMarker + "\n" +
		compatTestFFmpegProgress +
		"exec sleep 30\n"
	if err := os.WriteFile(ffmpegPath, []byte(ffmpegScript), 0o755); err != nil {
		t.Fatal(err)
	}

	modifiedAt := info.ModTime()
	probeUpdatedAt := time.Now().UTC()
	file := &models.MediaFile{
		ID: 42, FilePath: mediaPath, FileSize: info.Size(), FileModifiedAt: &modifiedAt, FileHash: "hash", ProbeUpdatedAt: &probeUpdatedAt, HDR: true,
		VideoTracks: []models.VideoTrack{{
			Codec: "hevc", Profile: "Main 10", Width: 1920, Height: 1080, BitDepth: 10, PixelFormat: "yuv420p10le",
			VideoRange: "HDR10", ColorRange: "tv", ColorPrimaries: "bt2020", ColorTransfer: "smpte2084", ColorSpace: "bt2020nc",
		}},
	}
	writeMatchingToneMapFFprobe(t, ffmpegPath, file.VideoTracks[0])
	version := testCompatVersion()
	source := testCompatSource(NewResourceIDCodec(), version)
	playbackStore := NewPlaybackSessionStore(time.Hour, nil)
	playbackStore.Put(PlaybackSession{ID: "play-1", UpstreamSessionID: "upstream-1", UpstreamPlayMethod: "transcode", MediaSources: []PlaybackMediaSource{source}})
	handler := &PlaybackHandler{
		playbackStore: playbackStore,
		sessionMgr: &testCompatSessionManager{sessions: map[string]*playback.Session{
			"upstream-1": {ID: "upstream-1", UserID: 7, ProfileID: "profile-1", MediaFileID: file.ID, PlayMethod: playback.PlayTranscode},
		}},
		fileResolver: testCompatFileResolver{file: file},
		SettingsRepo: stubSettingsReader{values: map[string]string{config.PlaybackTranscodeSoftwareToneMapSettingKey: "true"}},
		TranscodeDir: dir,
		FFmpegPath:   ffmpegPath,
		HWAccel:      playback.HWAccelNone,
		tm:           playback.NewTranscodeManager(),
	}

	type ensureResult struct {
		session *playback.TranscodeSession
		err     error
	}
	firstResult := make(chan ensureResult, 1)
	go func() {
		session, ensureErr := handler.ensureTranscodeSession(context.Background(), "play-1", "upstream-1", source)
		firstResult <- ensureResult{session: session, err: ensureErr}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, statErr := os.Stat(startedMarker); statErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake FFmpeg did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	secondResult := make(chan ensureResult, 1)
	go func() {
		session, ensureErr := handler.ensureTranscodeSession(context.Background(), "play-1", "upstream-1", source)
		secondResult <- ensureResult{session: session, err: ensureErr}
	}()
	var second ensureResult
	select {
	case second = <-secondResult:
	case <-time.After(time.Second):
		writeCompatStartupManifest(t, filepath.Join(dir, "upstream-1"))
		first := <-firstResult
		<-secondResult
		if first.session != nil {
			handler.tm.CloseTranscodeSession("upstream-1", "")
		}
		t.Fatal("concurrent manifest request blocked behind the lifecycle lock")
	}
	if second.err != nil || second.session == nil {
		t.Fatalf("concurrent ensure result = session %p, error %v", second.session, second.err)
	}

	writeCompatStartupManifest(t, filepath.Join(dir, "upstream-1"))
	first := <-firstResult
	if first.err != nil || first.session == nil {
		t.Fatalf("initial ensure result = session %p, error %v", first.session, first.err)
	}
	if first.session != second.session {
		t.Fatalf("concurrent ensure returned a different transcode session: first=%p second=%p", first.session, second.session)
	}
	handler.tm.CloseTranscodeSession("upstream-1", "")
}

func writeCompatStartupManifest(t *testing.T, outputDir string) {
	t.Helper()
	for _, name := range []string{"seg_00000.m4s", "seg_00001.m4s", "seg_00002.m4s"} {
		if err := os.WriteFile(filepath.Join(outputDir, name), []byte("segment"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n" +
		"#EXTINF:2,\nseg_00000.m4s\n#EXTINF:2,\nseg_00001.m4s\n#EXTINF:2,\nseg_00002.m4s\n"
	if err := os.WriteFile(filepath.Join(outputDir, "stream.m3u8"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGenerateCompatCopyVideoMasterManifestMatchesJellyfinForProfile5(t *testing.T) {
	source := PlaybackMediaSource{
		ID: "source-1",
		Version: catalog.FileVersion{
			Bitrate: 18_000,
			VideoTracks: []models.VideoTrack{{
				Codec: "hevc", Profile: "Main 10", Level: 153,
				DVProfile: 5, DVLevel: 6, VideoRangeType: compatRangeDOVI,
			}},
			AudioTracks: []models.AudioTrack{{Codec: compatTargetAudioCodec, Default: true}},
		},
		HLSRemux: true,
	}

	got := string(generateCompatCopyVideoMasterManifest(source, "item-1", "play-1", ""))
	if !strings.Contains(got, `CODECS="hvc1.2.4.L153.B0,mp4a.40.2"`) {
		t.Fatalf("Profile 5 master is missing Jellyfin's base codec declaration:\n%s", got)
	}
	if strings.Contains(got, "SUPPLEMENTAL-CODECS") {
		t.Fatalf("Profile 5 master must match Jellyfin 10.11 and omit a compatible-base-layer supplemental codec:\n%s", got)
	}
}

func TestRewriteManifest_PreservesPlaybackAndMediaSourceIDs(t *testing.T) {
	manifest := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-MAP:URI=\"init.mp4\"",
		"#EXTINF:2.000000,",
		"seg_00000.m4s",
		"#EXTINF:2.000000,",
		"stream.m3u8",
		"",
	}, "\n")

	got := string(rewriteManifest([]byte(manifest), "item-1", "play-1", "source-1", ""))

	if !strings.Contains(got, "#EXT-X-MAP:URI=\"/Videos/item-1/hls/play-1/init.mp4?MediaSourceId=source-1&PlaySessionId=play-1\"") {
		t.Fatalf("expected init segment to include media and playback session ids, got:\n%s", got)
	}
	if !strings.Contains(got, "/Videos/item-1/hls/play-1/seg_00000.m4s?MediaSourceId=source-1&PlaySessionId=play-1") {
		t.Fatalf("expected media segment to include media and playback session ids, got:\n%s", got)
	}
	if !strings.Contains(got, "/Videos/item-1/hls/play-1/stream.m3u8?MediaSourceId=source-1&PlaySessionId=play-1") {
		t.Fatalf("expected nested manifest to include media and playback session ids, got:\n%s", got)
	}

	audioV2 := string(rewriteManifest([]byte(manifest), "item-1", "play-1", "source-1", compatAudioV2PathSegment))
	for _, want := range []string{
		`#EXT-X-MAP:URI="/Videos/item-1/audio-v2/hls/play-1/init.mp4?MediaSourceId=source-1&PlaySessionId=play-1"`,
		"/Videos/item-1/audio-v2/hls/play-1/seg_00000.m4s?MediaSourceId=source-1&PlaySessionId=play-1",
		"/Videos/item-1/audio-v2/hls/play-1/stream.m3u8?MediaSourceId=source-1&PlaySessionId=play-1",
	} {
		if !strings.Contains(audioV2, want) {
			t.Fatalf("v2 manifest missing %q:\n%s", want, audioV2)
		}
	}
}

// newActiveEncodingsHandler builds a PlaybackHandler literal directly (not
// NewPlaybackHandler, which touches the filesystem) with a transcode manager
// wired — teardown calls tm.CloseTranscodeSession and would nil-panic otherwise.
func newActiveEncodingsHandler(mgr *testCompatSessionManager) (*PlaybackHandler, *PlaybackSessionStore) {
	store := NewPlaybackSessionStore(time.Hour, nil)
	h := &PlaybackHandler{
		playbackStore: store,
		sessionMgr:    mgr,
		tm:            playback.NewTranscodeManager(),
	}
	return h, store
}

// TestHandleDeleteActiveEncodings_StopsTranscodeAndDeletesSession verifies the
// happy path: the upstream session is stopped and the compat play session is
// removed from the store, returning 204.
func TestHandleDeleteActiveEncodings_StopsTranscodeAndDeletesSession(t *testing.T) {
	mgr := &testCompatSessionManager{sessions: map[string]*playback.Session{"upstream-1": {ID: "upstream-1"}}}
	h, store := newActiveEncodingsHandler(mgr)
	recipeStore := &stubRecipeNodeStore{cards: map[string]playback.RecipeCard{
		"upstream-1": {SessionID: "upstream-1"},
	}}
	h.RecipeNodeStore = recipeStore
	store.Put(PlaybackSession{ID: "ps-1", UpstreamSessionID: "upstream-1", CompatToken: "tok"})

	req := withCompatSession(httptest.NewRequest("DELETE", "/Videos/ActiveEncodings?DeviceId=dev1&playSessionId=ps-1", nil), "tok")
	rec := httptest.NewRecorder()
	h.HandleDeleteActiveEncodings(rec, req)

	if rec.Code != 204 {
		t.Fatalf("status = %d, body = %s; want 204", rec.Code, rec.Body.String())
	}
	if _, ok := store.Get("ps-1"); ok {
		t.Fatal("play session should be deleted")
	}
	if _, ok := recipeStore.Get("upstream-1"); ok {
		t.Fatal("node recipe should be deleted on deliberate teardown")
	}
	if len(mgr.stopCalls) != 1 || mgr.stopCalls[0] != "upstream-1" {
		t.Fatalf("expected StopSession(upstream-1); got %v", mgr.stopCalls)
	}
}

// TestHandleDeleteActiveEncodings_ForeignPlaySessionNotTornDown proves the
// ownership guard: a caller whose token differs from the play session's
// CompatToken gets a uniform 204 no-op and does NOT tear down the foreign
// session (no cross-session IDOR teardown).
func TestHandleDeleteActiveEncodings_ForeignPlaySessionNotTornDown(t *testing.T) {
	mgr := &testCompatSessionManager{sessions: map[string]*playback.Session{"upstream-1": {ID: "upstream-1"}}}
	h, store := newActiveEncodingsHandler(mgr)
	store.Put(PlaybackSession{ID: "ps-1", UpstreamSessionID: "upstream-1", CompatToken: "owner"})

	req := withCompatSession(httptest.NewRequest("DELETE", "/Videos/ActiveEncodings?PlaySessionId=ps-1", nil), "attacker")
	rec := httptest.NewRecorder()
	h.HandleDeleteActiveEncodings(rec, req)

	if rec.Code != 204 {
		t.Fatalf("status = %d, body = %s; want 204", rec.Code, rec.Body.String())
	}
	if _, ok := store.Get("ps-1"); !ok {
		t.Fatal("foreign play session must not be torn down")
	}
	if len(mgr.stopCalls) != 0 {
		t.Fatalf("expected no StopSession calls; got %v", mgr.stopCalls)
	}
}

// Progressive stream, subtitle and attachment requests resolve their play
// session by PlaySessionId or by route. When the store cannot be read and
// holds no cached copy, they answer the retryable 503, not a 404 that ends
// direct play or drops subtitles (#4067). An absent play session, or one owned
// by another token, still answers 404, and a Static=true request does not
// create a session in its place while the store is down.
func TestRouteRequestsAnswer503WhenPlaySessionStoreUnavailable(t *testing.T) {
	cold := NewDurableCompatPlaybackStore(newUnreachableCompatPool(t), time.Hour, nil)
	other := NewPlaybackSessionStore(time.Hour, nil)
	other.Put(PlaybackSession{ID: "ps-abc", CompatToken: "someone-else", RouteItemID: "itm", UpstreamSessionID: "up"})

	routes := []struct {
		name   string
		path   string
		params map[string]string
		serve  func(*PlaybackHandler, http.ResponseWriter, *http.Request)
	}{
		{"stream by play session", "/Videos/itm/stream?PlaySessionId=ps-abc", map[string]string{"id": "itm"}, (*PlaybackHandler).HandleVideoStream},
		{"stream by route", "/Videos/itm/stream", map[string]string{"id": "itm"}, (*PlaybackHandler).HandleVideoStream},
		{"static stream by play session", "/Videos/itm/stream?Static=true&PlaySessionId=ps-abc", map[string]string{"id": "itm"}, (*PlaybackHandler).HandleVideoStream},
		{"static stream without a play session", "/Videos/itm/stream?Static=true", map[string]string{"id": "itm"}, (*PlaybackHandler).HandleVideoStream},
		{"subtitle", "/Videos/itm/src/Subtitles/0/Stream.srt?PlaySessionId=ps-abc",
			map[string]string{"routeItemId": "itm", "routeMediaSourceId": "src", "index": "0", "format": "srt"}, (*PlaybackHandler).HandleSubtitleStream},
		{"attachment", "/Videos/itm/src/Attachments/0",
			map[string]string{"routeItemId": "itm", "routeMediaSourceId": "src", "index": "0"}, (*PlaybackHandler).HandleAttachment},
	}
	upstream, err := manager.GetSession(playSession.UpstreamSessionID)
	if err != nil || upstream.StreamLocation != "remote" || upstream.ClientIP != "192.168.1.8" {
		t.Fatalf("upstream policy location = %v, err = %v", upstream, err)
	}
	card := h.upstreamRecipeCard(playSession, &Session{StreamAppUserID: 7, ProfileID: "profile"}, source, "direct")
	if card.StreamLocation != "remote" {
		t.Fatalf("reconstruction location = %q", card.StreamLocation)
	}
}

func TestGenerateCompatCopyVideoMasterManifestJellyfin12DolbyVisionVariant(t *testing.T) {
	source := PlaybackMediaSource{
		ID: "source-1",
		Version: catalog.FileVersion{
			Bitrate: 18_000,
			VideoTracks: []models.VideoTrack{{
				Codec: "hevc", Profile: "Main 10", Level: 153, Width: 3840, Height: 2160,
				DVProfile: 5, DVLevel: 6, VideoRangeType: compatRangeDOVI,
			}},
			AudioTracks: []models.AudioTrack{{Codec: "eac3", Default: true}},
		},
		HLSRemux:    true,
		DOVIVariant: true,
	}

	got := string(generateCompatCopyVideoMasterManifest(source, "item-1", "play-1", ""))
	variants := strings.Split(strings.TrimSpace(got), "#EXT-X-STREAM-INF:")
	if len(variants) != 3 {
		t.Fatalf("want a Dolby Vision variant plus the hvc1 fallback:\n%s", got)
	}
	if !strings.Contains(variants[1], `VIDEO-RANGE=PQ,CODECS="dvh1.05.06,ec-3",RESOLUTION=3840x2160`) {
		t.Fatalf("first variant must be the spec-compliant dvh1 stream:\n%s", got)
	}
	if !strings.Contains(variants[2], `CODECS="hvc1.2.4.L153.B0,ec-3"`) {
		t.Fatalf("second variant must stay the hvc1 fallback:\n%s", got)
	}

	source.HLSRemuxMPEGTS = true
	if ts := string(generateCompatCopyVideoMasterManifest(source, "item-1", "play-1", "")); strings.Contains(ts, "dvh1") {
		t.Fatalf("MPEG-TS remuxes cannot carry the Dolby Vision variant:\n%s", ts)
	}
}

// A copy master's CODECS must list every format the variant carries or be
// absent: Media3's chunkless preparation and AVPlayer build their tracks from
// it, so an audio-only list plays sound over a black screen.
func TestGenerateCompatCopyVideoMasterManifestCodecsListEveryFormat(t *testing.T) {
	aac := []models.AudioTrack{{Codec: "aac", Profile: "LC", Default: true}}
	cases := []struct {
		name   string
		video  models.VideoTrack
		audio  []models.AudioTrack
		dovi   bool
		codecs string // "" means no CODECS or SUPPLEMENTAL-CODECS at all
	}{
		{"av1 8-bit", models.VideoTrack{Codec: "av1", Profile: "Main", Level: 1, BitDepth: 8, Width: 640, Height: 360}, aac, false, "av01.0.01M.08,mp4a.40.2"},
		{"av1 10-bit", models.VideoTrack{Codec: "av1", Profile: "Main", Level: 8, BitDepth: 10, Width: 1920, Height: 1080}, aac, false, "av01.0.08M.10,mp4a.40.2"},
		// The catalog drops a zero level, so level 2.0 reads like an unknown one.
		{"av1 level 0", models.VideoTrack{Codec: "av1", Profile: "Main", Level: 0, BitDepth: 8, Width: 3840, Height: 2160}, aac, false, ""},
		{"av1 unknown level", models.VideoTrack{Codec: "av1", Profile: "Main", Level: -99, BitDepth: 8, Width: 640, Height: 360}, aac, false, ""},
		{"av1 hdr10", models.VideoTrack{
			Codec: "av1", Profile: "Main", Level: 12, BitDepth: 10, Width: 3840, Height: 2160,
			ColorPrimaries: "bt2020", ColorTransfer: "smpte2084", ColorSpace: "bt2020nc", ColorRange: "tv",
		}, aac, false, ""},
		{"av1 monochrome", models.VideoTrack{Codec: "av1", Profile: "Main", Level: 1, BitDepth: 10, PixelFormat: "gray10le", Width: 640, Height: 360}, aac, false, ""},
		{"av1 high profile", models.VideoTrack{Codec: "av1", Profile: "High", Level: 8, BitDepth: 8, Width: 1920, Height: 1080}, aac, false, ""},
		{"vp9 profile 0", models.VideoTrack{Codec: "vp9", Profile: "Profile 0", Level: -99, BitDepth: 8, Width: 640, Height: 360, FrameRate: "24.000"}, aac, false, "vp09.00.21.08,mp4a.40.2"},
		// FFmpeg's vpcC level ignores the frame rate; 1080p60 stays level 4.
		{"vp9 profile 2", models.VideoTrack{Codec: "vp9", Profile: "Profile 2", Level: -99, BitDepth: 10, Width: 1920, Height: 1080, FrameRate: "60.000"}, aac, false, "vp09.02.40.10,mp4a.40.2"},
		{"vp9 probed level", models.VideoTrack{Codec: "vp9", Profile: "Profile 0", Level: 41, BitDepth: 8, Width: 1920, Height: 1080}, aac, false, "vp09.00.41.08,mp4a.40.2"},
		{"vp9 hlg", models.VideoTrack{
			Codec: "vp9", Profile: "Profile 2", Level: -99, BitDepth: 10, Width: 1920, Height: 1080,
			ColorPrimaries: "bt2020", ColorTransfer: "arib-std-b67", ColorSpace: "bt2020nc", ColorRange: "tv",
		}, aac, false, ""},
		{"vp9 profile 1", models.VideoTrack{Codec: "vp9", Profile: "Profile 1", Level: -99, BitDepth: 8, Width: 640, Height: 360}, aac, false, ""},
		{"vp9 unknown size", models.VideoTrack{Codec: "vp9", Profile: "Profile 0", Level: -99, BitDepth: 8}, aac, false, ""},
		{"h264 unknown level", models.VideoTrack{Codec: "h264", Profile: "High", Width: 1920, Height: 1080}, aac, false, ""},
		{"hevc unknown level", models.VideoTrack{
			Codec: "hevc", Profile: "Main 10", Width: 3840, Height: 2160,
			DVProfile: 8, DVLevel: 6, VideoRangeType: compatRangeDOVIWithHDR,
		}, aac, false, ""},
		{"no audio track", models.VideoTrack{Codec: "h264", Profile: "High", Level: 40, Width: 1920, Height: 1080}, nil, false, "avc1.640028"},
		{"audio without an entry", models.VideoTrack{Codec: "h264", Profile: "High", Level: 40, Width: 1920, Height: 1080}, []models.AudioTrack{{Codec: "vorbis", Default: true}}, false, ""},
		{"audio without a codec name", models.VideoTrack{Codec: "h264", Profile: "High", Level: 40, Width: 1920, Height: 1080}, []models.AudioTrack{{Default: true}}, false, ""},
		{"dolby vision audio without an entry", models.VideoTrack{
			Codec: "hevc", Profile: "Main 10", Level: 153, Width: 3840, Height: 2160,
			DVProfile: 5, DVLevel: 6, VideoRangeType: compatRangeDOVI,
		}, []models.AudioTrack{{Codec: "vorbis", Default: true}}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := PlaybackMediaSource{
				ID: "source-1",
				Version: catalog.FileVersion{
					Bitrate:     8_000,
					VideoTracks: []models.VideoTrack{tc.video},
					AudioTracks: tc.audio,
				},
				HLSRemux:    true,
				DOVIVariant: tc.dovi,
			}
			got := string(generateCompatCopyVideoMasterManifest(source, "item-1", "play-1", ""))
			if tc.codecs == "" {
				if strings.Contains(got, "CODECS=") || strings.Count(got, "#EXT-X-STREAM-INF:") != 1 {
					t.Fatalf("want one variant and no CODECS:\n%s", got)
				}
				return
			}
			if !strings.Contains(got, fmt.Sprintf(",CODECS=%q", tc.codecs)) {
				t.Fatalf("want CODECS=%q:\n%s", tc.codecs, got)
			}
		})
	}
}

func TestCompatMasterAudioCodecJellyfin12Strings(t *testing.T) {
	cases := []struct {
		codec, profile string
		transcode      bool
		want           string
	}{
		{"aac", "HE-AAC", false, "mp4a.40.5"},
		{"aac", "HE-AACv2", false, "mp4a.40.29"},
		{"aac", "LC", false, "mp4a.40.2"},
		{"aac", "HE-AAC", true, "mp4a.40.2"},
		{"truehd", "", false, "mlpa"},
		{"dts", "DTS-HD MA + DTS:X", false, "dtsh"},
		{"dts", "DTS-HD HRA", false, "dtsh"},
		{"dts", "DTS-HD HRA + DTS:X", false, "dtsh"},
		{"dts", "DTS Express", false, "dtse"},
		{"dts", "", false, "dtsc"},
	}
	for _, tc := range cases {
		source := PlaybackMediaSource{HLSRemux: true, TranscodeAudio: tc.transcode}
		if got := compatMasterAudioCodec(source, models.AudioTrack{Codec: tc.codec, Profile: tc.profile}); got != tc.want {
			t.Errorf("%s/%s transcode=%v = %q, want %q", tc.codec, tc.profile, tc.transcode, got, tc.want)
		}
	}
}

func TestHLSRemuxAdmission(t *testing.T) {
	store := NewPlaybackSessionStore(time.Hour, nil)
	store.Put(PlaybackSession{ID: "play", CompatToken: "tok"})
	mgr := playback.NewSessionManager(2, 1)
	h := &PlaybackHandler{playbackStore: store, sessionMgr: mgr, tm: keyedTranscodeManager()}
	cs := &Session{Token: "tok", StreamAppUserID: 7, ProfileID: "profile-1"}
	source := PlaybackMediaSource{FileID: 42, Version: subtitleSelectionVersion(), HLSRemux: true, SelectedAudioStreamIndex: intPtr(1)}
	if _, err := h.ensureUpstreamPlayback(t.Context(), cs, "play", source, "transcode"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.StartSession(7, "profile-1", 43, playback.PlayTranscode, false); err != nil {
		t.Fatalf("HLS copy consumed the only transcode slot: %v", err)
	}
	if _, err := mgr.StartSession(7, "profile-1", 44, playback.PlayDirect, false); !errors.Is(err, playback.ErrTooManyStreams) {
		t.Fatalf("third stream error = %v, want stream limit", err)
	}
}

func TestHLSRemuxAdmissionAfterRestart(t *testing.T) {
	for _, saved := range []bool{false, true} {
		store := NewPlaybackSessionStore(time.Hour, nil)
		ps := PlaybackSession{ID: "play", CompatToken: "tok", UpstreamSessionID: "lost", UpstreamPlayMethod: "transcode"}
		if saved {
			card := playback.NewRecipeCard(7, "profile-1", 42, "", playback.TranscodeOpts{SessionID: "lost", TargetCodecVideo: "copy", TargetCodecAudio: "aac"})
			ps.Recipe = &card
		}
		store.Put(ps)
		mgr := playback.NewSessionManager(0, 0)
		mgr.SetLimitProvider(func(context.Context, int) (playback.SessionLimits, error) {
			return playback.SessionLimits{TranscodingDisabled: true}, nil
		})
		tm := keyedTranscodeManager()
		tm.Sessions = mgr
		h := &PlaybackHandler{playbackStore: store, sessionMgr: mgr, tm: tm}
		cs := &Session{Token: "tok", StreamAppUserID: 7, ProfileID: "profile-1"}
		ctx := playback.WithClientInfo(t.Context(), playback.ClientInfo{IsCompat: true})
		source := PlaybackMediaSource{FileID: 42, HLSRemux: true, TranscodeAudio: true}
		_, err := h.ensureUpstreamPlayback(ctx, cs, "play", source, "transcode")
		if err != nil {
			t.Errorf("saved recipe %t: %v", saved, err)
			continue
		}
		got, err := mgr.GetSession("lost")
		if err != nil || got.PlayMethod != playback.PlayRemux || !got.TranscodeAudio {
			t.Errorf("saved recipe %t: expected audio-only conversion, got %+v (%v)", saved, got, err)
		}
	}
}
