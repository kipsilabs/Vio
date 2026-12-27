package abs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

type statsSizeStore struct {
	noopMediaStore
	totals ServerStatsTotals
	year   ServerYearStats
	items  map[string]*models.MediaItem
	err    error
}

func (s *statsSizeStore) ServerStats(context.Context) (ServerStatsTotals, error) {
	return s.totals, s.err
}

func (s *statsSizeStore) ServerYearStats(context.Context, time.Time, time.Time) (ServerYearStats, error) {
	return s.year, s.err
}

func (s *statsSizeStore) GetAudiobooksByIDs(_ context.Context, ids []string, _ catalog.AccessFilter) (map[string]*models.MediaItem, error) {
	out := make(map[string]*models.MediaItem, len(ids))
	for _, id := range ids {
		if item, ok := s.items[id]; ok {
			out[id] = item
		}
	}
	return out, nil
}

// The admin stats route reports the server's book totals in all three blocks,
// and refuses a non-administrator.
func TestHandleServerStats(t *testing.T) {
	t.Parallel()

	h := New(Dependencies{
		MediaStore:     &statsSizeStore{totals: ServerStatsTotals{TotalSize: 5000, NumItems: 7, NumAudioFiles: 21}},
		AccountIsAdmin: func(_ context.Context, id string) (bool, error) { return id == "1", nil },
	})
	call := func(userID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/stats/server", nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: userID}))
		rec := httptest.NewRecorder()
		h.handleServerStats(rec, req)
		return rec
	}

	rec := call("1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]serverStatsSize
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"books", "podcasts", "total"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("missing %q block in %s", key, rec.Body.String())
		}
	}
	if body["books"].NumItems != 7 || body["books"].NumAudioFiles != 21 || body["total"].TotalSize != 5000 {
		t.Errorf("stats = %+v", body)
	}

	if rec := call("2"); rec.Code != http.StatusForbidden {
		t.Errorf("non-admin status = %d, want 403", rec.Code)
	}

	h = New(Dependencies{MediaStore: &statsSizeStore{err: errors.New("boom")}, AccountIsAdmin: func(context.Context, string) (bool, error) { return true, nil }})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/stats/server", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	h.handleServerStats(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("store failure status = %d, want 500", rec.Code)
	}
}

// The admin year report rounds the totals, tallies the most-listened people
// and genres from the listened books, and refuses an invalid year.
func TestHandleServerYearStats(t *testing.T) {
	t.Parallel()

	store := &statsSizeStore{
		year: ServerYearStats{
			NumListeningSessions: 3,
			TotalListeningTime:   3600.4,
			Listening:            map[string]float64{"b1": 120},
			BooksAdded:           2,
			BooksAddedSize:       500,
			BooksAddedDuration:   7199.6,
			BooksAddedWithCovers: nil,
			AuthorsAdded:         1,
			TotalBooks:           9,
			TotalBooksSize:       9000,
			TotalBooksDuration:   36000,
		},
		items: map[string]*models.MediaItem{
			"b1": {ContentID: "b1", Type: "audiobook", Genres: []string{"Fantasy", "Audiobook"},
				People: []models.ItemPerson{{Kind: models.PersonKindAuthor, Name: "Ada"}, {Kind: models.PersonKindNarrator, Name: "Ned"}}},
		},
	}
	h := New(Dependencies{MediaStore: store, AccountIsAdmin: func(context.Context, string) (bool, error) { return true, nil }})
	call := func(year string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/stats/year/"+year, nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
		req = withChiParam(req, "year", year)
		rec := httptest.NewRecorder()
		h.handleServerYearStats(rec, req)
		return rec
	}

	rec := call("2024")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body serverYearStatsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.NumListeningSessions != 3 || body.NumBooksAdded != 2 || body.NumAuthorsAdded != 1 ||
		body.TotalBooksAddedDuration != 7200 || body.NumBooks != 9 || body.BooksAddedWithCovers == nil {
		t.Errorf("body = %+v", body)
	}
	if len(body.TopAuthors) != 1 || body.TopAuthors[0].Name != "Ada" || body.TopAuthors[0].Time != 120 {
		t.Errorf("top authors = %+v", body.TopAuthors)
	}
	if len(body.TopNarrators) != 1 || body.TopNarrators[0].Name != "Ned" {
		t.Errorf("top narrators = %+v", body.TopNarrators)
	}
	if len(body.TopGenres) != 1 || body.TopGenres[0].Genre != "Fantasy" {
		t.Errorf("top genres = %+v", body.TopGenres)
	}

	if rec := call("1999"); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid year status = %d, want 400", rec.Code)
	}
}
