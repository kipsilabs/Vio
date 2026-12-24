package audiobooks

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/catalog"
)

// TestABSServerYearStatsDB covers the admin year report: listening in the
// window, the books and authors added in it, the totals of every book by the
// window's end, and the covers of added books.
func TestABSServerYearStatsDB(t *testing.T) {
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
	name := fmt.Sprintf("abs-year-%d", suffix)
	id := func(s string) string { return fmt.Sprintf("%s-%s", name, s) }
	oldBook, newBook := id("old"), id("new")
	books := []string{oldBook, newBook}
	authorID := suffix % 1_000_000_000_000

	var folderID, userID int
	if err := pool.QueryRow(ctx, `INSERT INTO media_folders (type, name, enabled) VALUES ('audiobooks', $1, true) RETURNING id`, name).Scan(&folderID); err != nil {
		t.Fatalf("seed folder: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, role) VALUES ($1, 'user') RETURNING id`, name).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM abs_playback_sessions WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id = ANY($1)`, books)
		_, _ = pool.Exec(ctx, `DELETE FROM people WHERE id = $1`, authorID)
		_, _ = pool.Exec(ctx, `DELETE FROM media_folders WHERE id = $1`, folderID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})
	added := time.Date(2024, time.June, 1, 12, 0, 0, 0, time.UTC)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO media_items (content_id, type, title, status, poster_path) VALUES
			($1, 'audiobook', 'Old', 'local', ''),
			($2, 'audiobook', 'New', 'local', 'covers/new.jpg')`, []any{oldBook, newBook}},
		{`INSERT INTO media_item_libraries (content_id, media_folder_id, first_seen_at) VALUES
			($1, $3, '2020-01-01T00:00:00Z'), ($2, $3, $4)`, []any{oldBook, newBook, folderID, added}},
		// The insert trigger fills audiobook_item_file_stats from these rows.
		{`INSERT INTO media_files (content_id, media_folder_id, file_path, file_size, duration, container) VALUES
			($1, $2, 'part1.m4b', 100, 1800, 'm4b'), ($1, $2, 'part2.m4b', 150, 1800, 'm4b')`, []any{newBook, folderID}},
		{`INSERT INTO people (id, name, created_at) VALUES ($1, $2, $3)`, []any{authorID, fmt.Sprintf("Quillon Yeard %d", suffix), added}},
		{`INSERT INTO item_people (id, content_id, person_id, kind) VALUES ($1, $2, $1, 7)`, []any{authorID, newBook}},
		{`INSERT INTO abs_playback_sessions (id, user_id, profile_id, content_id, started_at, closed_at, time_listening_seconds) VALUES
			($1, $2, 'p', $3, $4, $4, 120)`, []any{id("session"), userID, newBook, added}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	store := &ABSMediaStore{Items: catalog.NewItemRepository(pool), Pool: pool}
	st, err := store.ServerYearStats(ctx, time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ServerYearStats: %v", err)
	}
	if st.NumListeningSessions != 1 || st.TotalListeningTime != 120 || st.Listening[newBook] != 120 || len(st.Listening) != 1 {
		t.Errorf("listening = %+v", st)
	}
	if st.BooksAdded != 1 || st.BooksAddedSize != 250 || st.BooksAddedDuration != 3600 {
		t.Errorf("added = %+v", st)
	}
	if len(st.BooksAddedWithCovers) != 1 || st.BooksAddedWithCovers[0] != newBook {
		t.Errorf("covers = %+v", st.BooksAddedWithCovers)
	}
	if st.AuthorsAdded != 1 || st.TotalBooks != 2 || st.TotalBooksSize != 250 || st.TotalBooksDuration != 3600 {
		t.Errorf("totals = %+v", st)
	}

	// A window before both books reports nothing: neither book existed by its
	// end, so it is not in the totals either.
	empty, err := store.ServerYearStats(ctx, time.Date(2019, time.January, 1, 0, 0, 0, 0, time.UTC), time.Date(2020, time.January, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ServerYearStats before both books: %v", err)
	}
	if empty.BooksAdded != 0 || empty.TotalBooks != 0 {
		t.Errorf("2019 report = %+v", empty)
	}
}
