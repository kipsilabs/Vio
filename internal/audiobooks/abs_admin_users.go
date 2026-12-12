package audiobooks

import (
	"context"
	"errors"
	"sort"
	"strconv"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// Refusals shared by the ABS admin account and key adapters.
const (
	adminAccountNotFoundMessage = "Account not found"
	adminUserNotFoundMessage    = "User not found"
	adminOwnerRefusalMessage    = "Only the server owner can change this account"
)

// ABSAdminAccounts lists Silo accounts in Audiobookshelf's shape.
type ABSAdminAccounts struct {
	users   ABSAdminAccountLister
	creator ABSAdminAccountCreator
	stores  userstore.UserStoreProvider
}

// ABSAdminAccountCreator creates, updates and deletes accounts through
// Silo's account administration. *handlers.AdminHandler implements it through
// the adapter in cmd/silo.
type ABSAdminAccountCreator interface {
	CreateAdminAccount(ctx context.Context, input auth.CreateAccountInput) (int, error)
	UpdateAdminAccount(ctx context.Context, id int, revision, groupRevision int64, input models.UpdateUserInput) (int64, error)
	DeleteAdminAccount(ctx context.Context, id int, revision, groupRevision int64) error
}

func NewABSAdminAccounts(users ABSAdminAccountLister) *ABSAdminAccounts {
	return &ABSAdminAccounts{users: users}
}

// SetCreator wires account creation.
func (a *ABSAdminAccounts) SetCreator(creator ABSAdminAccountCreator) *ABSAdminAccounts {
	a.creator = creator
	return a
}

// SetUserStores wires the profile lookup the account activity routes need.
func (a *ABSAdminAccounts) SetUserStores(stores userstore.UserStoreProvider) *ABSAdminAccounts {
	a.stores = stores
	return a
}

// PrimaryProfileID returns the account's primary profile, or "" for an
// account that has none.
func (a *ABSAdminAccounts) PrimaryProfileID(ctx context.Context, userID string) (string, error) {
	if a.stores == nil {
		return "", errors.New("profile lookup is not configured")
	}
	id, err := strconv.Atoi(userID)
	if err != nil || id <= 0 {
		return "", &abs.AdminError{Status: 404, Message: adminUserNotFoundMessage}
	}
	store, err := a.stores.ForUser(ctx, id)
	if err != nil {
		return "", err
	}
	profiles, err := store.ListProfiles(ctx)
	if err != nil {
		return "", err
	}
	for _, profile := range profiles {
		if profile.IsPrimary {
			return profile.ID, nil
		}
	}
	return "", nil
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

// CreateAccount creates a login account as actorID and returns it.
func (a *ABSAdminAccounts) CreateAccount(ctx context.Context, actorID string, in abs.NewAccount) (abs.AdminAccount, error) {
	if a.creator == nil {
		return abs.AdminAccount{}, errors.New("account creation is not configured")
	}
	actor, err := strconv.Atoi(actorID)
	if err != nil || actor <= 0 {
		return abs.AdminAccount{}, &abs.AdminError{Status: 401, Message: adminAccountNotFoundMessage}
	}
	ctx = auth.WithClaims(ctx, &auth.Claims{UserID: actor, TokenType: auth.TokenTypeAccess})
	role := models.RoleUser
	if in.Admin {
		role = models.RoleAdmin
	}
	id, err := a.creator.CreateAdminAccount(ctx, auth.CreateAccountInput{
		User: models.CreateUserInput{
			Username:        in.Username,
			Email:           in.Email,
			Password:        in.Password,
			Role:            role,
			LibraryIDs:      in.LibraryIDs,
			DownloadAllowed: in.DownloadAllowed,
		},
		DefaultProfile: auth.DefaultProfileOptions{Enabled: true, Name: in.Username},
	})
	if err != nil {
		return abs.AdminAccount{}, absAdminError(err)
	}
	return a.GetAccount(ctx, strconv.Itoa(id))
}

// DeleteAccount deletes a login account as actorID.
func (a *ABSAdminAccounts) DeleteAccount(ctx context.Context, actorID, userID string) error {
	if a.creator == nil {
		return errors.New("account deletion is not configured")
	}
	actor, err := strconv.Atoi(actorID)
	if err != nil || actor <= 0 {
		return &abs.AdminError{Status: 401, Message: adminAccountNotFoundMessage}
	}
	id, err := strconv.Atoi(userID)
	if err != nil || id <= 0 {
		return &abs.AdminError{Status: 404, Message: "User not found"}
	}
	ctx = auth.WithClaims(ctx, &auth.Claims{UserID: actor, TokenType: auth.TokenTypeAccess})
	return absAdminError(a.creator.DeleteAdminAccount(ctx, id, -1, -1))
}

// UpdateAccount applies in to one account as actorID.
func (a *ABSAdminAccounts) UpdateAccount(ctx context.Context, actorID, userID string, in abs.AccountUpdate) error {
	if a.creator == nil {
		return errors.New("account administration is not configured")
	}
	actor, err := strconv.Atoi(actorID)
	if err != nil || actor <= 0 {
		return &abs.AdminError{Status: 401, Message: adminAccountNotFoundMessage}
	}
	id, err := strconv.Atoi(userID)
	if err != nil || id <= 0 {
		return &abs.AdminError{Status: 404, Message: "User not found"}
	}
	update := models.UpdateUserInput{
		Username: in.Username,
		Email:    in.Email,
		Password: in.Password,
		Enabled:  in.Enabled,
	}
	if in.Admin != nil {
		role := models.RoleUser
		if *in.Admin {
			role = models.RoleAdmin
		}
		update.Role = &role
	}
	ctx = auth.WithClaims(ctx, &auth.Claims{UserID: actor, TokenType: auth.TokenTypeAccess})
	_, err = a.creator.UpdateAdminAccount(ctx, id, -1, -1, update)
	return absAdminError(err)
}

// absAdminError maps an account-administration error onto the ABS admin
// surface: Silo's Owner rules are a refusal, a missing account is 404, and a
// handler status is carried through.
func absAdminError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, auth.ErrOwnerProtected), errors.Is(err, auth.ErrAdminProtected):
		return &abs.AdminError{Status: 403, Message: adminOwnerRefusalMessage}
	case errors.Is(err, auth.ErrNotFound):
		return &abs.AdminError{Status: 404, Message: "User not found"}
	}
	var statusErr interface {
		AdminStatus() (int, string)
	}
	if errors.As(err, &statusErr) {
		status, message := statusErr.AdminStatus()
		return &abs.AdminError{Status: status, Message: message}
	}
	return err
}
