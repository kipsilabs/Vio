package abs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

type fakeShareStore struct {
	bySlug    map[string]MediaItemShare
	byItem    map[string]MediaItemShare
	sessions  map[string]ShareSession
	created   []MediaItemShare
	deleted   []string
	createErr error
}

func newFakeShareStore() *fakeShareStore {
	return &fakeShareStore{
		bySlug:   map[string]MediaItemShare{},
		byItem:   map[string]MediaItemShare{},
		sessions: map[string]ShareSession{},
	}
}

func (s *fakeShareStore) PutShareSession(_ context.Context, session ShareSession) error {
	s.sessions[session.ID] = session
	return nil
}

func (s *fakeShareStore) GetShareSession(_ context.Context, id string) (ShareSession, error) {
	session, ok := s.sessions[id]
	if !ok {
		return ShareSession{}, ErrNotFound
	}
	return session, nil
}

func (s *fakeShareStore) UpdateShareSessionTime(_ context.Context, id string, currentTime float64) error {
	session, ok := s.sessions[id]
	if !ok {
		return ErrNotFound
	}
	session.CurrentTime = currentTime
	s.sessions[id] = session
	return nil
}

func (s *fakeShareStore) CreateShare(_ context.Context, share MediaItemShare) error {
	if s.createErr != nil {
		return s.createErr
	}
	if _, ok := s.byItem[share.MediaItemID]; ok {
		return ErrItemAlreadyShared
	}
	if _, ok := s.bySlug[share.Slug]; ok {
		return ErrSlugInUse
	}
	s.bySlug[share.Slug] = share
	s.byItem[share.MediaItemID] = share
	s.created = append(s.created, share)
	return nil
}

func (s *fakeShareStore) GetShareBySlug(_ context.Context, slug string) (MediaItemShare, error) {
	share, ok := s.bySlug[slug]
	if !ok {
		return MediaItemShare{}, ErrNotFound
	}
	return share, nil
}

func (s *fakeShareStore) SharesForItems(_ context.Context, ids []string) (map[string]MediaItemShare, error) {
	out := map[string]MediaItemShare{}
	for _, id := range ids {
		if share, ok := s.byItem[id]; ok {
			out[id] = share
		}
	}
	return out, nil
}

func (s *fakeShareStore) DeleteShare(_ context.Context, id string) (bool, error) {
	for slug, share := range s.bySlug {
		if share.ID == id {
			delete(s.bySlug, slug)
			delete(s.byItem, share.MediaItemID)
			s.deleted = append(s.deleted, id)
			return true, nil
		}
	}
	return false, nil
}

// Sharing a book creates the link, refuses a duplicate, and deletes it.
func TestShareRoutes(t *testing.T) {
	t.Parallel()

	store := newFakeShareStore()
	h := New(Dependencies{
		MediaStore:     &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil}},
		ShareStore:     store,
		AccountIsAdmin: func(_ context.Context, id string) (bool, error) { return id == "1", nil },
	})
	call := func(method, body, id string) *httptest.ResponseRecorder {
		var req *http.Request
		if body != "" {
			req = httptest.NewRequest(method, "/api/share/mediaitem", strings.NewReader(body))
		} else {
			req = httptest.NewRequest(method, "/api/share/mediaitem", nil)
		}
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
		if id != "" {
			req = withChiParam(req, "id", id)
		}
		rec := httptest.NewRecorder()
		if method == http.MethodDelete {
			h.handleDeleteShare(rec, req)
		} else {
			h.handleCreateShare(rec, req)
		}
		return rec
	}

	rec := call(http.MethodPost, `{"slug":"slug-1","expiresAt":0,"mediaItemType":"book","mediaItemId":"b1","isDownloadable":true}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", rec.Code, rec.Body.String())
	}
	var share mediaItemShareJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &share); err != nil {
		t.Fatal(err)
	}
	if share.Slug != "slug-1" || share.MediaItemID != "b1" || !share.IsDownloadable || share.ExpiresAt != nil || share.CreatedAt == "" {
		t.Errorf("share = %+v", share)
	}

	if rec := call(http.MethodPost, `{"slug":"slug-2","expiresAt":0,"mediaItemType":"book","mediaItemId":"b1"}`, ""); rec.Code != http.StatusConflict {
		t.Errorf("duplicate item status = %d, want 409", rec.Code)
	}
	if rec := call(http.MethodPost, `{"slug":"slug-1","expiresAt":0,"mediaItemType":"book","mediaItemId":"b2"}`, ""); rec.Code != http.StatusConflict {
		t.Errorf("duplicate slug status = %d, want 409", rec.Code)
	}
	if rec := call(http.MethodPost, `{"slug":"","mediaItemType":"book","mediaItemId":"b1"}`, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid body status = %d, want 400", rec.Code)
	}
	if rec := call(http.MethodDelete, "", share.ID); rec.Code != http.StatusNoContent {
		t.Errorf("delete status = %d, want 204", rec.Code)
	}
	if rec := call(http.MethodDelete, "", "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("missing delete status = %d, want 404", rec.Code)
	}

	store.createErr = errors.New("boom")
	if rec := call(http.MethodPost, `{"slug":"slug-3","expiresAt":0,"mediaItemType":"book","mediaItemId":"b1"}`, ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("store failure status = %d, want 500", rec.Code)
	}
}

// posterStore answers one book's poster path.
type posterStore struct {
	stubMediaStore
	paths map[string]string
}

func (s *posterStore) AudiobookPosterPath(_ context.Context, contentID string) (string, error) {
	if path, ok := s.paths[contentID]; ok {
		return path, nil
	}
	return "", ErrNotFound
}

// A share's cover redirects to the shared book's cover, and an unknown slug or
// a book without one is 404.
func TestPublicShareCover(t *testing.T) {
	t.Parallel()

	store := newFakeShareStore()
	if err := store.CreateShare(context.Background(), MediaItemShare{ID: "sh1", Slug: "slug-1", MediaItemID: "b1"}); err != nil {
		t.Fatal(err)
	}
	h := New(Dependencies{
		MediaStore: &posterStore{paths: map[string]string{"b1": "local/b1.jpg"}},
		ShareStore: store,
		CoverResolver: func(_ context.Context, path, _ string) string {
			return "https://cdn.example/" + path
		},
	})
	call := func(slug string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/public/share/"+slug+"/cover", nil)
		req = withChiParam(req, "slug", slug)
		rec := httptest.NewRecorder()
		h.handlePublicShareCover(rec, req)
		return rec
	}

	rec := call("slug-1")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://cdn.example/local/b1.jpg" {
		t.Fatalf("cover = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := call("missing"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown slug status = %d, want 404", rec.Code)
	}
}

// The share page lists the share and a fresh listener session, and remembers
// that session on the next visit.
func TestPublicSharePage(t *testing.T) {
	t.Parallel()

	store := newFakeShareStore()
	if err := store.CreateShare(context.Background(), MediaItemShare{
		ID: "sh1", Slug: "slug-1", MediaItemID: "b1", MediaItemType: "book",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h := New(Dependencies{
		MediaStore: &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil}},
		ShareStore: store,
	})
	call := func(cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/public/share/slug-1", nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: shareSessionCookie, Value: cookie})
		}
		req = withChiParam(req, "slug", "slug-1")
		rec := httptest.NewRecorder()
		h.handlePublicShare(rec, req)
		return rec
	}

	rec := call("")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == shareSessionCookie {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("no share session cookie")
	}
	var body struct {
		Slug            string         `json:"slug"`
		MediaItemID     string         `json:"mediaItemId"`
		PlaybackSession map[string]any `json:"playbackSession"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Slug != "slug-1" || body.MediaItemID != "b1" || body.PlaybackSession["id"] != cookie.Value {
		t.Errorf("page = %+v", body)
	}
	if _, ok := store.sessions[cookie.Value]; !ok {
		t.Error("session not stored")
	}

	rec = call(cookie.Value)
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d", rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == shareSessionCookie {
			t.Errorf("second visit re-issued the cookie: %q", c.Value)
		}
	}
	if rec := call("unknown"); rec.Code != http.StatusOK {
		// An unknown cookie starts a fresh session rather than 404.
		t.Errorf("unknown cookie status = %d", rec.Code)
	}

	nobody := New(Dependencies{MediaStore: &stubMediaStore{}, ShareStore: store})
	req := httptest.NewRequest(http.MethodGet, "/api/public/share/missing", nil)
	req = withChiParam(req, "slug", "missing")
	r2 := httptest.NewRecorder()
	nobody.handlePublicShare(r2, req)
	if r2.Code != http.StatusNotFound {
		t.Errorf("unknown share status = %d, want 404", r2.Code)
	}
}

// Recording a position updates the listener's session, clamped to the book;
// a bad value or a missing cookie is refused.
func TestPublicShareProgress(t *testing.T) {
	t.Parallel()

	store := newFakeShareStore()
	if err := store.CreateShare(context.Background(), MediaItemShare{ID: "sh1", Slug: "slug-1", MediaItemID: "b1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutShareSession(context.Background(), ShareSession{ID: "sess-1", ShareID: "sh1", Duration: 100}); err != nil {
		t.Fatal(err)
	}
	h := New(Dependencies{MediaStore: &stubMediaStore{}, ShareStore: store})
	call := func(cookie, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/public/share/slug-1/progress", strings.NewReader(body))
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: shareSessionCookie, Value: cookie})
		}
		req = withChiParam(req, "slug", "slug-1")
		rec := httptest.NewRecorder()
		h.handlePublicShareProgress(rec, req)
		return rec
	}

	if rec := call("sess-1", `{"currentTime":42}`); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := store.sessions["sess-1"].CurrentTime; got != 42 {
		t.Errorf("current time = %v, want 42", got)
	}
	if rec := call("sess-1", `{"currentTime":5000}`); rec.Code != http.StatusNoContent || store.sessions["sess-1"].CurrentTime != 100 {
		t.Errorf("clamped = %d %v", rec.Code, store.sessions["sess-1"].CurrentTime)
	}
	if rec := call("", `{"currentTime":1}`); rec.Code != http.StatusNotFound {
		t.Errorf("no cookie status = %d, want 404", rec.Code)
	}
	if rec := call("sess-1", `{"currentTime":-1}`); rec.Code != http.StatusBadRequest {
		t.Errorf("negative status = %d, want 400", rec.Code)
	}
}

// withChiParams puts several route params on one request.
func withChiParams(r *http.Request, params map[string]string) *http.Request {
	rctx := chi.NewRouteContext()
	for k, v := range params {
		rctx.URLParams.Add(k, v)
	}
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// filesStore answers one book's files.
type filesStore struct {
	stubMediaStore
	files []*models.MediaFile
}

func (s *filesStore) GetMediaFiles(context.Context, string, catalog.AccessFilter) ([]*models.MediaFile, error) {
	return s.files, nil
}

// A share streams the book's file through the listener's session cookie; a
// missing cookie or an out-of-range track is 404.
func TestPublicShareTrack(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := dir + "/part1.mp3"
	if err := os.WriteFile(path, []byte("audio-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := newFakeShareStore()
	if err := store.CreateShare(context.Background(), MediaItemShare{ID: "sh1", Slug: "slug-1", MediaItemID: "b1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutShareSession(context.Background(), ShareSession{ID: "sess-1", ShareID: "sh1", Duration: 100}); err != nil {
		t.Fatal(err)
	}
	h := New(Dependencies{
		MediaStore: &filesStore{files: []*models.MediaFile{{ID: 1, FilePath: path, FileSize: 11}}},
		ShareStore: store,
	})
	call := func(cookie, index string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/public/share/slug-1/track/"+index, nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: shareSessionCookie, Value: cookie})
		}
		req = withChiParams(req, map[string]string{"slug": "slug-1", "index": index})
		rec := httptest.NewRecorder()
		h.handlePublicShareTrack(rec, req)
		return rec
	}

	rec := call("sess-1", "1")
	if rec.Code != http.StatusOK || rec.Body.String() != "audio-bytes" {
		t.Fatalf("track = %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("content type = %q", ct)
	}
	if rec := call("", "1"); rec.Code != http.StatusNotFound {
		t.Errorf("no cookie status = %d, want 404", rec.Code)
	}
	if rec := call("other", "1"); rec.Code != http.StatusNotFound {
		t.Errorf("other session status = %d, want 404", rec.Code)
	}
	if rec := call("sess-1", "2"); rec.Code != http.StatusNotFound {
		t.Errorf("out of range status = %d, want 404", rec.Code)
	}
}

// allowingDownloads reports every account may download.
type allowingDownloads struct{}

func (allowingDownloads) CheckDownloadAllowed(context.Context, int) error { return nil }

func (allowingDownloads) ServeDirect(context.Context, http.ResponseWriter, *http.Request, int, int, string, catalog.AccessFilter) error {
	return nil
}

// A downloadable share streams a multi-file book as a zip; a share that
// forbids downloads is 403, and a request without the session cookie is 404.
func TestPublicShareDownload(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, second := dir+"/part1.mp3", dir+"/part2.mp3"
	if err := os.WriteFile(first, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := newFakeShareStore()
	if err := store.CreateShare(context.Background(), MediaItemShare{
		ID: "sh1", Slug: "slug-1", MediaItemID: "b1", UserID: "1", IsDownloadable: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutShareSession(context.Background(), ShareSession{ID: "sess-1", ShareID: "sh1"}); err != nil {
		t.Fatal(err)
	}
	h := New(Dependencies{
		MediaStore: &filesStore{
			stubMediaStore: stubMediaStore{known: map[string]*models.MediaItem{"b1": nil}},
			files: []*models.MediaFile{
				{ID: 1, FilePath: first, FileSize: 3},
				{ID: 2, FilePath: second, FileSize: 3},
			},
		},
		ShareStore: store,
	})
	h.SetDownloads(allowingDownloads{})
	call := func(cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/public/share/slug-1/download", nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: shareSessionCookie, Value: cookie})
		}
		req = withChiParam(req, "slug", "slug-1")
		rec := httptest.NewRecorder()
		h.handlePublicShareDownload(rec, req)
		return rec
	}

	rec := call("sess-1")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "PK") {
		t.Fatalf("download = %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("content type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "audiobook.zip") {
		t.Errorf("disposition = %q", cd)
	}

	notDownloadable := newFakeShareStore()
	if err := notDownloadable.CreateShare(context.Background(), MediaItemShare{ID: "sh2", Slug: "slug-2", MediaItemID: "b1"}); err != nil {
		t.Fatal(err)
	}
	if err := notDownloadable.PutShareSession(context.Background(), ShareSession{ID: "sess-2", ShareID: "sh2"}); err != nil {
		t.Fatal(err)
	}
	h2 := New(Dependencies{MediaStore: &filesStore{}, ShareStore: notDownloadable})
	h2.SetDownloads(allowingDownloads{})
	req := httptest.NewRequest(http.MethodGet, "/api/public/share/slug-2/download", nil)
	req.AddCookie(&http.Cookie{Name: shareSessionCookie, Value: "sess-2"})
	req = withChiParam(req, "slug", "slug-2")
	rec = httptest.NewRecorder()
	h2.handlePublicShareDownload(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("not downloadable status = %d, want 403", rec.Code)
	}

	if rec := call(""); rec.Code != http.StatusNotFound {
		t.Errorf("no cookie status = %d, want 404", rec.Code)
	}
}
