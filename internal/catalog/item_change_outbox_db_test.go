package catalog

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// drainItemChanges claims until the outbox is empty and returns the changes
// whose content IDs start with prefix. Other tests share the outbox, so their
// changes are claimed and dropped.
func drainItemChanges(t *testing.T, outbox *ItemChangeOutbox, prefix string) []string {
	t.Helper()
	var out []string
	for range 100 {
		changes, more, err := outbox.Claim(t.Context(), 500, 0, 24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range changes {
			if strings.HasPrefix(c.ContentID, prefix) {
				out = append(out, fmt.Sprintf("%s %s@%d", c.Change, strings.TrimPrefix(c.ContentID, prefix), c.LibraryID))
			}
		}
		if len(changes) == 0 && !more {
			return out
		}
	}
	t.Fatal("outbox never drained")
	return nil
}

// TestCatalogItemChangeOutboxDB pins what the triggers queue for each kind of
// catalog write and how Claim coalesces and spaces out what it publishes.
func TestCatalogItemChangeOutboxDB(t *testing.T) {
	pool := searchOptimizationPool(t, nil)
	ctx := t.Context()
	outbox := NewItemChangeOutbox(pool)
	p := fmt.Sprintf("ico%d-", time.Now().UnixNano())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	folder := func(kind string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO media_folders (type,name) VALUES ($1,$2) RETURNING id`, kind, p).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	movies, tv, books := folder("movies"), folder("series"), folder("audiobooks")
	t.Cleanup(func() { cleanupItemChangeFixture(pool, p, []int{movies, tv, books}) })

	drained := func(name string, want ...string) {
		t.Helper()
		if got := drainItemChanges(t, outbox, p); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	at := func(id string, library int) string { return fmt.Sprintf("%s@%d", id, library) }

	// A first scan: memberships and files coalesce into one add per item. A
	// book, an extra and a series-level file are not listed, so queue nothing,
	// and a membership the scan writes twice adds once.
	exec(`INSERT INTO media_items (content_id,type,title) VALUES ($1,'movie','M'),($2,'series','S'),($3,'audiobook','B')`, p+"m", p+"s", p+"b")
	exec(`INSERT INTO episodes (content_id,series_id,season_number,episode_number) VALUES ($1,$2,1,1)`, p+"e", p+"s")
	exec(`INSERT INTO media_extras (content_id,parent_id,kind) VALUES ($1,$2,'trailer')`, p+"x", p+"m")
	exec(`INSERT INTO media_item_libraries (content_id,media_folder_id) VALUES ($1,$4),($2,$5),($3,$6)`, p+"m", p+"s", p+"b", movies, tv, books)
	exec(`INSERT INTO media_item_libraries (content_id,media_folder_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, p+"m", movies)
	exec(`INSERT INTO episode_libraries (episode_id,media_folder_id) VALUES ($1,$2)`, p+"e", tv)
	exec(`INSERT INTO media_files (content_id,episode_id,media_folder_id,file_path,extra_id) VALUES
		($1,NULL,$5,$6||'m1.mkv',NULL), ($1,NULL,$5,$6||'m2.mkv',NULL), ($1,NULL,$5,$6||'t.mkv',$4),
		($2,NULL,$7,$6||'s.mkv',NULL), ($2,$3,$7,$6||'e.mkv',NULL), ($8,NULL,$9,$6||'b.m4b',NULL)`,
		p+"m", p+"s", p+"e", p+"x", movies, "/"+p, tv, p+"b", books)
	drained("first scan", "added "+at("m", movies), "added "+at("s", tv), "added "+at("e", tv))

	// Routine rescans touch rows without changing what they show.
	exec(`UPDATE media_files SET probe_updated_at = now(), file_size = file_size, codec_video = codec_video WHERE file_path LIKE $1`, "/"+p+"%")
	exec(`UPDATE media_item_libraries SET first_seen_at = first_seen_at - interval '1 day' WHERE content_id LIKE $1`, p+"%")
	exec(`UPDATE episode_libraries SET first_seen_at = first_seen_at - interval '1 day' WHERE episode_id LIKE $1`, p+"%")
	drained("routine writes")

	// A re-probe and a file going missing are one files_changed; a file that
	// is already missing changing again is nothing.
	exec(`UPDATE media_files SET codec_video = 'hevc' WHERE file_path = $1`, "/"+p+"m1.mkv")
	exec(`UPDATE media_files SET missing_since = now() WHERE file_path = $1`, "/"+p+"m2.mkv")
	exec(`UPDATE media_files SET missing_since = now() - interval '1 hour', codec_video = 'av1' WHERE file_path = $1`, "/"+p+"m2.mkv")
	exec(`UPDATE media_files SET file_size = 42 WHERE file_path = $1`, "/"+p+"e.mkv")
	drained("file changes", "files_changed "+at("m", movies), "files_changed "+at("e", tv))

	// Re-keying an item cascades to its membership: the old key is removed
	// and the new one added.
	exec(`UPDATE media_items SET content_id = $2 WHERE content_id = $1`, p+"m", p+"m2")
	drained("key move", "removed "+at("m", movies), "added "+at("m2", movies))

	// A membership dropped and restored before a drain is an add, since the
	// new row may carry a new first-seen time; one added and dropped is no
	// change; one only dropped is a removal, also after the episode's own
	// files changed.
	exec(`DELETE FROM media_item_libraries WHERE content_id = $1`, p+"s")
	exec(`INSERT INTO media_item_libraries (content_id,media_folder_id) VALUES ($1,$2)`, p+"s", tv)
	exec(`INSERT INTO media_item_libraries (content_id,media_folder_id) VALUES ($1,$2)`, p+"m2", tv)
	exec(`DELETE FROM media_item_libraries WHERE content_id = $1 AND media_folder_id = $2`, p+"m2", tv)
	exec(`UPDATE media_files SET resolution = '2160p' WHERE file_path = $1`, "/"+p+"e.mkv")
	exec(`DELETE FROM episode_libraries WHERE episode_id = $1`, p+"e")
	drained("flap and removal", "added "+at("s", tv), "removed "+at("e", tv))

	// Drains are spaced out across servers: right after the drain above, one
	// within the interval claims nothing, and a later one gets what waited.
	exec(`DELETE FROM media_item_libraries WHERE content_id = $1`, p+"s")
	changes, _, err := outbox.Claim(ctx, 500, time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("a claim within the interval got %v", changes)
	}
	drained("after the interval", "removed "+at("s", tv))

	// One claim publishes at most limit keys, the bound on what a connection
	// buffers per drain, and reports that more are waiting.
	for i := range 5 {
		exec(`INSERT INTO catalog_item_change_events (content_id,library_id,change) VALUES ($1,$2,'added')`, fmt.Sprintf("%scap%d", p, i), movies)
	}
	changes, more, err := outbox.Claim(ctx, 2, 0, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) > 2 || !more {
		t.Errorf("a claim of 2 returned %d changes, more=%v", len(changes), more)
	}
	drainItemChanges(t, outbox, p)

	// Changes older than the retention are dropped unpublished.
	exec(`INSERT INTO catalog_item_change_events (content_id,library_id,change,created_at) VALUES ($1,$2,'added',now() - interval '2 days')`, p+"old", movies)
	drained("retention")
}

func cleanupItemChangeFixture(pool *pgxpool.Pool, prefix string, folders []int) {
	ctx := context.Background()
	_, _ = pool.Exec(ctx, `DELETE FROM media_files WHERE media_folder_id = ANY($1)`, folders)
	_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id LIKE $1`, prefix+"%")
	_, _ = pool.Exec(ctx, `DELETE FROM media_folders WHERE id = ANY($1)`, folders)
	_, _ = pool.Exec(ctx, `DELETE FROM catalog_item_change_events WHERE content_id LIKE $1`, prefix+"%")
}

// Triggers call catalog_item_change_queue for every file, episode and film a
// scan adds. Planning its INSERT takes several times as long as running it, so
// the function has to keep the plan, and one that uses keys. A migration that
// replaces the function without its settings loses that.
func TestItemChangeQueueKeepsItsPlanDB(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const queue = `SELECT public.catalog_item_change_queue('added', ARRAY['item-change-plan', NULL], ARRAY[NULL, 'item-change-plan'], ARRAY[1, 1])`
	wholeTableReads := func() (n int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT sum(seq_scan) FROM pg_stat_xact_user_tables WHERE relid IN ('public.media_items'::regclass, 'public.episodes'::regclass)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Reading the whole table looks cheapest here, as it does while a library is
	// still nearly empty.
	exec(`SET LOCAL random_page_cost = 1000000`)
	exec(`SET LOCAL jit = off`)
	useIndexes := func(on bool) {
		t.Helper()
		for _, setting := range []string{"enable_indexscan", "enable_indexonlyscan", "enable_bitmapscan"} {
			exec(fmt.Sprintf(`SET LOCAL %s = %t`, setting, on))
		}
	}
	kept := false
	// Autovacuum may drop a kept plan between two calls, but not every time.
	for try := 0; try < 3 && !kept; try++ {
		exec(`DISCARD PLANS`)
		useIndexes(true)
		before := wholeTableReads()
		// Postgres considers keeping a plan after five calls.
		for range 8 {
			exec(queue)
		}
		if wholeTableReads() != before {
			t.Fatal("queuing one change read all of media_items or episodes")
		}
		// Now a new plan has to read the whole table. A kept one still finds the
		// item by its key.
		useIndexes(false)
		exec(queue)
		kept = wholeTableReads() == before
	}
	if !kept {
		t.Error("the change queue planned its INSERT again")
	}
	var queued int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM catalog_item_change_events WHERE content_id = 'item-change-plan'`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued == 0 {
		t.Error("nothing was queued")
	}
}

// A plan made while the catalog is empty stays until the next ANALYZE. Every
// index looks equally cheap then, and one that doesn't start with content_id is
// read whole for each lookup once the catalog has grown.
func TestItemChangeQueuePlanFromAnEmptyCatalogDB(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const calls = 8 // Postgres considers keeping a plan after five.
	queue := func() {
		t.Helper()
		for range calls {
			exec(`SELECT public.catalog_item_change_queue('added', ARRAY['queue-plan-show', NULL], ARRAY[NULL, 'queue-plan-episode'], ARRAY[1, 1])`)
		}
	}
	// Rolled back with everything else.
	exec(`TRUNCATE media_items, episodes CASCADE`)
	exec(`ANALYZE media_items, episodes`)
	// ANALYZE leaves an empty table the column statistics of its former rows.
	exec(`SELECT pg_clear_attribute_stats(schemaname, tablename, attname, inherited) FROM pg_stats
		WHERE tablename IN (SELECT unnest(ARRAY[indrelid, indexrelid])::regclass::text FROM pg_index WHERE indrelid IN ('media_items'::regclass, 'episodes'::regclass))`)
	queue()
	exec(`INSERT INTO media_items (content_id, type, title) VALUES ('queue-plan-show', 'series', 'Title')`)
	exec(`INSERT INTO seasons (content_id, series_id, season_number, title) VALUES ('queue-plan-season', 'queue-plan-show', 1, 'Title')`)
	exec(`INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number, title) VALUES ('queue-plan-episode', 'queue-plan-show', 'queue-plan-season', 1, 1, 'Title')`)
	exec(`INSERT INTO media_items (content_id, type, title) SELECT 'queue-plan-' || n, 'movie', 'Title' FROM generate_series(1, 100) n`)
	exec(`INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number, title)
		SELECT 'queue-plan-' || n, 'queue-plan-show', 'queue-plan-season', 1, n + 1, 'Title' FROM generate_series(1, 100) n`)
	reads := func() (entries, otherScans int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `
			SELECT sum(pg_stat_get_xact_tuples_returned(indexrelid)),
				sum(pg_stat_get_xact_numscans(indexrelid)) FILTER (WHERE key.attname IS DISTINCT FROM 'content_id')
					+ (SELECT sum(seq_scan) FROM pg_stat_xact_user_tables WHERE relid IN ('media_items'::regclass, 'episodes'::regclass))
			FROM pg_index LEFT JOIN pg_attribute key ON key.attrelid = indrelid AND key.attnum = indkey[0]
			WHERE indrelid IN ('media_items'::regclass, 'episodes'::regclass)`).Scan(&entries, &otherScans); err != nil {
			t.Fatal(err)
		}
		return entries, otherScans
	}
	entries, otherScans := reads()
	queue()
	entriesAfter, otherScansAfter := reads()
	// The item, the episode and its show.
	if got := entriesAfter - entries; got != 3*calls {
		t.Errorf("%d calls read %d index entries, want %d", calls, got, 3*calls)
	}
	if got := otherScansAfter - otherScans; got != 0 {
		t.Errorf("%d calls read a whole table, or an index that doesn't start with content_id, %d times", calls, got)
	}
}
