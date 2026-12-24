package abs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// batchProgressStore records the rows a batch update writes.
type batchProgressStore struct {
	rows    map[string]ProgressRow
	upserts []ProgressRow
}

func (s *batchProgressStore) GetProgress(_ context.Context, _, _, contentID string) (*ProgressRow, error) {
	if row, ok := s.rows[contentID]; ok {
		return &row, nil
	}
	return nil, nil
}

func (s *batchProgressStore) ListProgressForAudiobooks(context.Context, string, string, int) ([]ProgressRow, error) {
	return nil, nil
}

func (s *batchProgressStore) UpsertProgress(_ context.Context, row ProgressRow) error {
	s.upserts = append(s.upserts, row)
	s.rows[row.ContentID] = row
	return nil
}

func (s *batchProgressStore) UpdateProgressPosition(context.Context, string, string, string, float64) error {
	return nil
}

func (s *batchProgressStore) SetHideFromContinue(context.Context, string, string, string, bool) error {
	return nil
}

func (s *batchProgressStore) DeleteProgress(context.Context, string, string, string) error {
	return nil
}

func (s *batchProgressStore) SetSeriesHiddenFromContinue(context.Context, string, string, string, bool) (bool, error) {
	return true, nil
}

func (s *batchProgressStore) ListHiddenSeries(context.Context, string, string) ([]string, error) {
	return nil, nil
}

// The batch update applies each entry that names a visible book, keeps the
// stored fields an entry leaves out, and skips an episode or an unknown book.
func TestHandleBatchUpdateProgress(t *testing.T) {
	t.Parallel()

	store := &batchProgressStore{rows: map[string]ProgressRow{
		"b1": {ContentID: "b1", CurrentSeconds: 100, DurationSeconds: 1000, ProgressPct: 0.1},
	}}
	h := New(Dependencies{
		MediaStore:    &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil, "b2": nil}},
		ProgressStore: store,
	})
	call := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/me/progress/batch/update", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
		rec := httptest.NewRecorder()
		h.handleBatchUpdateProgress(rec, req)
		return rec
	}

	rec := call(`[
		{"libraryItemId":"b1","currentTime":200},
		{"libraryItemId":"missing","currentTime":5},
		{"libraryItemId":"b2","episodeId":"ep-1","currentTime":5},
		{"libraryItemId":"b2","currentTime":30,"isFinished":true,"duration":60}
	]`)
	if rec.Code != http.StatusOK || rec.Body.String() != "OK" {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
	if len(store.upserts) != 2 {
		t.Fatalf("upserts = %+v", store.upserts)
	}
	first := store.rows["b1"]
	if first.CurrentSeconds != 200 || first.DurationSeconds != 1000 {
		t.Errorf("merged b1 = %+v", first)
	}
	second := store.rows["b2"]
	if second.CurrentSeconds != 30 || !second.IsFinished || second.DurationSeconds != 60 {
		t.Errorf("b2 = %+v", second)
	}

	if rec := call(`[]`); rec.Code != http.StatusBadRequest {
		t.Errorf("empty batch status = %d, want 400", rec.Code)
	}
}
