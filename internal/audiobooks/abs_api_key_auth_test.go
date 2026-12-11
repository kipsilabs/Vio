package audiobooks

import (
	"context"
	"errors"
	"testing"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

type fakeABSKeyValidator struct {
	key      *models.APIKey
	err      error
	lastUsed int64
}

func (f *fakeABSKeyValidator) GetByKey(context.Context, string) (*models.APIKey, error) {
	return f.key, f.err
}
func (f *fakeABSKeyValidator) UpdateLastUsed(_ context.Context, id int64) error {
	f.lastUsed = id
	return nil
}

type fakeABSKeyUsers struct {
	user *models.User
	err  error
}

func (f fakeABSKeyUsers) GetByID(context.Context, int) (*models.User, error) { return f.user, f.err }

type fakeABSKeyStore struct {
	userstore.UserStore
	profiles []userstore.Profile
}

func (f fakeABSKeyStore) ListProfiles(context.Context) ([]userstore.Profile, error) {
	return f.profiles, nil
}

type fakeABSKeyStores struct{ store userstore.UserStore }

func (f fakeABSKeyStores) ForUser(context.Context, int) (userstore.UserStore, error) {
	return f.store, nil
}
func (fakeABSKeyStores) Close() error { return nil }

func newTestABSKeyAuth(key *models.APIKey, user *models.User, err error) (*ABSAPIKeyAuthenticator, *fakeABSKeyValidator) {
	validator := &fakeABSKeyValidator{key: key, err: err}
	stores := fakeABSKeyStores{store: fakeABSKeyStore{profiles: []userstore.Profile{
		{ID: "kids"}, {ID: "p-owner", IsPrimary: true},
	}}}
	return NewABSAPIKeyAuthenticator(validator, fakeABSKeyUsers{user: user}, stores), validator
}

// An unscoped account key signs in as the account's primary profile; scoped,
// profile-bound, unknown keys and disabled accounts are refused.
func TestABSAPIKeyAuthenticator(t *testing.T) {
	t.Parallel()

	key := &models.APIKey{ID: 5, UserID: 9}
	user := &models.User{ID: 9, Username: "Ada", Enabled: true}
	authn, validator := newTestABSKeyAuth(key, user, nil)
	principal, err := authn.AuthenticateAPIKey(context.Background(), "sa_test")
	if err != nil {
		t.Fatal(err)
	}
	if principal.UserID != "9" || principal.ProfileID != "p-owner" || principal.APIKeyID != 5 || principal.DisplayName != "Ada" {
		t.Errorf("principal = %+v", principal)
	}
	if validator.lastUsed != 5 {
		t.Errorf("last used = %d, want 5", validator.lastUsed)
	}

	refusals := []struct {
		name string
		key  *models.APIKey
		user *models.User
		err  error
	}{
		{"scoped key", &models.APIKey{ID: 5, UserID: 9, Scopes: []string{auth.ScopeAdminUsers}}, user, nil},
		{"profile-bound key", &models.APIKey{ID: 5, UserID: 9, ProfileID: "kids"}, user, nil},
		{"unknown key", nil, user, auth.ErrAPIKeyNotFound},
		{"disabled account", key, &models.User{ID: 9, Enabled: false}, nil},
		{"missing account", key, nil, nil},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			authn, _ := newTestABSKeyAuth(tc.key, tc.user, tc.err)
			if _, err := authn.AuthenticateAPIKey(context.Background(), "sa_test"); !errors.Is(err, abs.ErrAPIKeyRefused) {
				t.Fatalf("err = %v, want ErrAPIKeyRefused", err)
			}
		})
	}
}
