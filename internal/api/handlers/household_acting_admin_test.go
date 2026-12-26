package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/access"
	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// actingAdminHousehold is an admin account's household: profile-1 is the
// primary (with primaryPIN when set), kid carries a rating ceiling and library
// restrictions, and alex is PIN-protected.
func actingAdminHousehold(t *testing.T, primaryPIN string) userstore.UserStore {
	t.Helper()
	ctx := context.Background()
	store := newProfileTestStore(t)
	rating := "PG"
	restricted := true
	for _, p := range []userstore.Profile{{ID: "kid", Name: "Kiddo"}, {ID: "alex", Name: "Alex"}} {
		if err := store.CreateProfile(ctx, p); err != nil {
			t.Fatalf("create %s: %v", p.ID, err)
		}
	}
	if err := store.UpdateProfile(ctx, "kid", userstore.UpdateProfileInput{
		MaxContentRating: &rating, LibraryRestrictionsEnabled: &restricted,
	}); err != nil {
		t.Fatalf("limit kid: %v", err)
	}
	pin := "4321"
	if err := store.UpdateProfile(ctx, "alex", userstore.UpdateProfileInput{PINHash: storedPIN(t, pin)}); err != nil {
		t.Fatalf("lock alex: %v", err)
	}
	if primaryPIN != "" {
		if err := store.UpdateProfile(ctx, "profile-1", userstore.UpdateProfileInput{PINHash: storedPIN(t, primaryPIN)}); err != nil {
			t.Fatalf("lock primary: %v", err)
		}
	}
	return store
}

func actingAdminProfileHandler(store userstore.UserStore) *ProfileHandler {
	handler := NewProfileHandler(testUserStoreProvider{store: store})
	handler.UserRepo = testProfileUserRepo{user: &models.User{ID: 1, Role: models.RoleAdmin, MaxProfiles: new(10)}}
	handler.ProfileTokens = access.NewProfileTokenService("test-secret-value-at-least-32-chars", time.Minute)
	return handler
}

// actingAdminSession is the admin account's login session sess-1 acting as
// profileID.
func actingAdminSession(profileID string) context.Context {
	ctx := apimw.SetClaims(context.Background(), &auth.Claims{UserID: 1, Role: models.RoleAdmin, TokenType: auth.TokenTypeAccess, SessionID: "sess-1"})
	if profileID != "" {
		ctx = apimw.SetProfileID(ctx, profileID)
	}
	return ctx
}

// TestProfileManagement_AdminAccountChildProfileIsRefused reproduces the
// bypass: on an admin account, a child profile could lift its own limits,
// clear another profile's PIN, and add or delete profiles, because the
// household check let the account's admin role stand in for the primary
// profile. It is now refused exactly as on a regular account.
func TestProfileManagement_AdminAccountChildProfileIsRefused(t *testing.T) {
	update := func(id string, req ProfileUpdateRequest) func(*ProfileHandler) error {
		return func(h *ProfileHandler) error {
			_, err := h.UpdateProfile(actingAdminSession("kid"), ProfileUpdateCommand{
				UserID: 1, ProfileID: id, ActiveProfileID: "kid", Request: req, VerifyProfile: noProfileVerification,
			})
			return err
		}
		if token != "" {
			req.Header.Set("X-Profile-Token", token)
		}
		rec := httptest.NewRecorder()
		h.HandleCreateAPIKey(rec, req)
		return rec, keys
	}

	for _, tc := range []struct {
		name, profileID string
		primaryPIN      string
		want            int
	}{
		{"child profile", "kid", "", http.StatusForbidden},
		{"PIN-locked sibling", "alex", "", http.StatusForbidden},
		{"profile-less on a restricted household", "", "", http.StatusForbidden},
		{"PIN-locked primary without a token", "profile-1", "1234", http.StatusForbidden},
		{"primary without a PIN", "profile-1", "", http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, keys := create(t, actingAdminHousehold(t, tc.primaryPIN), tc.profileID, "")
			if rec.Code != tc.want || keys.created != (tc.want == http.StatusCreated) {
				t.Fatalf("status = %d created = %v, want %d: %s", rec.Code, keys.created, tc.want, rec.Body.String())
			}
		})
	}

	t.Run("PIN-locked primary with a token", func(t *testing.T) {
		token, _, err := tokens.Mint(access.ProfileTokenClaims{UserID: 1, SessionID: "sess-1", ProfileID: "profile-1"})
		if err != nil {
			t.Fatalf("mint token: %v", err)
		}
		if rec, _ := create(t, actingAdminHousehold(t, "1234"), "profile-1", token); rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("profile-less on an unrestricted household", func(t *testing.T) {
		if rec, _ := create(t, newProfileTestStore(t), "", ""); rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("fails closed without stores", func(t *testing.T) {
		keys := &fakeAPIKeyStore{}
		h := NewAPIKeyHandler(keys)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys", strings.NewReader(`{"label":"ci"}`))
		req = req.WithContext(apimw.SetClaims(req.Context(), &auth.Claims{UserID: 1, Role: models.RoleAdmin, TokenType: auth.TokenTypeAccess, SessionID: "sess-1"}))
		rec := httptest.NewRecorder()
		h.HandleCreateAPIKey(rec, req)
		if rec.Code != http.StatusForbidden || keys.created {
			t.Fatalf("status = %d created = %v, want 403", rec.Code, keys.created)
		}
	})
}
