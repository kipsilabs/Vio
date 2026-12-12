package audiobooks

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestABSListOpenSessionsDB covers the admin open-session listing: an open
// play that synced recently is listed with its account, an idle one and a
// closed one are not.
func TestABSListOpenSessionsDB(t *testing.T) {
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
	name := fmt.Sprintf("abs-open-%d", suffix)
	book := name + "-book"

	var userID int
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, role) VALUES ($1, 'user') RETURNING id`, name).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO media_items (content_id, type, title, status) VALUES ($1, 'audiobook', 'Book', 'local')`, book); err != nil {
		t.Fatalf("seed book: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM abs_playback_sessions WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id = $1`, book)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})
	now := time.Now()
	if _, err := pool.Exec(ctx, `
		INSERT INTO abs_playback_sessions (id, user_id, profile_id, content_id, started_at, last_sync_at, closed_at, time_listening_seconds) VALUES
			($1, $4, 'p', $5, $6, $6, NULL, 60),
			($2, $4, 'p', $5, $6 - interval '48 hours', $6 - interval '48 hours', NULL, 60),
			($3, $4, 'p', $5, $6, $6, $6, 60)`,
		name+"-open", name+"-idle", name+"-closed", userID, book, now,
	); err != nil {
		t.Fatalf("seed sessions: %v", err)
	}

	store := &ABSPlaybackSessionStore{Pool: pool}
	sessions, err := store.ListOpenSessions(ctx, now.Add(-36*time.Hour))
	if err != nil {
		t.Fatalf("ListOpenSessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != name+"-open" || sessions[0].Username != name {
		t.Fatalf("sessions = %+v", sessions)
	}

	all, total, err := store.ListAllListeningSessions(ctx, 10, 0)
	if err != nil {
		t.Fatalf("ListAllListeningSessions: %v", err)
	}
	if total != 3 || len(all) != 3 || all[2].ID != name+"-idle" {
		t.Fatalf("all sessions = %+v total = %d", all, total)
	}
	for _, s := range all {
		if s.Username != name {
			t.Errorf("session %s user = %q", s.ID, s.Username)
		}
	}

	deleted, err := store.DeletePlaybackSessions(ctx, []string{name + "-closed"})
	if err != nil {
		t.Fatalf("DeletePlaybackSessions: %v", err)
	}
	if len(deleted) != 1 || deleted[0].ID != name+"-closed" || deleted[0].ClosedAt == nil {
		t.Fatalf("deleted = %+v", deleted)
	}
	if _, total, err := store.ListAllListeningSessions(ctx, 10, 0); err != nil || total != 2 {
		t.Fatalf("after delete total = %d err = %v", total, err)
	}
}
