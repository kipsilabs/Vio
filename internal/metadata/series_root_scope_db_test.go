package metadata

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// recordedSQLContaining returns the first statement the recorder saw that
// contains marker, or "" when none did.
func recordedSQLContaining(recorder *skippedRootQueryRecorder, marker string) string {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	for _, query := range recorder.queries {
		if strings.Contains(query, marker) {
			return query
		}
	}
	return ""
}

// seedSeriesRootPlanFolder adds an enabled series folder with 10,000 eligible
// files, 50 under each of 200 roots, and analyzes media_files so the planner
// weighs the path index against a folder-wide scan.
func seedSeriesRootPlanFolder(t *testing.T, pool *pgxpool.Pool) (folderID int, base string) {
	t.Helper()
	ctx := t.Context()
	if err := pool.QueryRow(ctx, `
		INSERT INTO media_folders (name, type, enabled)
		VALUES ($1, 'series', true)
		RETURNING id
	`, fmt.Sprintf("series-root-scope-plan-%d", time.Now().UnixNano())).Scan(&folderID); err != nil {
		t.Fatalf("seed media folder: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id = $1`, folderID)
	})

	base = fmt.Sprintf("/series-root-scope-plan-%d", time.Now().UnixNano())
	if _, err := pool.Exec(ctx, `
		INSERT INTO media_files (media_folder_id, file_path, observed_root_path, file_size)
		SELECT $1,
			$2 || '/show-' || (g / 50) || '/Season 01/episode-' || g || '.mkv',
			$2 || '/show-' || (g / 50),
			1024
		FROM generate_series(0, 9999) g
	`, folderID, base); err != nil {
		t.Fatalf("seed folder files: %v", err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE media_files`); err != nil {
		t.Fatalf("analyze media_files: %v", err)
	}
	return folderID, base
}

// TestSeriesRootSyncInScopeUsesPathRangeUnderGenericPlanDB pins the generic
// query plan of the scoped series root upsert. Under a generic prepared plan
// a path test that only LIKE and equality express cannot use
// idx_media_files_folder_file_path_pattern, and the statement reads every
// active file of the folder; bytewise ~>=~ / ~<~ bounds keep root discovery
// on the path index, so a call reads the scope's files.
// It takes more than a second because the planner needs analyzed statistics on
// a folder large enough that a folder-wide scan costs more than the index
// (10,000 files, as in TestUpsertObservedFileUsesPathRangeUnderGenericPlanDB).
func TestSeriesRootSyncInScopeUsesPathRangeUnderGenericPlanDB(t *testing.T) {
	ctx := t.Context()
	pool, recorder := openSkippedRootPlanPool(t)
	folderID, base := seedSeriesRootPlanFolder(t, pool)
	repo := NewSeriesRootMatchQueueRepository(pool)

	recorder.reset()
	if err := repo.SyncInScope(ctx, folderID, base+"/show-7/Season 01"); err != nil {
		t.Fatalf("sync series roots in scope: %v", err)
	}
	// The recorder also holds the transaction's begin and commit and the
	// stale-row DELETE; only the upsert reads files to discover roots.
	upsertSQL := recordedSQLContaining(recorder, "eligible_roots")
	if upsertSQL == "" {
		t.Fatal("query recorder captured no eligible_roots SQL for SyncInScope")
	}

	requireSkippedRootPathRangeIndexed(t, pool, upsertSQL)
}

// seriesRootScopeFile is one eligible file: a path relative to its root.
type seriesRootScopeFile struct {
	root string
	rel  string
}

func seedSeriesRootScopeFiles(t *testing.T, pool *pgxpool.Pool, folderID int, files []seriesRootScopeFile) {
	t.Helper()
	for _, f := range files {
		if _, err := pool.Exec(t.Context(), `
			INSERT INTO media_files (media_folder_id, file_path, observed_root_path, file_size)
			VALUES ($1, $2, $3, 1024)
		`, folderID, f.root+"/"+f.rel, f.root); err != nil {
			t.Fatalf("seed file %q under %q: %v", f.rel, f.root, err)
		}
	}
}

// TestSeriesRootSyncInScopeQueuesRootsUnderScopeDB pins which roots a scoped
// sync queues: those with an eligible file at or under the scope. The scopes
// are a file, a season directory under a root, and the parent of two roots.
func TestSeriesRootSyncInScopeQueuesRootsUnderScopeDB(t *testing.T) {
	pool := chainBuiltinTestPool(t)

	base := fmt.Sprintf("/series-root-scope-%d", time.Now().UnixNano())
	showA := base + "/Group/Show A (2001)"
	showB := base + "/Group/Show B (2002)"
	showC := base + "/Other/Show C (2003)"
	files := []seriesRootScopeFile{
		{showA, "Season 01/ep1.mkv"},
		{showA, "Season 01/ep2.mkv"},
		{showA, "Season 02/ep1.mkv"},
		{showB, "Season 01/ep1.mkv"},
		{showC, "Season 01/ep1.mkv"}, // outside every scope below
	}

	cases := []struct {
		name  string
		scope string
		want  []string
	}{
		{name: "file", scope: showA + "/Season 01/ep1.mkv", want: []string{showA}},
		{name: "season directory", scope: showA + "/Season 02", want: []string{showA}},
		{name: "parent of two roots", scope: base + "/Group", want: []string{showA, showB}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			folderID := insertTestFolder(t, pool, "series")
			seedSeriesRootScopeFiles(t, pool, folderID, files)

			if err := NewSeriesRootMatchQueueRepository(pool).SyncInScope(t.Context(), folderID, tc.scope); err != nil {
				t.Fatalf("case %q: sync series roots in scope %q: %v", tc.name, tc.scope, err)
			}

			rows, err := pool.Query(t.Context(), `
				SELECT observed_root_path FROM series_root_match_queue
				WHERE media_folder_id = $1 ORDER BY 1
			`, folderID)
			if err != nil {
				t.Fatalf("case %q: read queue rows: %v", tc.name, err)
			}
			defer rows.Close()
			var got []string
			for rows.Next() {
				var root string
				if err := rows.Scan(&root); err != nil {
					t.Fatalf("case %q: scan queue row: %v", tc.name, err)
				}
				got = append(got, root)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("case %q: read queue rows: %v", tc.name, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("case %q: scope %q queued %q, want %q", tc.name, tc.scope, got, tc.want)
			}

			// Flushing the same scope must reach the queued root even when
			// the root is above it, without waking an unrelated show.
			if err := queue.EnqueueSeriesRoot(t.Context(), folderID, showC); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `UPDATE series_root_match_queue
				SET available_at = NOW() + INTERVAL '1 day' WHERE media_folder_id = $1`, folderID); err != nil {
				t.Fatal(err)
			}
			if n, err := queue.FlushQuietWindow(t.Context(), folderID, tc.scope); err != nil || n != len(tc.want) {
				t.Fatalf("flushed %d roots, want %d: %v", n, len(tc.want), err)
			}
			// Another sync finds nothing new. It must leave them due, and not
			// write a library's whole backlog again.
			versions := func() (xmins []string) {
				t.Helper()
				if err := pool.QueryRow(t.Context(), `SELECT array_agg(xmin::text ORDER BY observed_root_path)
					FROM series_root_match_queue WHERE media_folder_id = $1`, folderID).Scan(&xmins); err != nil {
					t.Fatal(err)
				}
				return xmins
			}
			before := versions()
			if err := queue.SyncInScope(t.Context(), folderID, tc.scope); err != nil {
				t.Fatal(err)
			}
			if after := versions(); !slices.Equal(after, before) {
				t.Errorf("a sync with nothing new wrote the rows again: versions %v, then %v", before, after)
			}
			// A new episode gives a show the matcher gave up on another try, once
			// no more files have arrived for a while.
			if _, err := pool.Exec(t.Context(), `UPDATE series_root_match_queue
				SET state = 'parked', parked_at = NOW() WHERE media_folder_id = $1 AND observed_root_path = $2`, folderID, showA); err != nil {
				t.Fatal(err)
			}
			seedSeriesRootScopeFiles(t, pool, folderID, []seriesRootScopeFile{{showA, "Season 01/ep3.mkv"}})
			if err := queue.SyncInScope(t.Context(), folderID, tc.scope); err != nil {
				t.Fatal(err)
			}
			if n, err := queue.FlushQuietWindow(t.Context(), folderID, tc.scope); err != nil || n != 1 {
				t.Fatalf("%d shows wait for more files after a new episode, want its own only: %v", n, err)
			}
			jobs, err := queue.ClaimByFolderAndPathPrefix(t.Context(), folderID, tc.scope, len(tc.want), time.Time{})
			if err != nil || len(jobs) != len(tc.want) {
				t.Fatalf("claimed %d roots, want %d: %v", len(jobs), len(tc.want), err)
			}
		})
	}
}

// TestSeriesRootSyncInScopePrunesWithoutReadingLibraryDB covers the rows a scoped
// sync removes: matched shows with a file in scope and shows without files. Adding
// one season must also not read every file while many shows wait in the queue.
func TestSeriesRootSyncInScopePrunesWithoutReadingLibraryDB(t *testing.T) {
	shared := chainBuiltinTestPool(t)
	ctx := t.Context()
	// One connection, so its own flush publishes everything the sync read.
	cfg := shared.Config()
	cfg.MaxConns, cfg.MinConns = 1, 0
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open single connection pool: %v", err)
	}
	t.Cleanup(pool.Close)

	const waiting, filesPerShow = 1000, 10
	folderID := insertTestFolder(t, pool, "series")
	base := fmt.Sprintf("/series-root-prune-%d", time.Now().UnixNano())
	item := fmt.Sprintf("series-root-prune-%d", time.Now().UnixNano())
	if _, err := pool.Exec(ctx, `INSERT INTO media_items (content_id, type, title, status) VALUES ($1, 'series', 'Prune', 'matched')`, item); err != nil {
		t.Fatalf("seed item: %v", err)
	}
	t.Cleanup(func() {
		_, _ = shared.Exec(context.Background(), `DELETE FROM media_items WHERE content_id = $1`, item)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO media_files (media_folder_id, file_path, observed_root_path, file_size, content_id)
		SELECT $1, root || '/Season 01/e' || e || '.mkv', root, 1, owner
		FROM (SELECT $2 || '/Waiting ' || n AS root, NULL AS owner FROM generate_series(1, $3::int) n
			UNION ALL SELECT $2 || '/' || name, $5 FROM unnest(ARRAY['In scope', 'Elsewhere']) name) shows,
			generate_series(1, $4::int) e`, folderID, base, waiting, filesPerShow, item); err != nil {
		t.Fatalf("seed files: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO series_root_match_queue (media_folder_id, observed_root_path)
		SELECT DISTINCT media_folder_id, observed_root_path FROM media_files WHERE media_folder_id = $1
		UNION ALL SELECT $1, $2 || '/Gone'`, folderID, base); err != nil {
		t.Fatalf("seed queue: %v", err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE media_files, series_root_match_queue`); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	rowsRead := func() (n int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush statistics: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT seq_tup_read + COALESCE(idx_tup_fetch, 0)
			FROM pg_stat_user_tables WHERE relname = 'media_files'`).Scan(&n); err != nil {
			t.Fatalf("read statistics: %v", err)
		}
		return n
	}
	before := rowsRead()
	if err := NewSeriesRootMatchQueueRepository(pool).SyncInScope(ctx, folderID, base+"/In scope/Season 01"); err != nil {
		t.Fatalf("sync: %v", err)
	}
	// The check for shows without files may read one row of each queued show.
	if read := rowsRead() - before; read > waiting+20*filesPerShow {
		t.Errorf("syncing one season read %d of %d file rows", read, (waiting+2)*filesPerShow)
	}
	var queued, others int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE observed_root_path = $2 || '/Elsewhere')
		FROM series_root_match_queue WHERE media_folder_id = $1`, folderID, base).Scan(&queued, &others); err != nil {
		t.Fatalf("read queue: %v", err)
	}
	if queued != waiting+1 || others != 1 {
		t.Errorf("%d shows stay queued, %d of them the matched one outside the scope; want %d and 1", queued, others, waiting+1)
	}
}
