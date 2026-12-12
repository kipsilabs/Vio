package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

func (f fakeAdminAccounts) CreateAccount(context.Context, string, NewAccount) (AdminAccount, error) {
	return AdminAccount{}, &AdminError{Status: 501, Message: "not implemented"}
}

func (f fakeAdminAccounts) GetAccount(_ context.Context, userID string) (AdminAccount, error) {
	if f.err != nil {
		return AdminAccount{}, f.err
	}
	for _, account := range f.accounts {
		if account.ID == userID {
			return account, nil
		}
	}
	return AdminAccount{}, &AdminError{Status: 404, Message: "User not found"}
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

// The admin user detail answers the full object and 404 for an unknown id.
func TestHandleGetUser(t *testing.T) {
	t.Parallel()

	h := New(Dependencies{
		MediaStore:     &fakeBearerMediaStore{},
		AccountIsAdmin: func(context.Context, string) (bool, error) { return true, nil },
		AdminAccounts: fakeAdminAccounts{accounts: []AdminAccount{
			{ID: "2", Username: "kid", Enabled: true, CreatedAt: time.Now()},
		}},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/users/2", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	req = withChiParam(req, "id", "2")
	rec := httptest.NewRecorder()
	h.handleGetUser(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var user absUserAccountJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	if user.ID != "2" || user.Type != "user" || user.MediaProgress == nil || user.Bookmarks == nil {
		t.Errorf("user = %+v", user)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/users/9", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	req = withChiParam(req, "id", "9")
	rec = httptest.NewRecorder()
	h.handleGetUser(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing user status = %d, want 404", rec.Code)
	}
}

type fakeAdminAccountCreate struct {
	acct  AdminAccount
	in    NewAccount
	actor string
}

func (f *fakeAdminAccountCreate) ListAccounts(context.Context) ([]AdminAccount, error) {
	return []AdminAccount{f.acct}, nil
}
func (f *fakeAdminAccountCreate) GetAccount(context.Context, string) (AdminAccount, error) {
	return f.acct, nil
}
func (f *fakeAdminAccountCreate) CreateAccount(_ context.Context, actorID string, in NewAccount) (AdminAccount, error) {
	f.actor, f.in = actorID, in
	return f.acct, nil
}

// Creating a user through the admin route sends the account to the service
// and answers the new user object.
func TestHandleCreateUser(t *testing.T) {
	t.Parallel()

	svc := &fakeAdminAccountCreate{acct: AdminAccount{ID: "5", Username: "ada", Enabled: true, CreatedAt: time.Now()}}
	h := New(Dependencies{
		MediaStore:     &fakeBearerMediaStore{},
		AccountIsAdmin: func(context.Context, string) (bool, error) { return true, nil },
		AdminAccounts:  svc,
	})
	body := strings.NewReader(`{"username":"ada","password":"correct horse","email":"ada@example.com","type":"admin"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/users", body)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	rec := httptest.NewRecorder()
	h.handleCreateUser(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if svc.actor != "1" || svc.in.Username != "ada" || !svc.in.Admin || svc.in.Email != "ada@example.com" {
		t.Errorf("create = actor %q in %+v", svc.actor, svc.in)
	}
	var user absUserAccountJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	if user.ID != "5" || user.Username != "ada" {
		t.Errorf("user = %+v", user)
	}
}
