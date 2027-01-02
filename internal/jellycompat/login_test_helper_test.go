package jellycompat

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
)

const loginTestPassword = "correct horse battery"

// The login tests exercise account and profile selection. Give each account
// a real bcrypt hash at the same test cost used for profile PINs.
func loginTestAccount(t *testing.T, pool *pgxpool.Pool, username, email string, local bool) *models.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(loginTestPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	var user models.User
	err = pool.QueryRow(t.Context(), `INSERT INTO users
		(username, email, password_hash, local_password_login_enabled, role, permissions, access_group_id)
		VALUES ($1, $2, $3, $4, 'user', $5, (SELECT id FROM access_groups WHERE is_default))
		RETURNING id, username, email`, username, email, string(hash), local, auth.DefaultUserPermissions()).
		Scan(&user.ID, &user.Username, &user.Email)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { jellyfin12Exec(t, pool, `DELETE FROM users WHERE id = $1`, user.ID) })
	return &user
}
