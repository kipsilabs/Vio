package audiobooks

import (
	"context"
	"errors"
	"strconv"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
)

// ABSAdminAPIKeyLister and ABSAdminAccountLister are the repository slices
// the ABS admin key list reads.
type ABSAdminAPIKeyLister interface {
	ListAll(ctx context.Context) ([]*models.APIKeyMetadataWithUser, error)
}

type ABSAdminAPIKeyCreator interface {
	CreateAsActor(ctx context.Context, actorID, userID int, label string, scopes []string) (*models.APIKey, error)
}

type ABSAdminAPIKeyDeleter interface {
	GetMetadataByID(ctx context.Context, id int64) (*models.APIKeyMetadata, error)
	DeleteByAdmin(ctx context.Context, id int64) error
}

type ABSAdminAccountLister interface {
	List(ctx context.Context) ([]*models.User, error)
}

// ABSAdminAPIKeys lists Silo API keys in Audiobookshelf's shape.
type ABSAdminAPIKeys struct {
	keys    ABSAdminAPIKeyLister
	creator ABSAdminAPIKeyCreator
	deleter ABSAdminAPIKeyDeleter
	users   ABSAdminAccountLister
}

func NewABSAdminAPIKeys(keys ABSAdminAPIKeyLister, creator ABSAdminAPIKeyCreator, users ABSAdminAccountLister) *ABSAdminAPIKeys {
	return &ABSAdminAPIKeys{keys: keys, creator: creator, users: users}
}

// SetDeleter wires the key deletion repository.
func (a *ABSAdminAPIKeys) SetDeleter(d ABSAdminAPIKeyDeleter) *ABSAdminAPIKeys {
	a.deleter = d
	return a
}

// ListAPIKeys returns every key, newest first. A key is usable on the ABS
// listener only when it is unscoped and not bound to a profile.
func (a *ABSAdminAPIKeys) ListAPIKeys(ctx context.Context) ([]abs.AdminAPIKey, error) {
	keys, err := a.keys.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	users, err := a.users.List(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[int]*models.User, len(users))
	for _, user := range users {
		byID[user.ID] = user
	}
	out := make([]abs.AdminAPIKey, 0, len(keys))
	for _, key := range keys {
		item := abs.AdminAPIKey{
			ID:         strconv.FormatInt(key.ID, 10),
			Name:       key.Label,
			UserID:     strconv.Itoa(key.UserID),
			Username:   key.Username,
			Usable:     len(key.Scopes) == 0 && key.ProfileID == "",
			CreatedAt:  key.CreatedAt,
			LastUsedAt: key.LastUsedAt,
		}
		if user := byID[key.UserID]; user != nil {
			item.UserAdmin = user.Role == models.RoleAdmin
			item.UserOwner = user.IsOwner
		}
		out = append(out, item)
	}
	return out, nil
}

// CreateAPIKey mints an unscoped account key for userID, applying Silo's
// Owner rules, and returns it with its secret.
func (a *ABSAdminAPIKeys) CreateAPIKey(ctx context.Context, actorID, userID int, name string) (abs.AdminAPIKey, string, error) {
	key, err := a.creator.CreateAsActor(ctx, actorID, userID, name, nil)
	switch {
	case errors.Is(err, auth.ErrOwnerProtected), errors.Is(err, auth.ErrAdminProtected):
		return abs.AdminAPIKey{}, "", &abs.AdminError{Status: 403, Message: "Only the server owner can change this account"}
	case errors.Is(err, auth.ErrNotFound):
		return abs.AdminAPIKey{}, "", &abs.AdminError{Status: 400, Message: "Account not found"}
	case err != nil:
		return abs.AdminAPIKey{}, "", err
	}
	out := abs.AdminAPIKey{
		ID: strconv.FormatInt(key.ID, 10), Name: key.Label, UserID: strconv.Itoa(key.UserID),
		Usable: true, CreatedAt: key.CreatedAt,
	}
	users, listErr := a.users.List(ctx)
	if listErr == nil {
		for _, user := range users {
			if user.ID == key.UserID {
				out.Username = user.Username
				out.UserAdmin = user.Role == models.RoleAdmin
				out.UserOwner = user.IsOwner
				break
			}
		}
	}
	return out, key.Key, nil
}

// keyLookupNotFoundMessage is the deletion refusal for an unknown key.
const keyLookupNotFoundMessage = "API key not found"

// DeleteAPIKey deletes one key after applying Silo's Owner rules to the
// account that owns it.
func (a *ABSAdminAPIKeys) DeleteAPIKey(ctx context.Context, actorID int, id int64) error {
	if a.deleter == nil {
		return errors.New("api key deletion is not configured")
	}
	key, err := a.deleter.GetMetadataByID(ctx, id)
	if errors.Is(err, auth.ErrNotFound) {
		return &abs.AdminError{Status: 404, Message: keyLookupNotFoundMessage}
	}
	if err != nil {
		return err
	}
	users, err := a.users.List(ctx)
	if err != nil {
		return err
	}
	var actor, target *models.User
	for _, user := range users {
		if user.ID == actorID {
			actor = user
		}
		if user.ID == key.UserID {
			target = user
		}
	}
	if actor == nil {
		return &abs.AdminError{Status: 401, Message: "Account not found"}
	}
	if target == nil {
		return &abs.AdminError{Status: 404, Message: keyLookupNotFoundMessage}
	}
	switch err := auth.CheckOwnerTarget(auth.OwnerActor{ID: actor.ID, IsOwner: actor.IsOwner}, target); {
	case errors.Is(err, auth.ErrOwnerProtected), errors.Is(err, auth.ErrAdminProtected):
		return &abs.AdminError{Status: 403, Message: "Only the server owner can change this account"}
	case err != nil:
		return err
	}
	if err := a.deleter.DeleteByAdmin(ctx, id); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			return &abs.AdminError{Status: 404, Message: keyLookupNotFoundMessage}
		}
		return err
	}
	return nil
}
