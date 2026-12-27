package abs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeBearerMediaStore struct{ MediaStore }

type fakeAPIKeyAuthenticator struct {
	principal Principal
	err       error
}

func (f fakeAPIKeyAuthenticator) AuthenticateAPIKey(context.Context, string) (Principal, error) {
	return f.principal, f.err
}

// A Silo API key bearer signs in through the same middleware as an ABS token,
// and a refused or unavailable authenticator is an unauthorized answer.
func TestBearerAuthAPIKey(t *testing.T) {
	t.Parallel()

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := absAuthFrom(r)
		if !ok {
			t.Fatal("no auth in context")
		}
		_, _ = w.Write([]byte(a.UserID + ":" + a.ProfileID))
	})
	run := func(h *Handler) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/authorize", nil)
		req.Header.Set("Authorization", "Bearer sa_test")
		rec := httptest.NewRecorder()
		h.bearerAuth(next).ServeHTTP(rec, req)
		return rec
	}

	h := New(Dependencies{MediaStore: &fakeBearerMediaStore{}, APIKeys: fakeAPIKeyAuthenticator{principal: Principal{UserID: "7", ProfileID: "p-owner", APIKeyID: 4}}})
	if rec := run(h); rec.Code != http.StatusOK || rec.Body.String() != "7:p-owner" {
		t.Errorf("accepted key = %d %q", rec.Code, rec.Body.String())
	}
	refused := New(Dependencies{MediaStore: &fakeBearerMediaStore{}, APIKeys: fakeAPIKeyAuthenticator{err: ErrAPIKeyRefused}})
	if rec := run(refused); rec.Code != http.StatusUnauthorized {
		t.Errorf("refused key = %d, want 401", rec.Code)
	}
	unavailable := New(Dependencies{MediaStore: &fakeBearerMediaStore{}, APIKeys: fakeAPIKeyAuthenticator{err: errors.New("db down")}})
	if rec := run(unavailable); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("failed key check = %d, want 503", rec.Code)
	}
	if rec := run(New(Dependencies{MediaStore: &fakeBearerMediaStore{}})); rec.Code != http.StatusUnauthorized {
		t.Errorf("no authenticator = %d, want 401", rec.Code)
	}
}
