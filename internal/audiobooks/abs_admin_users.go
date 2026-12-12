package audiobooks

import (
	"context"
	"sort"
	"strconv"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/models"
)

// ABSAdminAccounts lists Silo accounts in Audiobookshelf's shape.
type ABSAdminAccounts struct {
	users ABSAdminAccountLister
}

func NewABSAdminAccounts(users ABSAdminAccountLister) *ABSAdminAccounts {
	return &ABSAdminAccounts{users: users}
}

// ListAccounts returns every account, oldest first.
func (a *ABSAdminAccounts) ListAccounts(ctx context.Context) ([]abs.AdminAccount, error) {
	users, err := a.users.List(ctx)
	if err != nil {
		return nil, err
	}
	accounts := make([]abs.AdminAccount, 0, len(users))
	for _, user := range users {
		if user == nil {
			continue
		}
		accounts = append(accounts, abs.AdminAccount{
			ID:        strconv.Itoa(user.ID),
			Username:  user.Username,
			Email:     user.Email,
			Admin:     user.Role == models.RoleAdmin,
			Owner:     user.IsOwner,
			Enabled:   user.Enabled,
			CreatedAt: user.CreatedAt,
		})
	}
	sort.SliceStable(accounts, func(i, j int) bool { return accounts[i].CreatedAt.Before(accounts[j].CreatedAt) })
	return accounts, nil
}
