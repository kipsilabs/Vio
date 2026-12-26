package jellycompat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/scanner"
)

// mediaSourceOwners resolves file ids from a fixed map, standing in for the
// media_files row lookup.
type mediaSourceOwners map[int]string

func (o mediaSourceOwners) PlayableContentID(_ context.Context, fileID int) (string, error) {
	if contentID, ok := o[fileID]; ok {
		return contentID, nil
	}
	return "", scanner.ErrFileNotFound
}

// recordingContentService records which content id PlaybackInfo resolved.
type recordingContentService struct {
	*stubContentService
	requested []string
}

func (s *recordingContentService) GetItemDetail(ctx context.Context, session *Session, contentID string, libraryID *int) (*upstreamItemDetail, error) {
	s.requested = append(s.requested, contentID)
	return s.stubContentService.GetItemDetail(ctx, session, contentID, libraryID)
}

func (s *recordingContentService) GetItemVersions(ctx context.Context, session *Session, contentID string) ([]catalog.FileVersion, error) {
	s.requested = append(s.requested, contentID)
	return s.stubContentService.GetItemVersions(ctx, session, contentID)
}

// newTwoVersionPlaybackInfoHandler serves movie-1 with file versions 42 and 43,
// both owned by movie-1.
func newTwoVersionPlaybackInfoHandler(t *testing.T) (*PlaybackHandler, *recordingContentService) {
	t.Helper()
	handler, _ := newSubtitleSelectionHandler(t)
	first := subtitleSelectionVersion()
	second := subtitleSelectionVersion()
	second.FileID = 43
	content := &recordingContentService{stubContentService: &stubContentService{detail: &upstreamItemDetail{
		ContentID: "movie-1",
		Versions:  []catalog.FileVersion{first, second},
	}}}
	handler.content = content
	handler.codec.SetMediaSourceOwnerLookup(mediaSourceOwners{42: "movie-1", 43: "movie-1"})
	return handler, content
}

func decodePlaybackInfo(t *testing.T, body []byte) playbackInfoResponseDTO {
	t.Helper()
	var resp playbackInfoResponseDTO
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp
}

// TestHandlePlaybackInfoAcceptsMediaSourceIDInItemPosition covers #1097: real
// Jellyfin gives a media source its item's id, so Moonfin puts
// MediaSources[i].Id in the URL. The id resolves to its owning item, selects
// that version, and keys the negotiated session on the id the client used.
func TestHandlePlaybackInfoAcceptsMediaSourceIDInItemPosition(t *testing.T) {
	handler, content := newTwoVersionPlaybackInfoHandler(t)
	sourceID := handler.codec.EncodeIntID(EncodedIDMediaSource, 43)

	rec := servePlaybackInfo(handler, sourceID, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(content.requested) != 1 || content.requested[0] != "movie-1" {
		t.Fatalf("resolved content ids = %v, want [movie-1]", content.requested)
	}
	resp := decodePlaybackInfo(t, rec.Body.Bytes())
	if len(resp.MediaSources) != 1 || !mediaSourceIDsEqual(resp.MediaSources[0].ID, sourceID) {
		t.Fatalf("media sources = %+v, want only %s", resp.MediaSources, sourceID)
	}
	// Stream URLs and session reports carry the id the client used as the
	// item id, so the session must be keyed on it.
	negotiated, ok := handler.playbackStore.Get(resp.PlaySessionID)
	if !ok {
		t.Fatalf("play session %s not stored", resp.PlaySessionID)
	}
	if negotiated.RouteItemID != sourceID {
		t.Fatalf("RouteItemID = %q, want %q", negotiated.RouteItemID, sourceID)
	}
	if negotiated.ItemID != "movie-1" {
		t.Fatalf("ItemID = %q, want movie-1", negotiated.ItemID)
	}

	// An explicit MediaSourceId in the body still wins over the path.
	firstID := handler.codec.EncodeIntID(EncodedIDMediaSource, 42)
	rec = servePlaybackInfo(handler, sourceID, `{"MediaSourceId":"`+firstID+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	resp = decodePlaybackInfo(t, rec.Body.Bytes())
	if len(resp.MediaSources) != 1 || !mediaSourceIDsEqual(resp.MediaSources[0].ID, firstID) {
		t.Fatalf("media sources = %+v, want only %s", resp.MediaSources, firstID)
	}
}

// TestHandlePlaybackInfoStaleBodySourceFallsBackToPathSource: a stale body
// MediaSourceId (Continue Watching carrying the previous episode's source)
// falls back to the version the route names, not to every version.
func TestHandlePlaybackInfoStaleBodySourceFallsBackToPathSource(t *testing.T) {
	handler, _ := newTwoVersionPlaybackInfoHandler(t)
	sourceID := handler.codec.EncodeIntID(EncodedIDMediaSource, 43)
	staleID := handler.codec.EncodeIntID(EncodedIDMediaSource, 999)

	rec := servePlaybackInfo(handler, sourceID, `{"MediaSourceId":"`+staleID+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	resp := decodePlaybackInfo(t, rec.Body.Bytes())
	if len(resp.MediaSources) != 1 || !mediaSourceIDsEqual(resp.MediaSources[0].ID, sourceID) {
		t.Fatalf("media sources = %+v, want only %s", resp.MediaSources, sourceID)
	}
}

// TestHandlePlaybackInfoMediaSourceOwnerFollowsFileRow: the owner comes from
// the file row on every request, so a file rematched to another item resolves
// to its new owner rather than a remembered one.
func TestHandlePlaybackInfoMediaSourceOwnerFollowsFileRow(t *testing.T) {
	handler, content := newTwoVersionPlaybackInfoHandler(t)
	sourceID := handler.codec.EncodeIntID(EncodedIDMediaSource, 43)
	if rec := servePlaybackInfo(handler, sourceID, `{}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	handler.codec.SetMediaSourceOwnerLookup(mediaSourceOwners{43: "movie-2"})
	content.detail = &upstreamItemDetail{ContentID: "movie-2", Versions: content.detail.Versions}
	if rec := servePlaybackInfo(handler, sourceID, `{}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if want := []string{"movie-1", "movie-2"}; strings.Join(content.requested, ",") != strings.Join(want, ",") {
		t.Fatalf("resolved content ids = %v, want %v", content.requested, want)
	}
}

func TestHandlePlaybackInfoUnresolvableMediaSourceID(t *testing.T) {
	handler, _ := newTwoVersionPlaybackInfoHandler(t)
	unknown := handler.codec.EncodeIntID(EncodedIDMediaSource, 999)
	if rec := servePlaybackInfo(handler, unknown, `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown file: status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}

	handler.codec.SetMediaSourceOwnerLookup(mediaSourceOwners{43: ""})
	unlinked := handler.codec.EncodeIntID(EncodedIDMediaSource, 43)
	if rec := servePlaybackInfo(handler, unlinked, `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unlinked file: status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}

	handler.codec.SetMediaSourceOwnerLookup(nil)
	if rec := servePlaybackInfo(handler, unlinked, `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("no lookup: status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}

	handler.codec.SetMediaSourceOwnerLookup(failingMediaSourceOwners{})
	if rec := servePlaybackInfo(handler, unlinked, `{}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("lookup failure: status = %d, want 500, body = %s", rec.Code, rec.Body.String())
	}
}

// TestHandlePlaybackInfoRemovedPathSourceReturnsNotFound: a media-source id in
// the route whose version the item no longer has must not fall back to a
// different version.
func TestHandlePlaybackInfoRemovedPathSourceReturnsNotFound(t *testing.T) {
	handler, _ := newTwoVersionPlaybackInfoHandler(t)
	handler.codec.SetMediaSourceOwnerLookup(mediaSourceOwners{99: "movie-1"})
	removed := handler.codec.EncodeIntID(EncodedIDMediaSource, 99)

	if rec := servePlaybackInfo(handler, removed, `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	stale := handler.codec.EncodeIntID(EncodedIDMediaSource, 1000)
	if rec := servePlaybackInfo(handler, removed, `{"MediaSourceId":"`+stale+`"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("stale body: status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
}

func TestDecodeContentOrMediaSourceID(t *testing.T) {
	codec := NewResourceIDCodec()
	codec.SetMediaSourceOwnerLookup(mediaSourceOwners{7: "episode-tvdb-200-1-2"})

	cases := []struct {
		name        string
		raw         string
		wantContent string
		wantFileID  int64
		wantErr     error
	}{
		{name: "item", raw: codec.EncodeStringID(EncodedIDItem, "movie-1"), wantContent: "movie-1"},
		{name: "season", raw: codec.EncodeStringID(EncodedIDSeason, "season-1"), wantContent: "season-1"},
		{name: "media source", raw: codec.EncodeIntID(EncodedIDMediaSource, 7), wantContent: "episode-tvdb-200-1-2", wantFileID: 7},
		{name: "compact media source", raw: strings.ReplaceAll(codec.EncodeIntID(EncodedIDMediaSource, 7), "-", ""), wantContent: "episode-tvdb-200-1-2", wantFileID: 7},
		{name: "unknown media source", raw: codec.EncodeIntID(EncodedIDMediaSource, 8), wantErr: errMediaSourceOwnerNotFound},
		{name: "library", raw: codec.EncodeIntID(EncodedIDLibrary, 1), wantErr: errMediaSourceOwnerNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			contentID, fileID, err := decodeContentOrMediaSourceID(context.Background(), codec, tc.raw)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if contentID != tc.wantContent || fileID != tc.wantFileID {
				t.Fatalf("got (%q, %d), want (%q, %d)", contentID, fileID, tc.wantContent, tc.wantFileID)
			}
		})
	}
}

// TestHandleItemResolvesMediaSourceIDFromFileRow: GET /Items/{mediaSourceId}
// resolves through the file row, so it answers on a node that never mapped the
// item and agrees with PlaybackInfo.
func TestHandleItemResolvesMediaSourceIDFromFileRow(t *testing.T) {
	codec := NewResourceIDCodec()
	codec.SetMediaSourceOwnerLookup(mediaSourceOwners{7: "movie-1"})
	content := &recordingContentService{stubContentService: &stubContentService{detail: &upstreamItemDetail{
		ContentID: "movie-1",
		Type:      "movie",
		Title:     "Test Movie",
	}}}
	h := &ItemsHandler{
		content:  content,
		userData: &mockUserDataService{},
		codec:    codec,
		mapper:   newMapper(codec, &config.Config{}),
		images:   NewImageCache(time.Hour, time.Now),
	}
	serve := func(rawID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/Items/"+rawID, nil)
		routeCtx := chi.NewRouteContext()
		routeCtx.URLParams.Add("id", rawID)
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
		ctx = context.WithValue(ctx, compatSessionKey, &Session{StreamAppUserID: 1, ProfileID: "profile-1"})
		rec := httptest.NewRecorder()
		h.HandleItem(rec, req.WithContext(ctx))
		return rec
	}

	if rec := serve(codec.EncodeIntID(EncodedIDMediaSource, 7)); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(content.requested) != 1 || content.requested[0] != "movie-1" {
		t.Fatalf("resolved content ids = %v, want [movie-1]", content.requested)
	}
	if rec := serve(codec.EncodeIntID(EncodedIDMediaSource, 8)); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown media source: status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
}

type mediaSourceFiles map[int]*models.MediaFile

func (files mediaSourceFiles) GetByID(_ context.Context, id int) (*models.MediaFile, error) {
	if file := files[id]; file != nil {
		return file, nil
	}
	return nil, scanner.ErrFileNotFound
}

func TestStaticMediaSourceRouteKeepsVersionAcrossRangeRequests(t *testing.T) {
	for _, clientSessionID := range []string{"", "client-session"} {
		t.Run("clientSessionID="+clientSessionID, func(t *testing.T) {
			h, _, _ := newStaticDirectPlayHandler(t)
			detail := h.content.(*stubContentService).detail
			second := detail.Versions[0]
			second.FileID = 43
			second.FilePath = filepath.Join(t.TempDir(), "second.mkv")
			if err := os.WriteFile(second.FilePath, []byte("second version bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			detail.Versions = append(detail.Versions, second)
			h.fileResolver = mediaSourceFiles{
				42: {ID: 42, FilePath: detail.Versions[0].FilePath},
				43: {ID: 43, FilePath: second.FilePath},
			}
			h.codec.SetMediaSourceOwnerLookup(mediaSourceOwners{42: "movie-1", 43: "movie-1"})
			routeID := h.codec.EncodeIntID(EncodedIDMediaSource, 43)
			target := "/Videos/" + routeID + "/stream?Static=true&PlaySessionId=" + clientSessionID
			if clientSessionID != "" {
				target += "&MediaSourceId=" + routeID
			}
			for _, span := range []struct{ byteRange, want string }{
				{"bytes=0-5", "second"},
				{"bytes=7-13", "version"},
			} {
				req := httptest.NewRequest(http.MethodGet, target, nil)
				req.Header.Set("Range", span.byteRange)
				routeCtx := chi.NewRouteContext()
				routeCtx.URLParams.Add("id", routeID)
				ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
				ctx = context.WithValue(ctx, compatSessionKey, &Session{Token: "token-1", StreamAppUserID: 1, ProfileID: "profile-1"})
				rec := httptest.NewRecorder()
				h.HandleVideoStream(rec, req.WithContext(ctx))
				if rec.Code != http.StatusPartialContent || rec.Body.String() != span.want {
					t.Fatalf("range %s: status = %d, body = %q; want 206 and %q", span.byteRange, rec.Code, rec.Body.String(), span.want)
				}
			}
			stored, _, ok := h.playbackStore.FindByRoute("token-1", routeID)
			if !ok || stored.ItemID != "movie-1" || stored.RouteItemID != routeID {
				t.Fatalf("static session lost the content/route identity: %+v", stored)
			}
		})
	}
}

// TestMediaSourceRouteMissingVersionIsNotFound: when the route names a version
// the item no longer has, static streams and downloads refuse rather than
// serving a different file, as PlaybackInfo does.
func TestMediaSourceRouteMissingVersionIsNotFound(t *testing.T) {
	h, _, _ := newStaticDirectPlayHandler(t)
	h.downloads = newTestDownloadService(true, true, h.fileResolver.(testCompatFileResolver).file)
	h.codec.SetMediaSourceOwnerLookup(mediaSourceOwners{42: "movie-1", 99: "movie-1"})
	session := &Session{Token: "token-1", StreamAppUserID: 1, ProfileID: "profile-1"}
	removed := h.codec.EncodeIntID(EncodedIDMediaSource, 99)

	if _, _, err := h.createStaticPlaySession(t.Context(), session, removed, "", ""); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("static session err = %v, want ErrSessionNotFound", err)
	}
	if rec := serveStaticStream(h, removed, "Static=true"); rec.Code != http.StatusNotFound {
		t.Fatalf("static stream status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}

	download := func(rawID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/Items/"+rawID+"/Download", nil)
		routeCtx := chi.NewRouteContext()
		routeCtx.URLParams.Add("id", rawID)
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
		ctx = context.WithValue(ctx, compatSessionKey, session)
		rec := httptest.NewRecorder()
		h.HandleDownload(rec, req.WithContext(ctx))
		return rec
	}
	if rec := download(removed); rec.Code != http.StatusNotFound {
		t.Fatalf("download status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if rec := download(h.codec.EncodeIntID(EncodedIDMediaSource, 42)); rec.Code != http.StatusOK {
		t.Fatalf("download of present version status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
}

// Jellyfin Web retries a failed stream with stream copy refused and stops once
// the stream URL it played names both refusals, so TranscodingUrl must carry
// each refusal the request made, the way Jellyfin appends them.
func TestPlaybackInfoTranscodingURLNamesRefusedCopies(t *testing.T) {
	for _, tc := range []struct {
		name, query, body string
		want, absent      []string
	}{
		{"copy allowed", "", `{"EnableDirectPlay":false,"EnableDirectStream":false,"SubtitleStreamIndex":-1}`, nil, []string{"allowvideostreamcopy", "allowaudiostreamcopy"}},
		{"first fallback refuses video copy", "?EnableDirectPlay=false&EnableDirectStream=false&AllowVideoStreamCopy=false", `{"SubtitleStreamIndex":-1}`, []string{"allowvideostreamcopy=false"}, []string{"allowaudiostreamcopy"}},
		{"second fallback refuses both", "?EnableDirectPlay=false&EnableDirectStream=false&AllowVideoStreamCopy=false&AllowAudioStreamCopy=false", `{"SubtitleStreamIndex":-1}`, []string{"allowvideostreamcopy=false", "allowaudiostreamcopy=false"}, nil},
		{"body refuses both", "", `{"EnableDirectPlay":false,"EnableDirectStream":false,"AllowVideoStreamCopy":false,"AllowAudioStreamCopy":false,"SubtitleStreamIndex":-1}`, []string{"allowvideostreamcopy=false", "allowaudiostreamcopy=false"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, routeID := newSubtitleSelectionHandler(t)
			req := httptest.NewRequest(http.MethodPost, "/Items/"+routeID+"/PlaybackInfo"+tc.query, strings.NewReader(tc.body))
			routeCtx := chi.NewRouteContext()
			routeCtx.URLParams.Add("id", routeID)
			ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
			ctx = context.WithValue(ctx, compatSessionKey, &Session{Token: "token-1"})
			rr := httptest.NewRecorder()
			handler.HandlePlaybackInfo(rr, req.WithContext(ctx))
			var resp playbackInfoResponseDTO
			if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &resp) != nil || len(resp.MediaSources) == 0 {
				t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
			}
			// Jellyfin Web matches the lowercased URL.
			url := strings.ToLower(resp.MediaSources[0].TranscodingURL)
			if url == "" {
				t.Fatalf("no TranscodingUrl: %+v", resp.MediaSources[0])
			}
			for _, want := range tc.want {
				if !strings.Contains(url, want) {
					t.Fatalf("TranscodingUrl = %q, want %q", url, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(url, absent) {
					t.Fatalf("TranscodingUrl = %q, want no %q", url, absent)
				}
			}
		})
	}
}

// Infuse echoes a body MediaSourceId cut at its first dash (#4491), so it could
// only name the version it picked once media-source ids carry no dashes. The
// dashed form clients stored earlier still selects its version.
func TestPlaybackInfoBodyMediaSourceIDSelectsVersion(t *testing.T) {
	handler, _ := newTwoVersionPlaybackInfoHandler(t)
	itemID := handler.codec.EncodeStringID(EncodedIDItem, "movie-1")
	rec := servePlaybackInfo(handler, itemID, `{}`)
	var all playbackInfoResponseDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &all); rec.Code != http.StatusOK || err != nil || len(all.MediaSources) != 2 {
		t.Fatalf("status = %d, err = %v, body = %s", rec.Code, err, rec.Body.String())
	}
	for _, source := range all.MediaSources {
		if strings.Contains(source.ID, "-") {
			t.Fatalf("media source id %q has a dash, which Infuse cuts at", source.ID)
		}
	}
	dashed := EncodeNumericID(EncodedIDMediaSource, 43).String()
	for _, sent := range []string{all.MediaSources[1].ID, dashed} {
		resp := postPlaybackInfo(t, handler, itemID, `{"MediaSourceId":"`+sent+`"}`)
		if !mediaSourceIDsEqual(resp.MediaSources[0].ID, dashed) {
			t.Fatalf("body MediaSourceId %q selected %q, want file 43", sent, resp.MediaSources[0].ID)
		}
	}
}

// Clients such as Plezy display the last segment of MediaSources[].Path.
func TestEpisodePathsInDetailAndPlaybackInfo(t *testing.T) {
	h, content := newTwoVersionPlaybackInfoHandler(t)
	episode := content.detail
	episode.ContentID, episode.Type = "episode-1", "episode"
	episode.SeriesTitle, episode.Title = "North Shore", "Day/Night"
	episode.SeasonNumber, episode.EpisodeNumber = new(0), new(3)
	episode.Versions[0].FileName = "private-release.mkv"
	episode.Versions[0].FilePath = "/private/private-release.mkv"

	item := newMapper(h.codec, nil).itemFromDetail(*episode, false, nil)
	if len(item.MediaSources) != 2 || item.Path != item.MediaSources[0].Path || item.Path == item.MediaSources[1].Path {
		t.Fatalf("item path %q must name the first of two distinct sources: %+v", item.Path, item.MediaSources)
	}
	const want = "/silo/42/North Shore - S00E03 - Day_Night.mkv"
	if item.Path != want {
		t.Errorf("episode path = %q, want %q", item.Path, want)
	}
	play := postPlaybackInfo(t, h, item.ID, `{"MediaSourceId":"`+item.MediaSources[1].ID+`"}`)
	if got := play.MediaSources[0].Path; got != item.MediaSources[1].Path {
		t.Errorf("PlaybackInfo path = %q, want %q", got, item.MediaSources[1].Path)
	}
}
