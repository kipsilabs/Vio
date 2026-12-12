package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

// A collection accepts its book in the request body as well as in the path,
// and a batch adds the visible books it names, once each.
func TestCollectionBookForms(t *testing.T) {
	t.Parallel()

	coll := newMemCollectionStore()
	if err := coll.CreateCollection(context.Background(), Collection{
		ID: "c1", UserID: "1", ProfileID: "p1", Name: "Mine", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h := New(Dependencies{
		MediaStore:      &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil, "b2": nil}},
		CollectionStore: coll,
	})
	params := map[string]string{"id": "c1"}

	rec := dispatchABSWithParams(http.MethodPost, "/api/collections/c1/book", params, []byte(`{"id":"b1"}`), "1", "p1", h.handleAddCollectionBook)
	if rec.Code != http.StatusOK {
		t.Fatalf("body add status = %d: %s", rec.Code, rec.Body.String())
	}

	rec = dispatchABSWithParams(http.MethodPost, "/api/collections/c1/batch/add", params, []byte(`{"books":["b2","missing","b1","b2"]}`), "1", "p1", h.handleBatchAddCollectionBooks)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch add status = %d: %s", rec.Code, rec.Body.String())
	}
	items, err := coll.ListCollectionItems(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].LibraryItemID != "b1" || items[1].LibraryItemID != "b2" {
		t.Errorf("items = %+v", items)
	}
	var body struct {
		Books []struct {
			ID string `json:"id"`
		} `json:"books"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Books) != 2 {
		t.Errorf("books = %+v", body.Books)
	}

	rec = dispatchABSWithParams(http.MethodPost, "/api/collections/c1/batch/remove", params, []byte(`{"books":["b1","missing"]}`), "1", "p1", h.handleBatchRemoveCollectionBooks)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch remove status = %d: %s", rec.Code, rec.Body.String())
	}
	items, err = coll.ListCollectionItems(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].LibraryItemID != "b2" {
		t.Errorf("items after remove = %+v", items)
	}

	rec = dispatchABSWithParams(http.MethodPost, "/api/collections/c1/batch/remove", params, []byte(`{"books":[]}`), "1", "p1", h.handleBatchRemoveCollectionBooks)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty batch remove status = %d, want 400", rec.Code)
	}

	rec = dispatchABSWithParams(http.MethodPost, "/api/collections/c1/batch/add", params, []byte(`{"books":["missing"]}`), "1", "p1", h.handleBatchAddCollectionBooks)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("no valid book status = %d, want 400", rec.Code)
	}
	rec = dispatchABSWithParams(http.MethodPost, "/api/collections/c1/book", params, []byte(`{}`), "1", "p1", h.handleAddCollectionBook)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing body id status = %d, want 400", rec.Code)
	}
}
