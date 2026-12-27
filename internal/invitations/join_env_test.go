package invitations

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/userstore/pgstore"
)

// joinEnv is the invitation service over the shared test database for the
// access-group invitation tests.
type joinEnv struct {
	pool    *pgxpool.Pool
	svc     *Service
	inviter int
	suffix  string
}

func newJoinEnv(t *testing.T) *joinEnv {
	t.Helper()
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	env := &joinEnv{pool: pool, suffix: strconv.FormatInt(time.Now().UnixNano(), 10)}
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (username, email, password_hash, role, enabled)
		VALUES ($1, $2, 'x', 'admin', true) RETURNING id`, "join-inviter-"+env.suffix, "join-inviter-"+env.suffix+"@example.invalid").Scan(&env.inviter); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, env.inviter)
	})
	users := auth.NewUserRepository(pool)
	env.svc = NewService(
		NewRepository(pool),
		users,
		auth.NewAccountProvisioner(users, pgstore.NewPostgresProvider(pool)),
		&fakeSessions{},
		&fakeMail{},
		nil,
		nil,
		"https://server.example.invalid",
	)
	return env
}

func (e *joinEnv) name(label string) string {
	return strings.ToLower(strings.NewReplacer("/", "-", " ", "-").Replace(label)) + "-" + e.suffix
}
