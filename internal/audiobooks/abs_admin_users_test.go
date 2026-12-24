package audiobooks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
)

// Accounts are reported oldest first with their ABS authority.
func TestABSAdminAccountsList(t *testing.T) {
	t.Parallel()

	now := time.Now()
	users := fakeAdminUserList{users: []*models.User{
		{ID: 2, Username: "kid", CreatedAt: now},
		{ID: 1, Username: "owner", IsOwner: true, CreatedAt: now.Add(-time.Hour)},
		{ID: 3, Username: "admin", Role: models.RoleAdmin, CreatedAt: now.Add(time.Hour)},
	}}
	accounts, err := NewABSAdminAccounts(users).ListAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 3 || accounts[0].Username != "owner" || accounts[1].Username != "kid" || accounts[2].Username != "admin" {
		t.Fatalf("accounts = %+v", accounts)
	}
	if !accounts[0].Owner || accounts[2].Admin == false || accounts[1].Admin || accounts[1].Owner {
		t.Errorf("authority = %+v / %+v / %+v", accounts[0], accounts[1], accounts[2])
	}
}

// GetAccount returns one account and a 404 for an unknown id.
func TestABSAdminAccountsGet(t *testing.T) {
	t.Parallel()

	svc := NewABSAdminAccounts(fakeAdminUserList{users: []*models.User{{ID: 2, Username: "kid"}}})
	account, err := svc.GetAccount(context.Background(), "2")
	if err != nil || account.Username != "kid" {
		t.Fatalf("account = %+v err = %v", account, err)
	}
	var adminErr *abs.AdminError
	if _, err := svc.GetAccount(context.Background(), "9"); !errors.As(err, &adminErr) || adminErr.Status != 404 {
		t.Fatalf("missing account err = %v, want 404", err)
	}
}

type fakeAdminAccountCreator struct {
	id        int
	updatedID int
	input     auth.CreateAccountInput
	update    models.UpdateUserInput
	actor     int
	err       error
}

func (f *fakeAdminAccountCreator) DeleteAdminAccount(context.Context, int, int64, int64) error {
	return f.err
}

func (f *fakeAdminAccountCreator) UpdateAdminAccount(_ context.Context, id int, _, _ int64, input models.UpdateUserInput) (int64, error) {
	f.updatedID, f.update = id, input
	return int64(id), f.err
}

func (f *fakeAdminAccountCreator) CreateAdminAccount(ctx context.Context, input auth.CreateAccountInput) (int, error) {
	f.input = input
	if claims := auth.ClaimsFromContext(ctx); claims != nil {
		f.actor = claims.UserID
	}
	return f.id, f.err
}

// CreateAccount maps the ABS body to Silo's account input and returns the new
// account.
func TestABSAdminAccountsCreate(t *testing.T) {
	t.Parallel()

	creator := &fakeAdminAccountCreator{id: 6}
	users := fakeAdminUserList{users: []*models.User{{ID: 6, Username: "ada", Role: models.RoleAdmin, Enabled: true}}}
	svc := NewABSAdminAccounts(users).SetCreator(creator)
	acct, err := svc.CreateAccount(context.Background(), "1", abs.NewAccount{
		Username: "ada", Email: "ada@example.com", Password: "correct horse", Admin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if creator.actor != 1 || creator.input.User.Username != "ada" || creator.input.User.Role != models.RoleAdmin ||
		creator.input.User.Email != "ada@example.com" || !creator.input.DefaultProfile.Enabled {
		t.Errorf("creator = actor %d input %+v", creator.actor, creator.input)
	}
	if acct.ID != "6" || acct.Username != "ada" || !acct.Admin {
		t.Errorf("account = %+v", acct)
	}
}

// DeleteAccount maps the target and the service's Owner refusal.
func TestABSAdminAccountsDelete(t *testing.T) {
	t.Parallel()

	creator := &fakeAdminAccountCreator{err: auth.ErrOwnerProtected}
	svc := NewABSAdminAccounts(fakeAdminUserList{}).SetCreator(creator)
	var adminErr *abs.AdminError
	if err := svc.DeleteAccount(context.Background(), "1", "5"); !errors.As(err, &adminErr) || adminErr.Status != 403 {
		t.Fatalf("refusal = %v, want 403", err)
	}
}

// UpdateAccount maps the ABS change onto Silo's account input.
func TestABSAdminAccountsUpdate(t *testing.T) {
	t.Parallel()

	creator := &fakeAdminAccountCreator{}
	svc := NewABSAdminAccounts(fakeAdminUserList{users: []*models.User{{ID: 2, Username: "kid"}}}).SetCreator(creator)
	username, email := "kiddo", "kid@example.com"
	admin, enabled := false, false
	if err := svc.UpdateAccount(context.Background(), "1", "2", abs.AccountUpdate{
		Username: &username, Email: &email, Admin: &admin, Enabled: &enabled,
	}); err != nil {
		t.Fatal(err)
	}
	update := creator.update
	if creator.updatedID != 2 || update.Username == nil || *update.Username != "kiddo" ||
		update.Email == nil || *update.Email != "kid@example.com" ||
		update.Role == nil || *update.Role != models.RoleUser ||
		update.Enabled == nil || *update.Enabled {
		t.Errorf("update = %+v", update)
	}
}
