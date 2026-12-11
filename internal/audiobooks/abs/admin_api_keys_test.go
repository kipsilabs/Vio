package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
