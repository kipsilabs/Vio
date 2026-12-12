package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

type openSessionsStore struct {
	fakePlaybackSessionStore
	rows    []AdminOpenSession
	total   int
	deleted []string
}

func (s *openSessionsStore) GetPlaybackSession(_ context.Context, id string) (ABSPlaybackSession, error) {
	for _, r := range s.rows {
		if r.ID == id {
			return r.ABSPlaybackSession, nil
		}
	}
	return ABSPlaybackSession{}, ErrNotFound
}

func (s *openSessionsStore) DeletePlaybackSessions(_ context.Context, ids []string) ([]ABSPlaybackSession, error) {
	s.deleted = append(s.deleted, ids...)
	out := make([]ABSPlaybackSession, 0, len(ids))
	for _, id := range ids {
		for _, r := range s.rows {
			if r.ID == id {
				out = append(out, r.ABSPlaybackSession)
			}
		}
	}
	return out, nil
}

func (s *openSessionsStore) ListOpenSessions(context.Context, time.Time) ([]AdminOpenSession, error) {
	return s.rows, nil
}

func (s *openSessionsStore) ListAllListeningSessions(context.Context, int, int) ([]AdminOpenSession, int, error) {
	return s.rows, s.total, nil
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

// The admin session list pages every account's sessions and names each user.
func TestHandleListSessions(t *testing.T) {
	t.Parallel()

	store := &openSessionsStore{
		rows: []AdminOpenSession{{
			ABSPlaybackSession: ABSPlaybackSession{ID: "s1", UserID: "2", ProfileID: "p1", ContentID: "b1", TimeListeningSeconds: 60, StartedAt: time.Now()},
			Username:           "kid",
		}},
		total: 11,
	}
	h := New(Dependencies{
		MediaStore:           &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil}},
		PlaybackSessionStore: store,
		AccountIsAdmin:       func(_ context.Context, id string) (bool, error) { return id == "1", nil },
	})
	req := httptest.NewRequest(http.MethodGet, "/api/sessions?page=1", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	rec := httptest.NewRecorder()
	h.handleListSessions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Total        int              `json:"total"`
		NumPages     int              `json:"numPages"`
		ItemsPerPage int              `json:"itemsPerPage"`
		Sessions     []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Total != 11 || body.NumPages != 2 || body.ItemsPerPage != 10 {
		t.Errorf("page = %+v", body)
	}
	user, _ := body.Sessions[0]["user"].(map[string]any)
	if len(body.Sessions) != 1 || user["username"] != "kid" {
		t.Errorf("sessions = %+v", body.Sessions)
	}

	nonAdmin := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	nonAdmin = nonAdmin.WithContext(context.WithValue(nonAdmin.Context(), ctxKey{}, ctxAuth{UserID: "2"}))
	rec = httptest.NewRecorder()
	h.handleListSessions(rec, nonAdmin)
	if rec.Code != http.StatusNotFound {
		t.Errorf("non-admin status = %d, want 404", rec.Code)
	}
}

// Deleting one session or a batch removes exactly those ids, and an empty
// batch is refused.
func TestDeleteSessions(t *testing.T) {
	t.Parallel()

	store := &openSessionsStore{rows: []AdminOpenSession{
		{ABSPlaybackSession: ABSPlaybackSession{ID: "s1", UserID: "2", ContentID: "b1"}, Username: "kid"},
		{ABSPlaybackSession: ABSPlaybackSession{ID: "s2", UserID: "2", ContentID: "b1"}, Username: "kid"},
	}}
	h := New(Dependencies{
		MediaStore:           &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil}},
		PlaybackSessionStore: store,
		AccountIsAdmin:       func(_ context.Context, id string) (bool, error) { return id == "1", nil },
	})
	admin := func(method, path, sessionID, body string) *httptest.ResponseRecorder {
		var reader *strings.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		var req *http.Request
		if reader != nil {
			req = httptest.NewRequest(method, path, reader)
		} else {
			req = httptest.NewRequest(method, path, nil)
		}
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
		if sessionID != "" {
			req = withChiParam(req, "id", sessionID)
		}
		rec := httptest.NewRecorder()
		if method == http.MethodDelete {
			h.handleDeleteSession(rec, req)
		} else {
			h.handleBatchDeleteSessions(rec, req)
		}
		return rec
	}

	if rec := admin(http.MethodDelete, "/api/sessions/s1", "s1", ""); rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(store.deleted) != 1 || store.deleted[0] != "s1" {
		t.Errorf("deleted = %+v", store.deleted)
	}
	if rec := admin(http.MethodDelete, "/api/sessions/nope", "nope", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown session status = %d, want 404", rec.Code)
	}
	if rec := admin(http.MethodPost, "/api/sessions/batch/delete", "", `{"sessions":["s1","s2"]}`); rec.Code != http.StatusOK || len(store.deleted) != 3 {
		t.Errorf("batch delete = %d deleted %+v", rec.Code, store.deleted)
	}
	if rec := admin(http.MethodPost, "/api/sessions/batch/delete", "", `{"sessions":[]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("empty batch status = %d, want 400", rec.Code)
	}
}
