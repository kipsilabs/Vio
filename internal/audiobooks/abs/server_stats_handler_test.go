package abs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type statsSizeStore struct {
	noopMediaStore
	totals ServerStatsTotals
	err    error
}

func (s *statsSizeStore) ServerStats(context.Context) (ServerStatsTotals, error) {
	return s.totals, s.err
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
