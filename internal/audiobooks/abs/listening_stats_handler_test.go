package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

type statsFakeStore struct {
	fakePlaybackSessionStore
	stats  Stats
	closed []ABSPlaybackSession
}

func (f *statsFakeStore) AggregateStats(_ context.Context, _, _ string) (Stats, error) {
	return f.stats, nil
}

func (f *statsFakeStore) ListClosedSessions(_ context.Context, _, _ string, limit, offset int) ([]ABSPlaybackSession, int, error) {
	total := len(f.closed)
	if offset >= total {
		return nil, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return f.closed[offset:end], total, nil
}

func (f *statsFakeStore) ListClosedSessionsForItem(_ context.Context, _, _, contentID string, limit, offset int) ([]ABSPlaybackSession, int, error) {
	matching := make([]ABSPlaybackSession, 0, len(f.closed))
	for _, s := range f.closed {
		if s.ContentID == contentID {
			matching = append(matching, s)
		}
	}
	total := len(matching)
	if offset >= total {
		return nil, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return matching[offset:end], total, nil
}

// A session belongs to one profile: another account, or another profile on
// the same account, gets the same 404 as an unknown session.
func TestStats_Session_Detail_NonOwner_404(t *testing.T) {
	fake := &statsFakeStore{}
	_ = fake.InsertPlaybackSession(context.Background(), ABSPlaybackSession{ID: "s1", UserID: "1", ProfileID: "parent", ContentID: "book-1"})
	h := New(Dependencies{MediaStore: noopMediaStore{}, PlaybackSessionStore: fake})

	for _, caller := range []struct{ name, userID, profileID string }{
		{"other account", "2", "parent"},
		{"other profile on the account", "1", "kid"},
	} {
		t.Run(caller.name, func(t *testing.T) {
			rec := dispatchABSWithParams(http.MethodGet, "/api/me/listening-sessions/s1", map[string]string{"sid": "s1"}, nil, caller.userID, caller.profileID, h.handleListeningSessionDetail)
			if rec.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

// The per-book session list answers only that book's closed sessions, and an
// unknown or inaccessible book is 404 rather than an empty page.
func TestItemListeningSessions(t *testing.T) {
	t.Parallel()

	fake := &statsFakeStore{closed: []ABSPlaybackSession{
		{ID: "s1", UserID: "1", ProfileID: "p1", ContentID: "book-1", TimeListeningSeconds: 60},
		{ID: "s2", UserID: "1", ProfileID: "p1", ContentID: "book-2", TimeListeningSeconds: 30},
	}}
	h := New(Dependencies{
		MediaStore:           &stubMediaStore{known: map[string]*models.MediaItem{"book-1": nil}},
		PlaybackSessionStore: fake,
	})
	call := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/me/item/listening-sessions/"+id, nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1"}))
		req = withChiParam(req, "libraryItemId", id)
		rec := httptest.NewRecorder()
		h.handleItemListeningSessions(rec, req)
		return rec
	}

	rec := call("book-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Total    int              `json:"total"`
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Total != 1 || len(body.Sessions) != 1 || body.Sessions[0]["id"] != "s1" {
		t.Errorf("sessions = %+v", body)
	}
	if rec := call("missing"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown book status = %d, want 404", rec.Code)
	}
}
