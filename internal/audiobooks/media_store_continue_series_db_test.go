package audiobooks

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/catalog"
)

// TestABSContinueSeriesDB covers the Continue Series shelf: the next unread
// book of a series whose earlier book the profile finished, the exclusion of a
// series the profile is still inside, and the exclusion of a hidden series.
func TestABSContinueSeriesDB(t *testing.T) {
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
	name := fmt.Sprintf("abs-continue-%d", suffix)
	id := func(s string) string { return fmt.Sprintf("%s-%s", name, s) }
	next, done, doneOpen, openNext := id("next"), id("done"), id("done-open"), id("open-next")
	books := []string{next, done, doneOpen, openNext}
	series := fmt.Sprintf("Zq Continue %d", suffix)
	listening := fmt.Sprintf("Zq Listening %d", suffix)

	var folderID, userID int
	if err := pool.QueryRow(ctx, `INSERT INTO media_folders (type, name, enabled) VALUES ('audiobooks', $1, true) RETURNING id`, name).Scan(&folderID); err != nil {
		t.Fatalf("seed folder: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, role) VALUES ($1, 'user') RETURNING id`, name).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM user_watch_progress WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM abs_hidden_continue_series WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id = ANY($1)`, books)
		_, _ = pool.Exec(ctx, `DELETE FROM media_folders WHERE id = $1`, folderID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO media_items (content_id, type, title, status) VALUES
			($1, 'audiobook', 'Next', 'local'),
			($2, 'audiobook', 'Done', 'local'),
			($3, 'audiobook', 'Done Open', 'local'),
			($4, 'audiobook', 'Open Next', 'local')`, []any{next, done, doneOpen, openNext}},
		{`INSERT INTO media_item_libraries (content_id, media_folder_id) SELECT b, $2 FROM unnest($1::text[]) AS b`, []any{books, folderID}},
		{`INSERT INTO audiobook_series (content_id, series_name, series_index) VALUES
			($1, $5, 2), ($2, $5, 1),
			($3, $6, 1), ($4, $6, 2)`, []any{next, done, doneOpen, openNext, series, listening}},
		{`INSERT INTO user_watch_progress (user_id, profile_id, media_item_id, position_seconds, duration_seconds, completed, updated_at) VALUES
			($1, 'p', $2, 0, 3600, true, now()),
			($1, 'p', $3, 0, 3600, true, now() - interval '1 hour'),
			($1, 'p', $4, 60, 3600, false, now())`, []any{userID, done, doneOpen, openNext}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	store := &ABSMediaStore{Items: catalog.NewItemRepository(pool), Pool: pool}
	found := func() []string {
		t.Helper()
		items, total, err := store.ListContinueSeries(ctx, int64(folderID), strconv.Itoa(userID), "p", 10, catalog.AccessFilter{})
		if err != nil {
			t.Fatalf("ListContinueSeries: %v", err)
		}
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ContentID)
		}
		if total != len(ids) {
			t.Errorf("total = %d, entries = %d", total, len(ids))
		}
		return ids
	}

	ids := found()
	if len(ids) != 1 || ids[0] != next {
		t.Fatalf("continue series = %v, want [%s]", ids, next)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO abs_hidden_continue_series (user_id, profile_id, series_id) VALUES ($1, 'p', $2)`, userID, strings.ToLower(series)); err != nil {
		t.Fatalf("hide series: %v", err)
	}
	if ids := found(); len(ids) != 0 {
		t.Errorf("hidden series still listed: %v", ids)
	}
}
