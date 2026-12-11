package audiobooks

import (
	"context"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

type fakeAdminKeyList struct {
	keys []*models.APIKeyMetadataWithUser
}

func (f fakeAdminKeyList) ListAll(context.Context) ([]*models.APIKeyMetadataWithUser, error) {
	return f.keys, nil
}

type fakeAdminUserList struct {
	users []*models.User
}

func (f fakeAdminUserList) List(context.Context) ([]*models.User, error) { return f.users, nil }

type fakeAdminKeyCreator struct {
	key   *models.APIKey
	actor int
	user  int
	name  string
	err   error
}

func (f *fakeAdminKeyCreator) CreateAsActor(_ context.Context, actorID, userID int, label string, _ []string) (*models.APIKey, error) {
	f.actor, f.user, f.name = actorID, userID, label
	return f.key, f.err
}

// A key is usable on the ABS listener only when it is unscoped and not bound
// to a profile; the account's role decides its ABS type.
func TestABSAdminAPIKeysList(t *testing.T) {
	t.Parallel()

	keys := []*models.APIKeyMetadataWithUser{
		{APIKeyMetadata: models.APIKeyMetadata{ID: 1, UserID: 2, Label: "account"}, Username: "ada"},
		{APIKeyMetadata: models.APIKeyMetadata{ID: 2, UserID: 2, Label: "scoped", Scopes: []string{"admin:users"}}, Username: "ada"},
		{APIKeyMetadata: models.APIKeyMetadata{ID: 3, UserID: 3, Label: "profile", ProfileID: "kids"}, Username: "bob"},
	}
	users := []*models.User{
		{ID: 2, Username: "ada", Role: models.RoleAdmin, IsOwner: true},
		{ID: 3, Username: "bob"},
	}
	out, err := NewABSAdminAPIKeys(fakeAdminKeyList{keys: keys}, &fakeAdminKeyCreator{}, fakeAdminUserList{users: users}).ListAPIKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("got %d keys, want 3", len(out))
	}
	if !out[0].Usable || out[0].UserType() != "root" || out[0].Username != "ada" {
		t.Errorf("account key = %+v", out[0])
	}
	if out[1].Usable {
		t.Errorf("scoped key reported usable: %+v", out[1])
	}
	if out[2].Usable || out[2].UserType() != "user" {
		t.Errorf("profile key = %+v", out[2])
	}
}

// Creating a key mints an unscoped account key as the actor and reports the
// target's username and type with the one-time secret.
func TestABSAdminAPIKeysCreate(t *testing.T) {
	t.Parallel()

	creator := &fakeAdminKeyCreator{key: &models.APIKey{ID: 7, UserID: 3, Label: "phone", Key: "sa_secret"}}
	users := fakeAdminUserList{users: []*models.User{{ID: 3, Username: "bob"}}}
	svc := NewABSAdminAPIKeys(fakeAdminKeyList{}, creator, users)
	key, secret, err := svc.CreateAPIKey(context.Background(), 2, 3, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if creator.actor != 2 || creator.user != 3 || creator.name != "phone" {
		t.Errorf("create args = %d/%d/%q", creator.actor, creator.user, creator.name)
	}
	if key.ID != "7" || key.Username != "bob" || key.UserType() != "user" || secret != "sa_secret" {
		t.Errorf("created = %+v secret=%q", key, secret)
	}
}
