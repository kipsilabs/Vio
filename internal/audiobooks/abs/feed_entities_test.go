package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// entityStore serves several books and one series for the feed tests.
type entityStore struct {
	noopMediaStore
	items  map[string]*models.MediaItem
	files  map[string][]*models.MediaFile
	series Series
}

func (s *entityStore) GetAudiobookByID(_ context.Context, id string, _ catalog.AccessFilter) (*models.MediaItem, error) {
	return s.items[id], nil
}

func (s *entityStore) GetAudiobooksByIDs(_ context.Context, ids []string, _ catalog.AccessFilter) (map[string]*models.MediaItem, error) {
	out := map[string]*models.MediaItem{}
	for _, id := range ids {
		if item, ok := s.items[id]; ok {
			out[id] = item
		}
	}
	return out, nil
}

func (s *entityStore) GetMediaFiles(_ context.Context, contentID string, _ catalog.AccessFilter) ([]*models.MediaFile, error) {
	return s.files[contentID], nil
}

func (s *entityStore) GetSeriesByName(context.Context, string, catalog.AccessFilter) (Series, error) {
	if s.series.ID == "" {
		return Series{}, ErrNotFound
	}
	return s.series, nil
}

func testFeedStore() *entityStore {
	return &entityStore{
		items: map[string]*models.MediaItem{
			"b1": {ContentID: "b1", Title: "One", Type: "audiobook"},
			"b2": {ContentID: "b2", Title: "Two", Type: "audiobook"},
		},
		files: map[string][]*models.MediaFile{
			"b1": {{ID: 11, FilePath: "/books/one.m4b"}},
			"b2": {{ID: 22, FilePath: "/books/two.m4b"}},
		},
		series: Series{ID: "dune", Name: "Dune", Books: []*models.MediaItem{
			{ContentID: "b1", Title: "One", Type: "audiobook"},
			{ContentID: "b2", Title: "Two", Type: "audiobook"},
		}},
	}
}

// Opening a collection feed stores a collection-scoped feed; the public XML
// lists every visible book in it.
func TestCollectionFeed(t *testing.T) {
	t.Parallel()

	feeds := newMemRSSFeedStore()
	collections := newMemCollectionStore()
	if err := collections.CreateCollection(context.Background(), Collection{ID: "c1", UserID: "1", ProfileID: "p1", Name: "Mine"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b1", "b2"} {
		if err := collections.AddCollectionItem(context.Background(), "c1", id); err != nil {
			t.Fatal(err)
		}
	}
	resolver := newFakeOwnerResolver().set("1", "p1", catalog.AccessFilter{})
	h := New(Dependencies{
		MediaStore:      testFeedStore(),
		RSSFeedStore:    feeds,
		CollectionStore: collections,
		AccessResolver:  resolver,
	})
	h.SetDownloads(allowingDownloads{})

	req := httptest.NewRequest(http.MethodPost, "/api/feeds/collection/c1/open", strings.NewReader(`{}`))
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
	req = withChiParam(req, "collectionId", "c1")
	rec := httptest.NewRecorder()
	h.handleOpenCollectionFeed(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("open status = %d: %s", rec.Code, rec.Body.String())
	}
	var feed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &feed); err != nil {
		t.Fatal(err)
	}
	stored := feeds.rows[feed["id"].(string)]
	if stored.EntityType != FeedEntityCollection || stored.CollectionID != "c1" || stored.Title != "Mine" {
		t.Fatalf("stored feed = %+v", stored)
	}

	publicReq := httptest.NewRequest(http.MethodGet, "/feed/"+stored.Slug+".xml", nil)
	publicReq = withChiParam(publicReq, "slug", stored.Slug+".xml")
	publicRec := httptest.NewRecorder()
	h.handlePublicFeed(publicRec, publicReq)
	if publicRec.Code != http.StatusOK {
		t.Fatalf("public status = %d: %s", publicRec.Code, publicRec.Body.String())
	}
	body := publicRec.Body.String()
	if !strings.Contains(body, "<title>One</title>") || !strings.Contains(body, "<title>Two</title>") ||
		!strings.Contains(body, "/file/11") || !strings.Contains(body, "/file/22") {
		t.Errorf("feed xml = %s", body)
	}
}

// Opening a series feed stores a series-scoped feed, and a series the owner
// cannot see is 404.
func TestSeriesFeed(t *testing.T) {
	t.Parallel()

	feeds := newMemRSSFeedStore()
	resolver := newFakeOwnerResolver().set("1", "p1", catalog.AccessFilter{})
	h := New(Dependencies{
		MediaStore:     testFeedStore(),
		RSSFeedStore:   feeds,
		AccessResolver: resolver,
	})
	h.SetDownloads(allowingDownloads{})

	req := httptest.NewRequest(http.MethodPost, "/api/feeds/series/dune/open", strings.NewReader(`{}`))
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
	req = withChiParam(req, "seriesId", "dune")
	rec := httptest.NewRecorder()
	h.handleOpenSeriesFeed(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("open status = %d: %s", rec.Code, rec.Body.String())
	}
	var feed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &feed); err != nil {
		t.Fatal(err)
	}
	stored := feeds.rows[feed["id"].(string)]
	if stored.EntityType != FeedEntitySeries || stored.EntityID != "dune" || stored.Title != "Dune" {
		t.Fatalf("stored feed = %+v", stored)
	}

	empty := New(Dependencies{
		MediaStore:     &entityStore{items: map[string]*models.MediaItem{}, files: map[string][]*models.MediaFile{}},
		RSSFeedStore:   feeds,
		AccessResolver: resolver,
	})
	empty.SetDownloads(allowingDownloads{})
	req = httptest.NewRequest(http.MethodPost, "/api/feeds/series/nope/open", strings.NewReader(`{}`))
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
	req = withChiParam(req, "seriesId", "nope")
	rec = httptest.NewRecorder()
	empty.handleOpenSeriesFeed(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown series status = %d, want 404", rec.Code)
	}
}
