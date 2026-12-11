package audiobooks

import (
	"context"
	"errors"
	"strconv"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// ABSAPIKeyValidator and ABSAPIKeyUserLoader are the slices of the auth
// repositories the ABS API-key authenticator reads.
type ABSAPIKeyValidator interface {
	GetByKey(ctx context.Context, key string) (*models.APIKey, error)
	UpdateLastUsed(ctx context.Context, id int64) error
}

type ABSAPIKeyUserLoader interface {
	GetByID(ctx context.Context, id int) (*models.User, error)
}

// ABSAPIKeyAuthenticator lets an unscoped Silo account key sign in to the
// Audiobookshelf-compatible listener, as AudioBooth's API-key sign-in expects.
// The key acts as its account's primary profile without that profile's PIN.
type ABSAPIKeyAuthenticator struct {
	keys   ABSAPIKeyValidator
	users  ABSAPIKeyUserLoader
	stores userstore.UserStoreProvider
}

func NewABSAPIKeyAuthenticator(keys ABSAPIKeyValidator, users ABSAPIKeyUserLoader, stores userstore.UserStoreProvider) *ABSAPIKeyAuthenticator {
	return &ABSAPIKeyAuthenticator{keys: keys, users: users, stores: stores}
}

// AuthenticateAPIKey resolves the account and primary profile an unscoped
// account key acts as. Scoped and profile-bound keys, unknown keys and
// disabled accounts are refused, as no API-key scope admits an
// Audiobookshelf-compatible route.
func (a *ABSAPIKeyAuthenticator) AuthenticateAPIKey(ctx context.Context, raw string) (abs.Principal, error) {
	key, err := a.keys.GetByKey(ctx, raw)
	if errors.Is(err, auth.ErrAPIKeyNotFound) {
		return abs.Principal{}, abs.ErrAPIKeyRefused
	}
	if err != nil {
		return abs.Principal{}, err
	}
	if len(key.Scopes) > 0 || key.ProfileID != "" {
		return abs.Principal{}, abs.ErrAPIKeyRefused
	}
	user, err := a.users.GetByID(ctx, key.UserID)
	if errors.Is(err, auth.ErrNotFound) {
		return abs.Principal{}, abs.ErrAPIKeyRefused
	}
	if err != nil {
		return abs.Principal{}, err
	}
	if user == nil || !user.Enabled {
		return abs.Principal{}, abs.ErrAPIKeyRefused
	}
	store, err := a.stores.ForUser(ctx, key.UserID)
	if err != nil {
		return abs.Principal{}, err
	}
	profiles, err := store.ListProfiles(ctx)
	if err != nil {
		return abs.Principal{}, err
	}
	primaryID := ""
	for _, profile := range profiles {
		if profile.IsPrimary {
			primaryID = profile.ID
			break
		}
	}
	_ = a.keys.UpdateLastUsed(ctx, key.ID)
	return abs.Principal{
		UserID:      strconv.Itoa(key.UserID),
		ProfileID:   primaryID,
		DisplayName: user.Username,
		APIKeyID:    key.ID,
	}, nil
}
