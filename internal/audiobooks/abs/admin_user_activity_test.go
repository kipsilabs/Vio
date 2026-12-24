package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// activityAccounts answers one account and its primary profile.
type activityAccounts struct {
	adminAccountsStub
	acct    AdminAccount
	primary string
}

func (a activityAccounts) ListAccounts(context.Context) ([]AdminAccount, error) {
	return []AdminAccount{a.acct}, nil
}

func (a activityAccounts) GetAccount(_ context.Context, id string) (AdminAccount, error) {
	if id != a.acct.ID {
		return AdminAccount{}, &AdminError{Status: 404, Message: "User not found"}
	}
	return a.acct, nil
}

func (a activityAccounts) PrimaryProfileID(context.Context, string) (string, error) {
	return a.primary, nil
}

// The user activity routes answer the named account's sessions and stats, or
// 404 for an unknown account.
func TestAdminUserActivity(t *testing.T) {
	t.Parallel()

	accounts := activityAccounts{acct: AdminAccount{ID: "2", Username: "kid", Enabled: true}, primary: "p1"}
	sessions := &statsFakeStore{closed: []ABSPlaybackSession{
		{ID: "s1", UserID: "2", ProfileID: "p1", ContentID: "b1", TimeListeningSeconds: 60},
	}, stats: Stats{TotalTime: 600, Items: 2}}
	h := New(Dependencies{
		MediaStore:           &stubMediaStore{known: map[string]*models.MediaItem{"b1": nil}},
		AdminAccounts:        accounts,
		PlaybackSessionStore: sessions,
		AccountIsAdmin:       func(_ context.Context, id string) (bool, error) { return id == "1", nil },
	})
	call := func(target, id string, fn http.HandlerFunc) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
		req = withChiParam(req, "id", id)
		rec := httptest.NewRecorder()
		fn(rec, req)
		return rec
	}

	rec := call("/api/users/2/listening-sessions", "2", h.handleUserListeningSessions)
	if rec.Code != http.StatusOK {
		t.Fatalf("sessions status = %d: %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Total    int              `json:"total"`
		UserID   string           `json:"userId"`
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.UserID != "2" || page.Total != 1 || len(page.Sessions) != 1 || page.Sessions[0]["id"] != "s1" {
		t.Errorf("page = %+v", page)
	}

	rec = call("/api/users/2/listening-stats", "2", h.handleUserListeningStats)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats status = %d: %s", rec.Code, rec.Body.String())
	}
	var stats map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats["totalTime"] != float64(600) {
		t.Errorf("stats = %+v", stats)
	}

	if rec := call("/api/users/9/listening-stats", "9", h.handleUserListeningStats); rec.Code != http.StatusNotFound {
		t.Errorf("unknown account status = %d, want 404", rec.Code)
	}

	nonAdmin := httptest.NewRequest(http.MethodGet, "/api/users/2/listening-stats", nil)
	nonAdmin = nonAdmin.WithContext(context.WithValue(nonAdmin.Context(), ctxKey{}, ctxAuth{UserID: "2"}))
	nonAdmin = withChiParam(nonAdmin, "id", "2")
	rec = httptest.NewRecorder()
	h.handleUserListeningStats(rec, nonAdmin)
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-admin status = %d, want 403", rec.Code)
	}
}
