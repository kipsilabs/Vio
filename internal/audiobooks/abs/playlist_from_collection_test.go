package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// A playlist made from a collection takes its name and description and the
// collection's visible books in collection order; a collection the caller
// cannot read is 404, and one with no visible book is 400.
func TestCreatePlaylistFromCollection(t *testing.T) {
	t.Parallel()

	coll := newMemCollectionStore()
	if err := coll.CreateCollection(context.Background(), Collection{
		ID: "c1", UserID: "1", ProfileID: "p1", Name: "Mine", Description: "desc",
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b2", "missing", "b1"} {
		if err := coll.AddCollectionItem(context.Background(), "c1", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := coll.CreateCollection(context.Background(), Collection{ID: "empty", UserID: "1", ProfileID: "p1", Name: "Empty"}); err != nil {
		t.Fatal(err)
	}
	playlists := newMemPlaylistStore()
	h := New(Dependencies{
		MediaStore:      &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil, "b2": nil}},
		CollectionStore: coll,
		PlaylistStore:   playlists,
	})
	call := func(collectionID, userID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/playlists/collection/"+collectionID, nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: userID, ProfileID: "p1"}))
		req = withChiParam(req, "collectionId", collectionID)
		rec := httptest.NewRecorder()
		h.handleCreatePlaylistFromCollection(rec, req)
		return rec
	}

	rec := call("c1", "1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Name != "Mine" || body.Description != "desc" || body.ID == "" {
		t.Errorf("playlist = %+v", body)
	}
	items, err := playlists.ListPlaylistItems(context.Background(), body.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].LibraryItemID != "b2" || items[1].LibraryItemID != "b1" {
		t.Errorf("items = %+v", items)
	}

	if rec := call("c1", "2"); rec.Code != http.StatusNotFound {
		t.Errorf("other account status = %d, want 404", rec.Code)
	}
	if rec := call("empty", "1"); rec.Code != http.StatusBadRequest {
		t.Errorf("empty collection status = %d, want 400", rec.Code)
	}
}
