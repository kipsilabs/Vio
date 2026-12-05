package scanner

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// insertVirtualBackfillRow stores a provider-backed row without touching the
// disk: its file_path is a virtual:// handle that no local read can open.
func insertVirtualBackfillRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, folderID int, path, container, videoTracks, subtitleTracks string, bitrate int) int {
	t.Helper()
	var id int
	if err := pool.QueryRow(ctx, `
		INSERT INTO media_files (content_id, media_folder_id, file_path, file_size, file_modified_at,
			container, codec_video, bitrate, video_tracks, audio_tracks, subtitle_tracks)
		VALUES ($1, $2, $3, 1000, '2026-01-02T03:04:05Z', $4, 'hevc', $5, $6::jsonb, '[{"codec":"eac3"}]', $7::jsonb)
		RETURNING id`,
		fmt.Sprintf("virtual-backfill-%d", time.Now().UnixNano()), folderID, path, container, bitrate, videoTracks, subtitleTracks,
	).Scan(&id); err != nil {
		t.Fatalf("insert virtual media file %s: %v", path, err)
	}
	return id
}

// The local-file backfills must not pick provider-backed rows: they open
// file_path directly, which a virtual:// handle never satisfies. Both halves
// of the predicate are covered: a virtual:// path and container "virtual".
func TestBackfillsSkipVirtualFilesDB(t *testing.T) {
	ctx := context.Background()
	pool := newScannerTestPool(t)
	folderID := seedDeadRootTestFolder(t, pool, "movies", fmt.Sprintf("virtual-backfill-%d", time.Now().UnixNano()))

	const (
		subripTracks = `[{"index":2,"codec":"subrip"}]`
		hdrTracks    = `[{"codec":"hevc","color_transfer":"smpte2084"}]`
	)
	dir := t.TempDir()

	t.Run("matroska", func(t *testing.T) {
		local := insertMatroskaBackfillRow(t, ctx, pool, filepath.Join(dir, "Matroska (2020).mkv"), 1000, nil, subripTracks)
		virtual := insertVirtualBackfillRow(t, ctx, pool, folderID, "virtual://provider/matroska", "mkv", `[{"codec":"h264"}]`, subripTracks, 0)

		backfiller := NewMatroskaTrackBackfiller(NewFileRepository(pool))
		ids := backfillCandidateIDs(t, ctx, backfiller)
		if !ids[local] {
			t.Fatalf("local file %d is not a Matroska track candidate", local)
		}
		if ids[virtual] {
			t.Fatalf("virtual file %d is a Matroska track candidate", virtual)
		}
	})

	t.Run("hdr10plus", func(t *testing.T) {
		local, _ := insertHDR10PlusBackfillRow(t, ctx, pool, folderID, filepath.Join(dir, "HDR10Plus Local.mkv"), hdrTracks)
		virtualPath := insertVirtualBackfillRow(t, ctx, pool, folderID, "virtual://provider/hdr10plus", "mkv", hdrTracks, `[]`, 0)
		virtualContainer := insertVirtualBackfillRow(t, ctx, pool, folderID, filepath.Join(dir, "HDR10Plus Virtual Container.mkv"), "virtual", hdrTracks, `[]`, 0)

		backfiller := NewHDR10PlusBackfiller(NewFileRepository(pool), "ffprobe")
		backfiller.batch = 10000
		candidates, _, _, err := backfiller.loadCandidates(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[int]bool{}
		for _, c := range candidates {
			ids[c.id] = true
		}
		if !ids[local] {
			t.Fatalf("local file %d is not an HDR10+ candidate", local)
		}
		for _, id := range []int{virtualPath, virtualContainer} {
			if ids[id] {
				t.Fatalf("virtual file %d is an HDR10+ candidate", id)
			}
		}
	})

	t.Run("attachment bitrate", func(t *testing.T) {
		local := insertAttachmentBitrateRow(t, ctx, pool, folderID, filepath.Join(dir, "Attachment Local.mkv"), attachmentBitrateRow{
			container: "mkv", subtitles: `[{"index":2,"codec":"ass"}]`, stored: 8710,
		})
		virtual := insertVirtualBackfillRow(t, ctx, pool, folderID, "virtual://provider/attachments", "mkv", `[{"codec":"h264"}]`, `[{"index":2,"codec":"ass"}]`, 8710)

		backfiller := NewAttachmentBitrateBackfiller(NewFileRepository(pool), "ffprobe")
		backfiller.batch = 10000
		candidates, _, err := backfiller.loadCandidates(ctx, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[int]bool{}
		for _, c := range candidates {
			ids[c.id] = true
		}
		if !ids[local] {
			t.Fatalf("local file %d is not an attachment bitrate candidate", local)
		}
		if ids[virtual] {
			t.Fatalf("virtual file %d is an attachment bitrate candidate", virtual)
		}
	})
}

// An existing virtual retry would otherwise stay listed forever: eachBatch
// returns when loadCandidates finds nothing and never calls finished. The
// cleanup drops only virtual IDs and persists the filtered list.
func TestAttachmentBitrateBackfillDropsVirtualRetriesDB(t *testing.T) {
	ctx := context.Background()
	pool := newScannerTestPool(t)
	resetAttachmentBitrateBackfill(t, ctx, pool)
	t.Cleanup(func() {
		resetAttachmentBitrateBackfill(t, context.Background(), pool)
	})
	folderID := seedDeadRootTestFolder(t, pool, "movies", fmt.Sprintf("virtual-retries-%d", time.Now().UnixNano()))

	local := insertAttachmentBitrateRow(t, ctx, pool, folderID, "/local/retry.mkv", attachmentBitrateRow{
		container: "mkv", subtitles: `[{"index":2,"codec":"ass"}]`, stored: 8710,
	})
	virtual := insertVirtualBackfillRow(t, ctx, pool, folderID, "virtual://provider/retry", "mkv", `[{"codec":"h264"}]`, `[{"index":2,"codec":"ass"}]`, 8710)
	retries := []int64{int64(virtual), int64(local)}
	if _, err := pool.Exec(ctx, `
		UPDATE attachment_bitrate_backfill_state SET retry_media_file_ids = $1::bigint[] WHERE id = 1`, retries); err != nil {
		t.Fatal(err)
	}

	backfiller := NewAttachmentBitrateBackfiller(NewFileRepository(pool), "ffprobe")
	got, err := backfiller.dropVirtualRetries(ctx, retries)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != int64(local) {
		t.Fatalf("dropVirtualRetries = %v, want only local file %d", got, local)
	}
	var stored []int64
	if err := pool.QueryRow(ctx, `SELECT retry_media_file_ids FROM attachment_bitrate_backfill_state WHERE id = 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0] != int64(local) {
		t.Fatalf("persisted retries = %v, want only local file %d", stored, local)
	}

	// An empty list and a list with nothing virtual come back unchanged.
	if got, err := backfiller.dropVirtualRetries(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("dropVirtualRetries(nil) = %v, %v; want empty", got, err)
	}
	if got, err := backfiller.dropVirtualRetries(ctx, []int64{int64(local)}); err != nil || len(got) != 1 || got[0] != int64(local) {
		t.Fatalf("dropVirtualRetries(local) = %v, %v; want it unchanged", got, err)
	}
}
