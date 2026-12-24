package abs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakePasswordChanger struct {
	userID        int
	current, next string
	err           error
}

func (f *fakePasswordChanger) ChangePassword(_ context.Context, userID int, _, current, next string) error {
	f.userID, f.current, f.next = userID, current, next
	return f.err
}

// The self-service password change runs for the account's primary profile with
// a session token, and refuses a wrong password, another profile and an API key.
func TestChangePassword(t *testing.T) {
	t.Parallel()

	changer := &fakePasswordChanger{}
	h := New(Dependencies{
		MediaStore:      noopMediaStore{},
		AdminAccounts:   activityAccounts{acct: AdminAccount{ID: "1", Username: "ada"}, primary: "p1"},
		PasswordChanger: changer,
	})
	call := func(a ctxAuth, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/me/password", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, a))
		rec := httptest.NewRecorder()
		h.handleChangePassword(rec, req)
		return rec
	}
	session := ctxAuth{UserID: "1", ProfileID: "p1", JTI: "j1"}

	rec := call(session, `{"password":"old","newPassword":"new"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if changer.userID != 1 || changer.current != "old" || changer.next != "new" {
		t.Errorf("change = %+v", changer)
	}

	changer.err = ErrPasswordRefused
	if rec := call(session, `{"password":"wrong","newPassword":"new"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("refused status = %d, want 400", rec.Code)
	}
	changer.err = nil

	if rec := call(ctxAuth{UserID: "1", ProfileID: "kid", JTI: "j1"}, `{"password":"a","newPassword":"b"}`); rec.Code != http.StatusForbidden {
		t.Errorf("household profile status = %d, want 403", rec.Code)
	}
	if rec := call(ctxAuth{UserID: "1", ProfileID: "p1", JTI: "j1", APIKeyID: 7}, `{"password":"a","newPassword":"b"}`); rec.Code != http.StatusForbidden {
		t.Errorf("api key status = %d, want 403", rec.Code)
	}
	if rec := call(ctxAuth{UserID: "1", ProfileID: "p1"}, `{"password":"a","newPassword":"b"}`); rec.Code != http.StatusForbidden {
		t.Errorf("no session status = %d, want 403", rec.Code)
	}
	if rec := call(session, `{"password":"a"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("missing new password status = %d, want 400", rec.Code)
	}
}
