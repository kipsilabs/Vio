package audiobooks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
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
