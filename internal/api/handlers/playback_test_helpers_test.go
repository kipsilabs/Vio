package handlers

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/playback"
)

type liveRowAdminStore struct {
	recordingPlaybackAdminStore
	live *playback.Session
}

func (s *liveRowAdminStore) LiveSession(_ context.Context, sessionID string) (*playback.Session, error) {
	if s.live == nil || s.live.ID != sessionID {
		return nil, playback.ErrSessionNotFound
	}
	live := *s.live
	return &live, nil
}

func lifecycleTestDB(t *testing.T) (context.Context, *pgxpool.Pool, int) {
	t.Helper()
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
	if err := pool.QueryRow(ctx, `INSERT INTO users(username,role) VALUES($1,'user') RETURNING id`, "lifecycle-"+uuid.NewString()).Scan(&account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM playback_sessions_sync WHERE user_id=$1`, account)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, account)
	})
	return ctx, pool, account
}

func lifecycleTestFile(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	var folder, file int
	if err := pool.QueryRow(ctx, `INSERT INTO media_folders(type,name) VALUES('movies',$1) RETURNING id`, "lc-"+uuid.NewString()).Scan(&folder); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id=$1`, folder) })
	if err := pool.QueryRow(ctx, `INSERT INTO media_files(media_folder_id,file_path) VALUES($1,$2) RETURNING id`, folder, "/lc/"+uuid.NewString()+".mkv").Scan(&file); err != nil {
		t.Fatal(err)
	}
	return file
}
