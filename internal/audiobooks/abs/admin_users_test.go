package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakeAdminAccounts struct {
	accounts []AdminAccount
	err      error
}

func (f fakeAdminAccounts) ListAccounts(context.Context) ([]AdminAccount, error) {
	return f.accounts, f.err
}

// The admin user list answers every account with its ABS type, and refuses a
// non-administrator.
func TestHandleListUsers(t *testing.T) {
	t.Parallel()

	h := New(Dependencies{
		MediaStore:     &fakeBearerMediaStore{},
		AccountIsAdmin: func(_ context.Context, id string) (bool, error) { return id == "1", nil },
		AdminAccounts: fakeAdminAccounts{accounts: []AdminAccount{
			{ID: "1", Username: "owner", Owner: true, Enabled: true, CreatedAt: time.Now()},
			{ID: "2", Username: "kid", Enabled: true, CreatedAt: time.Now()},
		}},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/users", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	rec := httptest.NewRecorder()
	h.handleListUsers(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Users []absUserAccountJSON `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Users) != 2 || body.Users[0].Type != "root" || body.Users[1].Type != "user" || body.Users[1].Username != "kid" {
		t.Errorf("users = %+v", body.Users)
	}

	nonAdmin := req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "2"}))
	rec = httptest.NewRecorder()
	h.handleListUsers(rec, nonAdmin)
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-admin status = %d, want 403", rec.Code)
	}
}
