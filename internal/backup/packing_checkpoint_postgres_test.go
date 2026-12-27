package backup

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A backup taken mid-pass must not carry progress for omitted data.
func seedPackingProgressCheckpoint(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	dbExec(t, pool, `INSERT INTO marker_packing_cursor
		(through_file_id, rows_scanned, rows_packed, payload_bytes_saved, requires_space_check)
		VALUES (100, 64, 50, 4096, true)`)
}

func requirePackingCheckpointOmittedFromBackup(t *testing.T, src *Source) {
	t.Helper()
	if !slices.Contains(src.Manifest.ExcludedTableData, tableMarkerPackingCursor) {
		t.Fatal("default backup includes progress for omitted fingerprints")
	}
}

// During a rolling upgrade an older writer can save the current schema and its
// checkpoint, but leave out the fingerprint data.
func seedOrphanPackingCheckpoint(t *testing.T, restored *pgxpool.Pool) {
	t.Helper()
	dbExec(t, restored, `INSERT INTO marker_packing_cursor
		(through_file_id, rows_scanned, rows_packed, payload_bytes_saved)
		VALUES (100, 64, 50, 4096)`)
}

func checkPackingCheckpointInterruptedWork(t *testing.T, loader PGLoader, restored *pgxpool.Pool, into, dsn string) {
	t.Helper()
	ctx := t.Context()
	var pending bool
	if err := restored.QueryRow(ctx, `SELECT EXISTS(SELECT FROM marker_packing_cursor)`).Scan(&pending); err != nil || pending {
		t.Fatalf("kept an older writer's orphaned packing checkpoint: pending=%v err=%v", pending, err)
	}
	// A restored pass with data keeps its place, but the source
	// server's disk measurement cannot describe the destination.
	dbExec(t, restored, `INSERT INTO media_intro_fingerprints
		(media_file_id, algorithm_version, config_hash, file_hash, duration_seconds,
		 window_end_seconds, sample_duration_seconds, point_count, fingerprint_format, points)
		SELECT id, 1, 'packing', 'hash', 60, 60, 60, 1, 'chromaprint:raw:uint32le', decode('abcdef01','hex')
		FROM media_files LIMIT 1`)
	dbExec(t, restored, `INSERT INTO marker_packing_cursor
		(through_file_id, rows_packed, requires_space_check, space_retry_at)
		VALUES (100, 50, true, now() + interval '1 minute')`)
	if _, err := loader.InterruptWork(ctx, into, dsn); err != nil {
		t.Fatal(err)
	}
	if err := restored.QueryRow(ctx, `SELECT rows_packed = 50 AND NOT requires_space_check AND space_retry_at IS NULL
		FROM marker_packing_cursor`).Scan(&pending); err != nil || !pending {
		t.Fatalf("restored packing checkpoint must retain progress and discard source disk state: %v", err)
	}
}
