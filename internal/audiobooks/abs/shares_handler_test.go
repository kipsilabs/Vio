package abs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

type fakeShareStore struct {
	bySlug    map[string]MediaItemShare
	byItem    map[string]MediaItemShare
	created   []MediaItemShare
	deleted   []string
	createErr error
}

func newFakeShareStore() *fakeShareStore {
	return &fakeShareStore{bySlug: map[string]MediaItemShare{}, byItem: map[string]MediaItemShare{}}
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
