package worker

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/playback"
)

// TestSaveWatchUpdatesLiveLifecycleDB pins that saveWatch persists the latest
// watch-time measurement on live lifecycle rows only, in one set-based update.
func TestSaveWatchUpdatesLiveLifecycleDB(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	var account int
	if err := pool.QueryRow(ctx, `INSERT INTO users(username,role) VALUES($1,'user') RETURNING id`, "watch-save-"+uuid.NewString()).Scan(&account); err != nil {
		t.Fatal(err)
	}
	live, stopped := uuid.NewString(), uuid.NewString()
	started := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `
		INSERT INTO playback_session_lifecycle
			(session_id, frontend, state, end_reason, seq, user_id, profile_id,
			 media_file_id, requested_media_file_id, started_at, updated_at)
		VALUES
			($1, 'native', 'playing', NULL, nextval('playback_session_lifecycle_seq'), $3, 'p-1', 1, 1, $4, $4),
			($2, 'native', 'stopped', 'stopped', nextval('playback_session_lifecycle_seq'), $3, 'p-1', 1, 1, $4, $4)`,
		live, stopped, account, started); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM playback_session_lifecycle WHERE session_id = ANY($1::uuid[])`, []string{live, stopped})
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, account)
	})

	watch := func(until time.Time) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(playback.WatchTime{
			Measured: true, PlayedSeconds: until.Sub(started).Seconds(), Since: started, Until: until,
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	r := NewReconciler(pool, "watch-save-node", nil)
	first, newer := started.Add(time.Minute), started.Add(2*time.Minute)
	if err := r.saveWatch(ctx, []SessionSync{
		{SessionID: live, Watch: watch(first)},
		{SessionID: stopped, Watch: watch(newer)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.saveWatch(ctx, []SessionSync{{SessionID: live, Watch: watch(started)}}); err != nil {
		t.Fatal(err)
	}
	if err := r.saveWatch(ctx, []SessionSync{{SessionID: live, Watch: watch(newer)}}); err != nil {
		t.Fatal(err)
	}
	var liveUntil string
	var stoppedWatch []byte
	if err := pool.QueryRow(ctx, `SELECT watch->>'until' FROM playback_session_lifecycle WHERE session_id=$1`, live).Scan(&liveUntil); err != nil {
		t.Fatal(err)
	}
	if got, want := liveUntil, newer.Format(time.RFC3339); got != want {
		t.Fatalf("live watch until = %q, want newest %q", got, want)
	}
	if err := pool.QueryRow(ctx, `SELECT watch FROM playback_session_lifecycle WHERE session_id=$1`, stopped).Scan(&stoppedWatch); err != nil {
		t.Fatal(err)
	}
	if stoppedWatch != nil {
		t.Fatalf("stopped session watch = %s, want NULL", stoppedWatch)
	}
}
