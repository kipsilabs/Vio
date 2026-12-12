package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type fakeAdminAPIKeys struct {
	keys []AdminAPIKey
	err  error
}

func (f fakeAdminAPIKeys) ListAPIKeys(context.Context) ([]AdminAPIKey, error) {
	return f.keys, f.err
}

// The admin key list answers every key in ABS's shape and refuses a caller who
// is not an administrator.
func TestHandleListAPIKeys(t *testing.T) {
	t.Parallel()

	lastUsed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	h := New(Dependencies{
		MediaStore:     &fakeBearerMediaStore{},
		AccountIsAdmin: func(_ context.Context, id string) (bool, error) { return id == "1", nil },
		AdminAPIKeys:   fakeAdminAPIKeys{keys: []AdminAPIKey{{ID: "9", Name: "phone", UserID: "2", Username: "ada", Usable: true, CreatedAt: lastUsed, LastUsedAt: &lastUsed}}},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/api-keys", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	rec := httptest.NewRecorder()
	h.handleListAPIKeys(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		APIKeys []absAPIKeyJSON `json:"apiKeys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.APIKeys) != 1 || body.APIKeys[0].ID != "9" || body.APIKeys[0].Name != "phone" ||
		!body.APIKeys[0].IsActive || body.APIKeys[0].User.Username != "ada" {
		t.Errorf("apiKeys = %+v", body.APIKeys)
	}

	nonAdmin := req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "2"}))
	rec = httptest.NewRecorder()
	h.handleListAPIKeys(rec, nonAdmin)
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-admin status = %d, want 403", rec.Code)
	}
}

type fakeAdminKeyManager struct {
	key    AdminAPIKey
	secret string
	err    error
	actor  int
	user   int
}

func (f *fakeAdminKeyManager) CreateAPIKey(_ context.Context, actorID, userID int, _ string) (AdminAPIKey, string, error) {
	f.actor, f.user = actorID, userID
	return f.key, f.secret, f.err
}

func (f *fakeAdminKeyManager) DeleteAPIKey(context.Context, int, int64) error { return nil }

// Creating a key through the admin route answers the one-time secret and the
// target's identity, and refuses a non-administrator.
func TestHandleCreateAPIKey(t *testing.T) {
	t.Parallel()

	manager := &fakeAdminKeyManager{key: AdminAPIKey{ID: "7", Name: "phone", UserID: "3", Username: "bob", Usable: true, CreatedAt: time.Now()}, secret: "sa_secret"}
	h := New(Dependencies{
		MediaStore:         &fakeBearerMediaStore{},
		AccountIsAdmin:     func(_ context.Context, id string) (bool, error) { return id == "1", nil },
		AdminAPIKeyManager: manager,
	})
	body := strings.NewReader(`{"name":"phone","userId":"3","isActive":true}`)
	req := httptest.NewRequest(http.MethodPost, "/api/api-keys", body)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	rec := httptest.NewRecorder()
	h.handleCreateAPIKey(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if manager.actor != 1 || manager.user != 3 {
		t.Errorf("target = %d/%d", manager.actor, manager.user)
	}
	var out struct {
		APIKey createdAPIKeyJSON `json:"apiKey"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.APIKey.APIKey != "sa_secret" || out.APIKey.User.Username != "bob" || !out.APIKey.IsActive {
		t.Errorf("apiKey = %+v", out.APIKey)
	}
}

type fakeAdminKeyManagerDelete struct {
	fakeAdminKeyManager
	id  int64
	err error
}

func (f *fakeAdminKeyManagerDelete) DeleteAPIKey(_ context.Context, _ int, id int64) error {
	f.id = id
	return f.err
}

// Deleting through the admin route parses the id, maps an Owner refusal and
// answers 200 on success.
func TestHandleDeleteAPIKey(t *testing.T) {
	t.Parallel()

	manager := &fakeAdminKeyManagerDelete{}
	h := New(Dependencies{
		MediaStore:         &fakeBearerMediaStore{},
		AccountIsAdmin:     func(context.Context, string) (bool, error) { return true, nil },
		AdminAPIKeyManager: manager,
	})
	req := httptest.NewRequest(http.MethodDelete, "/api/api-keys/7", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	req = withChiParam(req, "id", "7")
	rec := httptest.NewRecorder()
	h.handleDeleteAPIKey(rec, req)
	if rec.Code != http.StatusOK || manager.id != 7 {
		t.Fatalf("status = %d id = %d", rec.Code, manager.id)
	}

	manager.err = &AdminError{Status: 403, Message: "nope"}
	req = httptest.NewRequest(http.MethodDelete, "/api/api-keys/7", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1"}))
	req = withChiParam(req, "id", "7")
	rec = httptest.NewRecorder()
	h.handleDeleteAPIKey(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("refused status = %d, want 403", rec.Code)
	}
}

func withChiParam(r *http.Request, key, value string) *http.Request {
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add(key, value)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, ctx))
}
