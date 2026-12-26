package audiobooks

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
)

// TestABSSignInsDB: a user's sign-ins are their live refresh tokens, each
// tied to the access tokens stored with it, so the request's own sign-in is
// marked current and ending one revokes its tokens; rotated, expired and
// other profiles' tokens are not listed.
func TestABSSignInsDB(t *testing.T) {
	pool, _, user := absTestAccount(t)
	ctx := t.Context()
	store := &ABSSessionStore{Pool: pool}
	uid := strconv.Itoa(user.ID)
	presented := fmt.Sprintf("presented-%d", time.Now().UnixNano())
	if _, err := pool.Exec(ctx, `INSERT INTO abs_sessions (user_id, token_hash, token_type, device_id)
		VALUES ($1, $2, 'refresh', $2)`, user.ID, absTokenHash(presented)); err != nil {
		t.Fatal(err)
	}

	// Holding the presented token's row stops the refresh inside its transaction.
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.WithoutCancel(ctx)) }()
	var pid int
	if err := blocker.QueryRow(ctx, `SELECT pg_backend_pid() FROM abs_sessions WHERE token_hash = $1 FOR UPDATE`, absTokenHash(presented)).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	// waitQueued returns once n backends wait on the blocker, directly or
	// behind one another.
	waitQueued := func(n int) {
		t.Helper()
		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		for queued := 0; queued < n; {
			if err := pool.QueryRow(pollCtx, `WITH RECURSIVE queue(pid) AS (
				SELECT $1::int
				UNION SELECT a.pid FROM pg_stat_activity a JOIN queue q ON q.pid = ANY(pg_blocking_pids(a.pid)))
				SELECT count(*) - 1 FROM queue`, pid).Scan(&queued); err != nil {
				t.Fatalf("waiting for %d queued requests, have %d: %v", n, queued, err)
			}
		}
	}

	refreshed, loggedOut := make(chan error, 1), make(chan error, 1)
	go func() {
		refreshed <- store.IssueTokens(ctx, abs.TokenSource{JTI: presented, Rotate: true},
			abs.ABSToken{UserID: uid, Type: "refresh", JTI: presented + "-next", ExpiresAt: time.Now().Add(time.Hour)})
	}()
	waitQueued(1)
	go func() { loggedOut <- store.RevokeTokensForPrincipal(ctx, uid, "") }()
	waitQueued(2)
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-refreshed; err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := <-loggedOut; err != nil {
		t.Fatalf("logout: %v", err)
	}
	if live := liveABSTokens(t, pool, user.ID); live != 0 {
		t.Fatalf("%d refreshed tokens outlived the logout", live)
	}
}

// TestABSLogoutRevokesTokensBeingIssuedDB: a refresh that is still storing its
// tokens when the profile logs out must not leave them working afterwards.
func TestABSLogoutRevokesTokensBeingIssuedDB(t *testing.T) {
	pool, _, user := absTestAccount(t)
	ctx := t.Context()
	store := &ABSSessionStore{Pool: pool}
	uid := strconv.Itoa(user.ID)
	presented := fmt.Sprintf("presented-%d", time.Now().UnixNano())
	if _, err := pool.Exec(ctx, `INSERT INTO abs_sessions (user_id, token_hash, token_type, device_id)
		VALUES ($1, $2, 'refresh', $2)`, user.ID, absTokenHash(presented)); err != nil {
		t.Fatal(err)
	}

	// Holding the presented token's row stops the refresh inside its transaction.
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.WithoutCancel(ctx)) }()
	var pid int
	if err := blocker.QueryRow(ctx, `SELECT pg_backend_pid() FROM abs_sessions WHERE token_hash = $1 FOR UPDATE`, absTokenHash(presented)).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	// waitQueued returns once n backends wait on the blocker, directly or
	// behind one another.
	waitQueued := func(n int) {
		t.Helper()
		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		for queued := 0; queued < n; {
			if err := pool.QueryRow(pollCtx, `WITH RECURSIVE queue(pid) AS (
				SELECT $1::int
				UNION SELECT a.pid FROM pg_stat_activity a JOIN queue q ON q.pid = ANY(pg_blocking_pids(a.pid)))
				SELECT count(*) - 1 FROM queue`, pid).Scan(&queued); err != nil {
				t.Fatalf("waiting for %d queued requests, have %d: %v", n, queued, err)
			}
		}
	}

	refreshed, loggedOut := make(chan error, 1), make(chan error, 1)
	go func() {
		refreshed <- store.IssueTokens(ctx, abs.TokenSource{JTI: presented, Rotate: true},
			abs.ABSToken{UserID: uid, Type: "refresh", JTI: presented + "-next", ExpiresAt: time.Now().Add(time.Hour)})
	}()
	waitQueued(1)
	go func() { loggedOut <- store.RevokeTokensForPrincipal(ctx, uid, "") }()
	waitQueued(2)
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-refreshed; err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := <-loggedOut; err != nil {
		t.Fatalf("logout: %v", err)
	}
	if live := liveABSTokens(t, pool, user.ID); live != 0 {
		t.Fatalf("%d refreshed tokens outlived the logout", live)
	}
}
