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

type batchItemsStore struct {
	noopMediaStore
	items map[string]*models.MediaItem
}

func (s *batchItemsStore) GetAudiobooksByIDs(_ context.Context, ids []string, _ catalog.AccessFilter) (map[string]*models.MediaItem, error) {
	out := make(map[string]*models.MediaItem, len(ids))
	for _, id := range ids {
		if item, ok := s.items[id]; ok {
			out[id] = item
		}
	}
	return out, nil
}

// The batch read answers the requested books in request order, once each,
// and leaves out ids that name no book.
func TestHandleBatchGet(t *testing.T) {
	t.Parallel()

	h := New(Dependencies{MediaStore: &batchItemsStore{items: map[string]*models.MediaItem{
		"b1": {ContentID: "b1", Title: "One", Type: "audiobook"},
		"b2": {ContentID: "b2", Title: "Two", Type: "audiobook"},
	}}})
	call := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/items/batch/get", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
		rec := httptest.NewRecorder()
		h.handleBatchGet(rec, req)
		return rec
	}

	rec := call(`{"libraryItemIds":["b2","missing","b1","b2"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		LibraryItems []struct {
			ID string `json:"id"`
		} `json:"libraryItems"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.LibraryItems) != 2 || body.LibraryItems[0].ID != "b2" || body.LibraryItems[1].ID != "b1" {
		t.Errorf("items = %+v", body.LibraryItems)
	}

	if rec := call(`{"libraryItemIds":[]}`); rec.Code != http.StatusForbidden {
		t.Errorf("empty list status = %d, want 403", rec.Code)
	}
}
