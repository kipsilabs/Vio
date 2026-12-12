package abs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// libraryExtrasStore serves the library reads the extras routes make.
type libraryExtrasStore struct {
	noopMediaStore
	items          int
	authors        []AuthorSummary
	series         []SeriesSummary
	narrators      []NarratorSummary
	continueSeries []*models.MediaItem
	continueTotal  int
	seriesID       string
	seriesErr      error
	foundSeries    Series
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

func (s *libraryExtrasStore) ListContinueSeries(context.Context, int64, string, string, int, catalog.AccessFilter) ([]*models.MediaItem, int, error) {
	return s.continueSeries, s.continueTotal, nil
}

func (s *libraryExtrasStore) ListLibraryNarrators(context.Context, int64, int, catalog.AccessFilter) ([]NarratorSummary, error) {
	return s.narrators, nil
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
		items:     42,
		authors:   []AuthorSummary{{ID: "a1", Name: "Ada"}},
		series:    []SeriesSummary{{ID: "s1", Name: "Dune"}},
		narrators: []NarratorSummary{{Name: "Ada Reader", NumBooks: 3}},
	}
	h := New(Dependencies{MediaStore: store})

	rec := httptest.NewRecorder()
	h.handleLibraryFilterData(rec, libraryExtrasRequest("/api/libraries/7/filterdata", "7"))
	if rec.Code != http.StatusOK {
		t.Fatalf("filterdata status = %d: %s", rec.Code, rec.Body.String())
	}
	var filter struct {
		Authors   []AuthorObj `json:"authors"`
		Series    []SeriesObj `json:"series"`
		Narrators []string    `json:"narrators"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &filter); err != nil {
		t.Fatal(err)
	}
	if len(filter.Authors) != 1 || filter.Authors[0].Name != "Ada" || len(filter.Series) != 1 || filter.Series[0].Name != "Dune" ||
		len(filter.Narrators) != 1 || filter.Narrators[0] != "Ada Reader" {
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

// The narrator list carries each narrator with their book count and the
// filter value the client sends back.
func TestLibraryNarrators(t *testing.T) {
	t.Parallel()

	h := New(Dependencies{MediaStore: &libraryExtrasStore{narrators: []NarratorSummary{
		{Name: "Ada Reader", NumBooks: 3},
	}}})
	rec := httptest.NewRecorder()
	h.handleLibraryNarrators(rec, libraryExtrasRequest("/api/libraries/7/narrators", "7"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Narrators []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			NumBooks int    `json:"numBooks"`
		} `json:"narrators"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Narrators) != 1 || body.Narrators[0].Name != "Ada Reader" || body.Narrators[0].NumBooks != 3 ||
		body.Narrators[0].ID != narratorFilterID("Ada Reader") {
		t.Errorf("narrators = %+v", body.Narrators)
	}
	decoded, err := url.QueryUnescape(body.Narrators[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := ParseFilter(string(FilterNarrators) + "." + decoded); !ok || f.Value != "Ada Reader" {
		t.Errorf("narrator id does not parse as a filter: %+v", f)
	}
}

// The personalized shelf carries the next book of each started series, with
// the series total the store reports.
func TestPersonalizedContinueSeries(t *testing.T) {
	t.Parallel()

	store := &libraryExtrasStore{
		continueSeries: []*models.MediaItem{{ContentID: "b2", Title: "Two", Type: "audiobook"}},
		continueTotal:  4,
	}
	h := New(Dependencies{MediaStore: store})
	rec := httptest.NewRecorder()
	h.handlePersonalized(rec, libraryExtrasRequest("/api/libraries/7/personalized", "7"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var shelves []struct {
		ID       string           `json:"id"`
		Entities []map[string]any `json:"entities"`
		Total    int              `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &shelves); err != nil {
		t.Fatal(err)
	}
	for _, shelf := range shelves {
		if shelf.ID != "continue-series" {
			continue
		}
		if shelf.Total != 4 || len(shelf.Entities) != 1 || shelf.Entities[0]["id"] != "b2" {
			t.Errorf("continue-series = %+v", shelf)
		}
		return
	}
	t.Fatalf("no continue-series shelf in %+v", shelves)
}
