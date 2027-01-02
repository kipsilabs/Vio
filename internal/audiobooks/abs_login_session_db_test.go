package audiobooks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/userstore"
	"github.com/Silo-Server/silo-server/internal/userstore/pgstore"
)

// TestABSRefusedSignInLeavesNoLoginSessionDB: a sign-in refused for its
// profile or PIN, after the password matched, leaves no login session behind.
// Neither does one on a server that can't store its signing key.
func TestABSRefusedSignInLeavesNoLoginSessionDB(t *testing.T) {
	pool, users, user := absTestAccount(t)
	ctx := t.Context()
	sessions := auth.NewSessionRepository(pool)
	svc := auth.NewService(auth.NewLocalProvider(users, sessions), auth.NewJWTService("abs-signout-test-jwt-secret-0123456789", time.Minute, time.Hour),
		sessions, users, nil, nil, nil)
	stores := pgstore.NewPostgresProvider(pool)
	userStore, err := stores.ForUser(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	pinHash, err := bcrypt.GenerateFromPassword([]byte("4321"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := userStore.CreateProfile(ctx, userstore.Profile{ID: uuid.NewString(), Name: "Parent", PINHash: string(pinHash), IsPrimary: true}); err != nil {
		t.Fatal(err)
	}
	validator := &SiloCredValidator{Auth: svc, Pool: pool, Stores: stores}
	live := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth_sessions WHERE user_id = $1 AND revoked_at IS NULL`, user.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tc := range []struct {
		name, username, password string
		want                     error
	}{
		{"unknown profile", user.Username + "#nobody", absTestPassword, auth.ErrInvalidCredentials},
		{"no PIN", user.Username + "#Parent", absTestPassword, abs.ErrProfilePINRequired},
		{"wrong PIN", user.Username + "#Parent", absTestPassword + "#0000", abs.ErrProfilePINIncorrect},
	} {
		if _, err := validator.Validate(ctx, tc.username, tc.password); !errors.Is(err, tc.want) {
			t.Errorf("%s: err %v, want %v", tc.name, err, tc.want)
		}
		if n := live(); n != 0 {
			t.Errorf("%s: %d live login sessions left, want none", tc.name, n)
		}
	}
	router := chi.NewRouter()
	abs.New(abs.Dependencies{
		MediaStore:    &ABSMediaStore{},
		TokenStore:    &ABSSessionStore{Pool: pool},
		CredValidator: validator,
		Config:        &ABSConfigProvider{Settings: refusingSettingsStore{err: errors.New("settings are read-only")}},
	}).Mount(router)
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, user.Username+"#Parent", absTestPassword+"#4321")))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("no signing key: status %d, want 500", rec.Code)
	}
	if n := live(); n != 0 {
		t.Errorf("no signing key: %d live login sessions left, want none", n)
	}
	if _, err := validator.Validate(ctx, user.Username+"#Parent", absTestPassword+"#4321"); err != nil {
		t.Fatalf("right PIN: %v", err)
	}
	if n := live(); n != 1 {
		t.Errorf("right PIN: %d live login sessions, want 1", n)
	}
}
