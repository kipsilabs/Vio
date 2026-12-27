package abs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// fakeSignInStore answers the sign-in reads for the sessions routes.
type fakeSignInStore struct {
	TokenStore
	signIns []SignIn
	endOK   bool
	ended   []int64
}

func (f *fakeSignInStore) ListSignIns(context.Context, string, string, string) ([]SignIn, error) {
	return f.signIns, nil
}

func (f *fakeSignInStore) EndSignIn(_ context.Context, _, _ string, id int64) (bool, error) {
	f.ended = append(f.ended, id)
	return f.endOK, nil
}

// The sessions routes list the caller's sign-ins and end one by id.
func TestMySessions(t *testing.T) {
	t.Parallel()

	now := time.Now()
	store := &fakeSignInStore{
		signIns: []SignIn{
			{ID: 7, CreatedAt: now, UpdatedAt: now, Current: true},
			{ID: 3, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
		},
		endOK: true,
	}
	h := New(Dependencies{MediaStore: noopMediaStore{}, TokenStore: store})
	call := func(method, target, id string, fn http.HandlerFunc) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, ctxAuth{UserID: "1", ProfileID: "p1", JTI: "j1"}))
		if id != "" {
			req = withChiParam(req, "id", id)
		}
		rec := httptest.NewRecorder()
		fn(rec, req)
		return rec
	}

	rec := call(http.MethodGet, "/api/me/sessions", "", h.handleMySessions)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", rec.Code, rec.Body.String())
	}
	var body signInsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Total != 2 || len(body.Sessions) != 2 || body.Sessions[0].ID != 7 || !body.Sessions[0].Current {
		t.Errorf("sessions = %+v", body)
	}

	rec = call(http.MethodDelete, "/api/me/sessions/7", "7", h.handleDeleteMySession)
	if rec.Code != http.StatusOK || len(store.ended) != 1 || store.ended[0] != 7 {
		t.Errorf("delete = %d ended %+v", rec.Code, store.ended)
	}
	store.endOK = false
	if rec := call(http.MethodDelete, "/api/me/sessions/9", "9", h.handleDeleteMySession); rec.Code != http.StatusNotFound {
		t.Errorf("unknown status = %d, want 404", rec.Code)
	}
	if rec := call(http.MethodDelete, "/api/me/sessions/x", "x", h.handleDeleteMySession); rec.Code != http.StatusBadRequest {
		t.Errorf("bad id status = %d, want 400", rec.Code)
	}
}
