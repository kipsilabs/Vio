package audiobooks

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
)

// TestABSSignInGroupsDB covers the sign-in grouping the sessions routes read:
// a login's pair shares one sign-in id, a rotation keeps it, the listing marks
// the caller's own sign-in, and ending it revokes the group's tokens.
func TestABSSignInGroupsDB(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)

	suffix := time.Now().UnixNano()
	name := fmt.Sprintf("abs-signin-%d", suffix)
	var userID int
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, role) VALUES ($1, 'user') RETURNING id`, name).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	loginSession := name + "-login"
	if _, err := pool.Exec(ctx, `
		INSERT INTO auth_sessions (id, user_id, expires_at) VALUES ($1, $2, now() + interval '1 hour')`,
		loginSession, userID); err != nil {
		t.Fatalf("seed login session: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM abs_sessions WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM auth_sessions WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})

	uid := strconv.Itoa(userID)
	store := &ABSSessionStore{Pool: pool}
	now := time.Now()
	access, refresh := name+"-access", name+"-refresh"
	if err := store.IssueTokens(ctx, abs.TokenSource{LoginSessionID: loginSession},
		abs.ABSToken{ID: access, UserID: uid, Type: "access", JTI: access, ExpiresAt: now.Add(time.Hour)},
		abs.ABSToken{ID: refresh, UserID: uid, Type: "refresh", JTI: refresh, ExpiresAt: now.Add(24 * time.Hour)},
	); err != nil {
		t.Fatalf("issue login tokens: %v", err)
	}
	first, err := store.GetTokenByJTI(ctx, access)
	if err != nil || first.SignInID == 0 {
		t.Fatalf("access token = %+v err = %v", first, err)
	}
	second, err := store.GetTokenByJTI(ctx, refresh)
	if err != nil || second.SignInID != first.SignInID {
		t.Fatalf("refresh token = %+v err = %v, want sign-in %d", second, err, first.SignInID)
	}

	signIns, err := store.ListSignIns(ctx, uid, "", access)
	if err != nil {
		t.Fatalf("ListSignIns: %v", err)
	}
	if len(signIns) != 1 || signIns[0].ID != first.SignInID || !signIns[0].Current {
		t.Fatalf("sign-ins = %+v", signIns)
	}

	// Rotating the refresh token keeps the sign-in group.
	newAccess, newRefresh := name+"-access2", name+"-refresh2"
	if err := store.IssueTokens(ctx, abs.TokenSource{JTI: refresh, Rotate: true},
		abs.ABSToken{ID: newAccess, UserID: uid, Type: "access", JTI: newAccess, ExpiresAt: now.Add(time.Hour)},
		abs.ABSToken{ID: newRefresh, UserID: uid, Type: "refresh", JTI: newRefresh, ExpiresAt: now.Add(24 * time.Hour)},
	); err != nil {
		t.Fatalf("rotate tokens: %v", err)
	}
	rotated, err := store.GetTokenByJTI(ctx, newRefresh)
	if err != nil || rotated.SignInID != first.SignInID {
		t.Fatalf("rotated = %+v err = %v, want sign-in %d", rotated, err, first.SignInID)
	}

	ended, err := store.EndSignIn(ctx, uid, "", first.SignInID)
	if err != nil || !ended {
		t.Fatalf("EndSignIn = %v err = %v", ended, err)
	}
	if signIns, err := store.ListSignIns(ctx, uid, "", ""); err != nil || len(signIns) != 0 {
		t.Fatalf("after end = %+v err = %v", signIns, err)
	}
	if other, err := store.EndSignIn(ctx, uid, "", first.SignInID); err != nil || other {
		t.Fatalf("second end = %v err = %v", other, err)
	}
}
