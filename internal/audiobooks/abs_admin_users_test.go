package audiobooks

import (
	"context"
	"testing"
	"time"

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
