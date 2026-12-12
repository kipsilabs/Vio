package abs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// libraryExtrasStore serves the library reads the extras routes make.
type libraryExtrasStore struct {
	noopMediaStore
	items       int
	authors     []AuthorSummary
	series      []SeriesSummary
	seriesID    string
	seriesErr   error
	foundSeries Series
}

func (s *libraryExtrasStore) ListAudiobookLibraries(context.Context, catalog.AccessFilter) ([]AudiobookLibrary, error) {
	return []AudiobookLibrary{{ID: 7, Name: "Books"}}, nil
}

func (s *libraryExtrasStore) ListAudiobooks(context.Context, int64, int, int, catalog.AccessFilter, ItemsQuery) ([]*models.MediaItem, int, error) {
	return nil, s.items, nil
}

func (s *libraryExtrasStore) ListLibraryAuthors(context.Context, int64, int, int, string, bool, catalog.AccessFilter) ([]AuthorSummary, int, error) {
	return s.authors, len(s.authors), nil
}

func (s *libraryExtrasStore) ListLibrarySeries(context.Context, int64, int, int, catalog.AccessFilter) ([]SeriesSummary, int, error) {
	return s.series, len(s.series), nil
}

func (s *libraryExtrasStore) GetSeriesByName(_ context.Context, id string, _ catalog.AccessFilter) (Series, error) {
	s.seriesID = id
	return s.foundSeries, s.seriesErr
}

func libraryExtrasRequest(target, libraryID string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
	return withChiParam(req, "libraryId", libraryID)
}

// The filter menu, statistics and download queue answer the library the path
// names, in Audiobookshelf's shape.
func TestLibraryExtrasRoutes(t *testing.T) {
	t.Parallel()

	store := &libraryExtrasStore{
		items:   42,
		authors: []AuthorSummary{{ID: "a1", Name: "Ada"}},
		series:  []SeriesSummary{{ID: "s1", Name: "Dune"}},
	}
	h := New(Dependencies{MediaStore: store})

	rec := httptest.NewRecorder()
	h.handleLibraryFilterData(rec, libraryExtrasRequest("/api/libraries/7/filterdata", "7"))
	if rec.Code != http.StatusOK {
		t.Fatalf("filterdata status = %d: %s", rec.Code, rec.Body.String())
	}
	var filter struct {
		Authors []AuthorObj `json:"authors"`
		Series  []SeriesObj `json:"series"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &filter); err != nil {
		t.Fatal(err)
	}
	if len(filter.Authors) != 1 || filter.Authors[0].Name != "Ada" || len(filter.Series) != 1 || filter.Series[0].Name != "Dune" {
		t.Errorf("filterdata = %+v", filter)
	}

	rec = httptest.NewRecorder()
	h.handleLibraryStats(rec, libraryExtrasRequest("/api/libraries/7/stats", "7"))
	if rec.Code != http.StatusOK {
		t.Fatalf("stats status = %d: %s", rec.Code, rec.Body.String())
	}
	var stats map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats["totalItems"] != float64(42) || stats["totalAuthors"] != float64(1) || stats["largestItems"] == nil {
		t.Errorf("stats = %+v", stats)
	}

	rec = httptest.NewRecorder()
	h.handleEpisodeDownloads(rec, libraryExtrasRequest("/api/libraries/7/episode-downloads", "7"))
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"queue\":[]}\n" {
		t.Errorf("episode downloads = %d %q", rec.Code, rec.Body.String())
	}
}

// The library-scoped series page reads the seriesId segment and answers 404
// for an unknown series.
func TestLibrarySeriesDetail(t *testing.T) {
	t.Parallel()

	store := &libraryExtrasStore{seriesErr: ErrNotFound}
	h := New(Dependencies{MediaStore: store})
	req := withChiParam(libraryExtrasRequest("/api/libraries/7/series/dune", "7"), "seriesId", "dune")
	rec := httptest.NewRecorder()
	h.handleLibrarySeriesDetail(rec, req)
	if rec.Code != http.StatusNotFound || store.seriesID != "dune" {
		t.Fatalf("status = %d seriesID = %q: %s", rec.Code, store.seriesID, rec.Body.String())
	}

	store.seriesErr = errors.New("boom")
	rec = httptest.NewRecorder()
	h.handleLibrarySeriesDetail(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("failed lookup status = %d, want 500", rec.Code)
	}
}
