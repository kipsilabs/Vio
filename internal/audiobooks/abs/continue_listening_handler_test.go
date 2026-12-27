package abs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
)

// seriesProgressStore records the series toggles and lists a fixed hidden set.
type seriesProgressStore struct {
	fakeProgressStore
	hidden  []string
	actor   string
	series  string
	hideArg bool
}

func (s *seriesProgressStore) SetSeriesHiddenFromContinue(_ context.Context, userID, _, seriesID string, hide bool) (bool, error) {
	s.actor, s.series, s.hideArg = userID, seriesID, hide
	return true, nil
}

func (s *seriesProgressStore) ListHiddenSeries(context.Context, string, string) ([]string, error) {
	return s.hidden, nil
}

// knownSeriesStore answers one series id and treats every other id as missing.
type knownSeriesStore struct {
	stubMediaStore
	seriesID string
}

func (s *knownSeriesStore) GetSeriesByName(_ context.Context, id string, _ catalog.AccessFilter) (Series, error) {
	if id != s.seriesID {
		return Series{}, ErrNotFound
	}
	return Series{ID: id, Name: id, Books: nil}, nil
}

// Removing a series from Continue Series stores the toggle and answers ok;
// an unknown series is 404.
func TestSeriesContinueListeningRoutes(t *testing.T) {
	t.Parallel()

	progress := &seriesProgressStore{}
	h := New(Dependencies{
		MediaStore:    &knownSeriesStore{seriesID: "dune"},
		ProgressStore: progress,
	})
	call := func(id string, fn http.HandlerFunc) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/me/series/"+id+"/remove-from-continue-listening", nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
		req = withChiParam(req, "id", id)
		rec := httptest.NewRecorder()
		fn(rec, req)
		return rec
	}

	rec := call("dune", h.handleRemoveSeriesFromContinueListening)
	if rec.Code != http.StatusOK || progress.actor != "1" || progress.series != "dune" || !progress.hideArg {
		t.Fatalf("remove = %d actor %q series %q hide %v", rec.Code, progress.actor, progress.series, progress.hideArg)
	}
	rec = call("dune", h.handleReaddSeriesToContinueListening)
	if rec.Code != http.StatusOK || progress.hideArg {
		t.Errorf("readd = %d hide %v", rec.Code, progress.hideArg)
	}
	if rec := call("missing", h.handleRemoveSeriesFromContinueListening); rec.Code != http.StatusNotFound {
		t.Errorf("unknown series status = %d, want 404", rec.Code)
	}
}

// The hidden series reach the user object's seriesHideFromContinueListening.
func TestHiddenContinueSeriesInUserObject(t *testing.T) {
	t.Parallel()

	progress := &seriesProgressStore{hidden: []string{"dune"}}
	h := New(Dependencies{MediaStore: noopMediaStore{}, ProgressStore: progress})
	hidden := h.hiddenContinueSeries(context.Background(), ctxAuth{UserID: "1", ProfileID: "p1"})
	if len(hidden) != 1 || hidden[0] != "dune" {
		t.Fatalf("hidden = %+v", hidden)
	}
	user := absUserObject("1", "ada", "tok", "lib", true, nil, hidden, time.Now())
	if arr, ok := user["seriesHideFromContinueListening"].([]string); !ok || len(arr) != 1 || arr[0] != "dune" {
		t.Errorf("seriesHideFromContinueListening = %+v", user["seriesHideFromContinueListening"])
	}
}
