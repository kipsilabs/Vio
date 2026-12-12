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

// GetAccount returns one account, or a 404 AdminError.
func (a *ABSAdminAccounts) GetAccount(ctx context.Context, userID string) (abs.AdminAccount, error) {
	accounts, err := a.ListAccounts(ctx)
	if err != nil {
		return abs.AdminAccount{}, err
	}
	for _, account := range accounts {
		if account.ID == userID {
			return account, nil
		}
	}
	return abs.AdminAccount{}, &abs.AdminError{Status: 404, Message: "User not found"}
}
