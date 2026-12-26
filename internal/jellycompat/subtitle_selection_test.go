package jellycompat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/subtitles"
)

func ptrString(p *int) string {
	if p == nil {
		return "<nil>"
	}
	return strconv.Itoa(*p)
}

// subtitleSelectionVersion is a fixture with one video, one audio, one embedded
// default text subtitle (stream index 2), one external text subtitle (stream
// index 3), and one bitmap subtitle that requires burn-in (not streamable).
func subtitleSelectionVersion() catalog.FileVersion {
	return catalog.FileVersion{
		FileID:    42,
		Duration:  3600,
		Container: "mkv",
		Bitrate:   8000,
		VideoTracks: []models.VideoTrack{
			{Codec: "h264", Width: 1920, Height: 1080},
		},
		AudioTracks: []models.AudioTrack{
			{Codec: "aac", Default: true, Title: "Main"},
		},
		SubtitleTracks: []catalog.VersionSubtitleTrack{
			{Index: 2, Codec: "subrip", Language: "eng", Title: "English", Default: true},
			{Codec: "srt", Language: "spa", Title: "Spanish", External: true},
			{Codec: "dvd_subtitle", Language: "fre", Title: "French (bitmap)"},
		},
	}
}

func TestPlaybackInfoRequest_AcceptsStringSubtitleStreamIndex(t *testing.T) {
	var req playbackInfoRequest
	if err := json.Unmarshal([]byte(`{"SubtitleStreamIndex":"3"}`), &req); err != nil {
		t.Fatalf("unmarshal playback request: %v", err)
	}
	if req.SubtitleStreamIndex == nil {
		t.Fatal("expected subtitle stream index")
	}
	if got := req.SubtitleStreamIndex.value; got != 3 {
		t.Fatalf("SubtitleStreamIndex = %d, want 3", got)
	}
}

func TestIsValidCompatSubtitleStreamIndex(t *testing.T) {
	version := subtitleSelectionVersion()
	const downloadedCount = 1 // downloaded subtitle occupies stream index 5 (after the bitmap track at 4)

	cases := []struct {
		name        string
		streamIndex int
		want        bool
	}{
		{"video stream", 0, false},
		{"audio stream", 1, false},
		{"embedded text subtitle", 2, true},
		{"external text subtitle", 3, true},
		{"bitmap subtitle (native decoder)", 4, true},
		{"downloaded subtitle", 5, true},
		{"out of range", 6, false},
		{"negative", -1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isValidCompatSubtitleStreamIndex(version, downloadedCount, tc.streamIndex); got != tc.want {
				t.Fatalf("isValidCompatSubtitleStreamIndex(%d) = %v, want %v", tc.streamIndex, got, tc.want)
			}
		})
	}
}

func TestExternalSubtitleRouteIndexSkipsEmbeddedStreamIndexGaps(t *testing.T) {
	file := &models.MediaFile{
		VideoTracks: []models.VideoTrack{{Codec: "hevc"}},
		AudioTracks: []models.AudioTrack{{Codec: "eac3"}},
		SubtitleTracks: []models.SubtitleTrack{
			{Index: 4, Codec: "subrip"},
			{Index: 0, Codec: "hdmv_pgs_subtitle"},
		},
		ExternalSubtitles: []models.ExternalSubtitle{
			{Format: "srt"},
			{Format: "ass"},
		},
	}

	if got := externalSubtitleRouteIndex(file, 0); got != 5 {
		t.Fatalf("first external route index = %d, want 5", got)
	}
	if got := externalSubtitleRouteIndex(file, 1); got != 6 {
		t.Fatalf("second external route index = %d, want 6", got)
	}
}

func TestResolveSelectedSubtitleStreamIndex(t *testing.T) {
	version := subtitleSelectionVersion()
	const downloadedCount = 1
	mediaDefault := intPtr(2)

	cases := []struct {
		name            string
		downloadedKnown bool
		requested       *int
		want            *int
	}{
		{"no request falls back to media default", true, nil, intPtr(2)},
		{"explicit off", true, intPtr(-1), intPtr(-1)},
		{"valid embedded selection", true, intPtr(2), intPtr(2)},
		{"valid external selection", true, intPtr(3), intPtr(3)},
		{"valid downloaded selection", true, intPtr(5), intPtr(5)},
		{"invalid selection falls back to media default", true, intPtr(99), intPtr(2)},
		// When the downloaded list could not be loaded, an embedded/external
		// selection still resolves, but an index we cannot validate is honored
		// rather than downgraded to the media default.
		{"lookup failure honors embedded selection", false, intPtr(3), intPtr(3)},
		{"lookup failure honors unverifiable selection", false, intPtr(5), intPtr(5)},
		{"lookup failure still respects off", false, intPtr(-1), intPtr(-1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A failed lookup yields no enumerable downloaded subtitles.
			count := downloadedCount
			if !tc.downloadedKnown {
				count = 0
			}
			got := resolveSelectedSubtitleStreamIndex(version, count, tc.downloadedKnown, tc.requested, mediaDefault)
			if (got == nil) != (tc.want == nil) {
				t.Fatalf("resolveSelectedSubtitleStreamIndex = %v, want %v", ptrString(got), ptrString(tc.want))
			}
			if got != nil && *got != *tc.want {
				t.Fatalf("resolveSelectedSubtitleStreamIndex = %d, want %d", *got, *tc.want)
			}
		})
	}
}

func newSubtitleSelectionHandler(t *testing.T) (*PlaybackHandler, string) {
	t.Helper()
	codec := NewResourceIDCodec()
	contentID := "movie-1"
	routeID := codec.EncodeStringID(EncodedIDItem, contentID)
	version := subtitleSelectionVersion()

	handler := &PlaybackHandler{
		content: &stubContentService{detail: &upstreamItemDetail{
			ContentID: contentID,
			Versions:  []catalog.FileVersion{version},
		}},
		codec:          codec,
		deviceProfiles: NewDeviceProfileStore(time.Hour, nil),
		playbackStore:  NewPlaybackSessionStore(time.Hour, nil),
		SubtitleRepo: fakeSubtitleRepository{downloaded: map[int][]subtitles.DownloadedSubtitle{
			42: {
				{MediaFileID: 42, Language: "deu", Format: subtitles.FormatSRT, Provider: "opensubtitles"},
			},
		}},
	}
	return handler, routeID
}

// servePlaybackInfo posts body to /Items/{routeID}/PlaybackInfo as the
// token-1 session and returns the recorded response.
func servePlaybackInfo(handler *PlaybackHandler, routeID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/Items/"+routeID+"/PlaybackInfo", strings.NewReader(body))
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", routeID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{Token: "token-1"}))

	rr := httptest.NewRecorder()
	handler.HandlePlaybackInfo(rr, req)
	return rr
}

func postPlaybackInfo(t *testing.T, handler *PlaybackHandler, routeID, body string) playbackInfoResponseDTO {
	t.Helper()
	rr := servePlaybackInfo(handler, routeID, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var resp playbackInfoResponseDTO
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.MediaSources) != 1 {
		t.Fatalf("media sources = %d, want 1", len(resp.MediaSources))
	}
	return resp
}

// A source that direct plays with an embedded image subtitle selected also
// direct streams, as in Jellyfin 10.11: the original file carries the track.
// Clients such as Jellyfin MPV Shim open only a DirectStream or TranscodingUrl
// route and found neither (#5871). A request that refuses direct stream keeps
// that refusal.
func TestPlaybackInfoImageSubtitleKeepsDirectStreamWithDirectPlay(t *testing.T) {
	const embedImage = `"SubtitleProfiles":[{"Format":"dvdsub","Method":"Embed"},{"Format":"pgssub","Method":"Embed"}]`
	for _, tc := range []struct {
		name                     string
		body                     string
		directPlay, directStream bool
	}{
		{"embedded image subtitle", `{"SubtitleStreamIndex":4,"DeviceProfile":{` + embedImage + `}}`, true, true},
		{"direct stream refused", `{"SubtitleStreamIndex":4,"EnableDirectStream":false,"DeviceProfile":{` + embedImage + `}}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, item := newSubtitleSelectionHandler(t)
			source := postPlaybackInfo(t, h, item, tc.body).MediaSources[0]
			if source.SupportsDirectPlay != tc.directPlay || source.SupportsDirectStream != tc.directStream {
				t.Fatalf("DirectPlay=%v DirectStream=%v, want %v %v", source.SupportsDirectPlay, source.SupportsDirectStream, tc.directPlay, tc.directStream)
			}
			if tc.directPlay && (!strings.Contains(source.DirectStreamURL, "static=true") || source.TranscodingURL != "") {
				t.Fatalf("DirectStreamUrl=%q TranscodingUrl=%q", source.DirectStreamURL, source.TranscodingURL)
			}
		})
	}
}

// A native profile can keep "auto" subtitles while hiding forced ones, which
// reads as Smart. Smart would otherwise start the forced track for audio in
// the preferred language.
func TestHandlePlaybackInfo_HiddenForcedSubtitlesAreNotStarted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		showForced bool
		want       *int
	}{
		{"forced subtitles shown", true, intPtr(2)},
		{"forced subtitles hidden", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, routeID := newSubtitleSelectionHandler(t)
			handler.SubtitleRepo = fakeSubtitleRepository{}
			detail := handler.content.(*stubContentService).detail
			detail.Versions[0].AudioTracks[0].Language = "eng"
			detail.Versions[0].SubtitleTracks = []catalog.VersionSubtitleTrack{
				{Index: 2, Codec: "subrip", Language: "eng", Title: "English (forced)", Forced: true},
				{Index: 3, Codec: "subrip", Language: "spa", Title: "Spanish"},
			}
			detail.SubtitleMode, detail.SubtitleModeSet, detail.ShowForcedSubtitles, detail.SubtitleLanguage = "auto", true, tc.showForced, "en"
			resp := postPlaybackInfo(t, handler, routeID, `{}`)
			got := resp.MediaSources[0].DefaultSubtitleStreamIndex
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("DefaultSubtitleStreamIndex = %v, want %v", got, tc.want)
			}
		})
	}
}

// A source that direct plays with an embedded image subtitle selected also
// direct streams, as in Jellyfin 10.11: the original file carries the track.
// Clients such as Jellyfin MPV Shim open only a DirectStream or TranscodingUrl
// route and found neither (#5871). A request that refuses direct stream keeps
// that refusal.
func TestPlaybackInfoImageSubtitleKeepsDirectStreamWithDirectPlay(t *testing.T) {
	const embedImage = `"SubtitleProfiles":[{"Format":"dvdsub","Method":"Embed"},{"Format":"pgssub","Method":"Embed"}]`
	for _, tc := range []struct {
		name                     string
		body                     string
		directPlay, directStream bool
	}{
		{"embedded image subtitle", `{"SubtitleStreamIndex":4,"DeviceProfile":{` + embedImage + `}}`, true, true},
		{"direct stream refused", `{"SubtitleStreamIndex":4,"EnableDirectStream":false,"DeviceProfile":{` + embedImage + `}}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, item := newSubtitleSelectionHandler(t)
			source := postPlaybackInfo(t, h, item, tc.body).MediaSources[0]
			if source.SupportsDirectPlay != tc.directPlay || source.SupportsDirectStream != tc.directStream {
				t.Fatalf("DirectPlay=%v DirectStream=%v, want %v %v", source.SupportsDirectPlay, source.SupportsDirectStream, tc.directPlay, tc.directStream)
			}
			if tc.directPlay && (!strings.Contains(source.DirectStreamURL, "static=true") || source.TranscodingURL != "") {
				t.Fatalf("DirectStreamUrl=%q TranscodingUrl=%q", source.DirectStreamURL, source.TranscodingURL)
			}
		})
	}
}
