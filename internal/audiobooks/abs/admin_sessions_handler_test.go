package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

type openSessionsStore struct {
	fakePlaybackSessionStore
	rows []AdminOpenSession
}

func (s *openSessionsStore) ListOpenSessions(context.Context, time.Time) ([]AdminOpenSession, error) {
	return s.rows, nil
}

// The admin open-session listing names each play's user and book, and hides
// itself from a non-administrator.
func TestHandleOpenSessions(t *testing.T) {
	t.Parallel()

	store := &openSessionsStore{rows: []AdminOpenSession{{
		ABSPlaybackSession: ABSPlaybackSession{ID: "s1", UserID: "2", ProfileID: "p1", ContentID: "b1", StartedAt: time.Now()},
		Username:           "kid",
	}}}
	h := New(Dependencies{
		MediaStore:           &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil}},
		PlaybackSessionStore: store,
		AccountIsAdmin:       func(_ context.Context, id string) (bool, error) { return id == "1", nil },
	})
	call := func(userID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/sessions/open", nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: userID}))
		rec := httptest.NewRecorder()
		h.handleOpenSessions(rec, req)
		return rec
	}

	rec := call("1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Sessions      []map[string]any `json:"sessions"`
		ShareSessions []any            `json:"shareSessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 1 || body.Sessions[0]["id"] != "s1" || body.ShareSessions == nil {
		t.Fatalf("body = %+v", body)
	}
	user, _ := body.Sessions[0]["user"].(map[string]any)
	if user["username"] != "kid" || body.Sessions[0]["userId"] != "2" {
		t.Errorf("session user = %+v", body.Sessions[0]["user"])
	}

	if rec := call("2"); rec.Code != http.StatusNotFound {
		t.Errorf("non-admin status = %d, want 404", rec.Code)
	}

	empty := New(Dependencies{MediaStore: &stubMediaStore{}, AccountIsAdmin: func(context.Context, string) (bool, error) { return true, nil }})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/open", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	empty.handleOpenSessions(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no store status = %d, want 503", rec.Code)
	}
}
