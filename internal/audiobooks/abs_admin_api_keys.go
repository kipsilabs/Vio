package audiobooks

import (
	"context"
	"strconv"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/models"
)

// ABSAdminAPIKeyLister and ABSAdminAccountLister are the repository slices
// the ABS admin key list reads.
type ABSAdminAPIKeyLister interface {
	ListAll(ctx context.Context) ([]*models.APIKeyMetadataWithUser, error)
}

type ABSAdminAccountLister interface {
	List(ctx context.Context) ([]*models.User, error)
}

// ABSAdminAPIKeys lists Silo API keys in Audiobookshelf's shape.
type ABSAdminAPIKeys struct {
	keys  ABSAdminAPIKeyLister
	users ABSAdminAccountLister
}

func NewABSAdminAPIKeys(keys ABSAdminAPIKeyLister, users ABSAdminAccountLister) *ABSAdminAPIKeys {
	return &ABSAdminAPIKeys{keys: keys, users: users}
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
