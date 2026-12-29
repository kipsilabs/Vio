package scanner

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Silo-Server/silo-server/internal/pathscope"
)

// scanPresence is the part of a cataloged file's row a full scan needs to
// reconcile files that are gone from disk. A full scan lists it for every file
// under a root before walking, so it stays small; the rest of a file's
// scan state is read a batch at a time (GetScanStateByFolderAndPaths).
type scanPresence struct {
	ID           int
	FilePath     string
	MissingSince *time.Time
}

// scanPresenceColumns selects the path as the listings sort it, so a sort holds
// each path once instead of twice.
const scanPresenceColumns = `id, file_path COLLATE "C" AS file_path, missing_since`

// ListScanPresenceByFolderAndPathPrefix snapshots the same files as
// GetScanStateByFolderAndPathPrefix, in the same order.
func (r *FileRepository) ListScanPresenceByFolderAndPathPrefix(ctx context.Context, folderID int, pathPrefix string) (*scanInventory, error) {
	query, args := folderPathPrefixQuery(scanPresenceColumns, folderID, pathPrefix)
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying scan presence by folder and path prefix: %w", err)
	}
	return scanPresenceRows(rows)
}

// scanInventoryTime returns the database time for a scan to take before it
// walks. Its missing-file pass lists only rows written before then
// (ListScanPresenceWrittenBefore): a row another scan wrote since is a file
// this walk may have missed, and stays that scan's to reconcile.
func (s *Scanner) scanInventoryTime(ctx context.Context) (time.Time, error) {
	var at time.Time
	if s.fileRepo == nil {
		return at, nil
	}
	if err := s.fileRepo.Pool().QueryRow(ctx, `SELECT now()`).Scan(&at); err != nil {
		return at, fmt.Errorf("reading database time: %w", err)
	}
	return at, nil
}

// ListScanPresenceWrittenBefore returns the presence rows of a folder subtree
// that no write has touched at or after before. A scan passes the database
// time it began walking, so rows another scan wrote since stay that scan's.
func (r *FileRepository) ListScanPresenceWrittenBefore(ctx context.Context, folderID int, pathPrefix string, before time.Time) ([]scanPresence, error) {
	clauses, args := pathscope.RangeCoverageClauses("file_path", []string{pathPrefix}, 3)
	query := `SELECT ` + scanPresenceColumns + ` FROM media_files
		WHERE media_folder_id = $1 AND updated_at < $2 AND (` + strings.Join(clauses, " OR ") + `)
		ORDER BY file_path COLLATE "C"`
	rows, err := r.pool.Query(ctx, query, append([]any{folderID, before}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("querying scan presence written before %s: %w", before, err)
	}

	defer rows.Close()
	files := make([]scanPresence, 0)
	for rows.Next() {
		var file scanPresence
		if err := rows.Scan(&file.ID, &file.FilePath, &file.MissingSince); err != nil {
			return nil, fmt.Errorf("scanning scan presence row: %w", err)
		}
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating scan presence rows: %w", err)
	}
	return files, nil
}

// GetScanStateByFolderAndPaths returns the lightweight scan-state rows of the
// folder's files at exactly the given paths. Paths with no row are left out.
func (r *FileRepository) GetScanStateByFolderAndPaths(ctx context.Context, folderID int, paths []string) ([]*scanStateFile, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	query := `SELECT ` + scanStateColumns + ` FROM media_files
		WHERE media_folder_id = $1 AND file_path = ANY($2::text[])`
	rows, err := r.pool.Query(ctx, query, folderID, paths)
	if err != nil {
		return nil, fmt.Errorf("querying scan state by folder and paths: %w", err)
	}
	return scanScanStateRows(rows)
}

// scanPresenceOf returns the presence part of scan-state rows.
func scanPresenceOf(files []*scanStateFile) []scanPresence {
	presence := make([]scanPresence, 0, len(files))
	for _, file := range files {
		presence = append(presence, scanPresence{ID: file.ID, FilePath: file.FilePath, MissingSince: file.MissingSince})
	}
	return presence
}

// A full video scan needs a snapshot from before the walk, without tying up
// a database connection while it reads the filesystem. Adjacent catalog paths
// usually share a directory and title. Store only the bytes that changed, in
// blocks so growing the snapshot never copies the entire inventory.
type scanInventory struct {
	count  int
	blocks []presenceBlock
}

type presenceBlock struct {
	rows     []presenceRow
	suffixes []byte
}

type presenceRow struct {
	id           int
	shared       int // prefix bytes to keep from the preceding path
	end          int // end of this row's suffix in the block
	missingSince *time.Time
}

func scanPresenceRows(rows pgx.Rows) (*scanInventory, error) {
	defer rows.Close()
	var inventory scanInventory
	var id int
	var path pgtype.DriverBytes
	var since *time.Time
	dest := []any{&id, &path, &since}
	var previous, suffixes []byte
	var block *presenceBlock
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scanning scan presence row: %w", err)
		}
		if block == nil || len(block.rows) == cap(block.rows) {
			if block != nil {
				// Reuse one growing buffer. Each completed block keeps only
				// its own suffix bytes, even when path lengths change abruptly.
				block.suffixes = slices.Clone(suffixes)
				suffixes = suffixes[:0]
			}
			// Start small for short scopes, then double up to 1024 rows.
			size := min(max(inventory.count, 8), 1024)
			inventory.blocks = append(inventory.blocks, presenceBlock{rows: make([]presenceRow, 0, size)})
			block = &inventory.blocks[len(inventory.blocks)-1]
		}
		shared := 0
		for shared < len(previous) && shared < len(path) && previous[shared] == path[shared] {
			shared++
		}
		// Both copies must outlive the driver's buffer, reused by Next.
		suffixes = append(suffixes, path[shared:]...)
		block.rows = append(block.rows, presenceRow{id, shared, len(suffixes), since})
		previous = append(previous[:shared], path[shared:]...)
		inventory.count++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating scan presence rows: %w", err)
	}
	if block != nil {
		block.suffixes = slices.Clone(suffixes)
	}
	return &inventory, nil
}

// unseenScanPresence consumes the snapshot, preserving its count, and returns
// cataloged files the walk missed in query order.
// Both sides are sorted bytewise, so try the next entry first. Search the
// entire walk on a mismatch, which a missing or a new file causes.
func unseenScanPresence(existing *scanInventory, walkedPaths []string) []scanPresence {
	if !slices.IsSorted(walkedPaths) {
		// Multiple walk roots are sorted individually. Preserve their
		// original ordering for file processing.
		walkedPaths = slices.Clone(walkedPaths)
		slices.Sort(walkedPaths)
	}
	var path []byte
	unseen := make([]scanPresence, 0, max(0, existing.count-len(walkedPaths)))
	next := 0
	for i, block := range existing.blocks {
		start := 0
		for _, row := range block.rows {
			path = append(path[:row.shared], block.suffixes[start:row.end]...)
			start = row.end
			if next < len(walkedPaths) && walkedPaths[next] == string(path) {
				next++
				continue
			}
			if i, ok := slices.BinarySearchFunc(walkedPaths, path, compareWalkPath); ok {
				next = i + 1
				continue
			}
			unseen = append(unseen, scanPresence{ID: row.id, FilePath: string(path), MissingSince: row.missingSince})
		}
		// If the root was unreachable, every path is copied. Release each
		// block as we go. Only path carries the prefix into the next block.
		existing.blocks[i] = presenceBlock{}
	}
	existing.blocks = nil
	return unseen
}

// Compare directly so a mismatch doesn't allocate a string per row.
func compareWalkPath(name string, path []byte) int {
	if name < string(path) {
		return -1
	}
	if name > string(path) {
		return 1
	}
	return 0
}

// scopedScanKey marks a scan of part of a library: a subtree or one file.
type scopedScanKey struct{}

// withScopedScan marks ctx as a scoped scan unless fullScan is set.
func withScopedScan(ctx context.Context, fullScan bool) context.Context {
	if fullScan {
		return ctx
	}
	return context.WithValue(ctx, scopedScanKey{}, true)
}

// confirmUnchangedFiles is called before a scan skips the unchanged files of
// a book at paths. A full scan may be running beside a scoped scan, and its
// walk can have missed a book that was removed and then put back with its old
// size and modification time. Skipping writes nothing, so that scan would
// still mark the book missing. A scoped scan therefore records that it saw
// the rows present (ConfirmPresent), which leaves them to it
// (ListScanPresenceWrittenBefore, MarkMissingWrittenBefore). A full scan
// writes nothing: only one runs per library on a server, and touching every
// unchanged row would add a write per book to each library scan. A scoped
// scan pays one small write per unchanged book it skips.
//
// It reports false when the book must not be skipped: a row was marked
// missing or moved since the caller read it, so the book is indexed again. A
// failed write is logged and also reports false.
func (s *Scanner) confirmUnchangedFiles(ctx context.Context, folderID int, paths []string) bool {
	if scoped, _ := ctx.Value(scopedScanKey{}).(bool); !scoped || s.fileRepo == nil {
		return true
	}
	ok, err := s.fileRepo.ConfirmPresent(ctx, folderID, paths)
	if err != nil {
		slog.WarnContext(ctx, "scanner: confirming unchanged files failed, indexing them again", "component", "scanner",
			"folder_id", folderID, "files", len(paths), "error", err)
		return false
	}
	return ok
}

// ConfirmPresent records that a scan saw the files at paths on disk by
// updating their rows' updated_at, and reports whether every path still had
// a present row in the folder. A row marked missing is left as it is.
func (r *FileRepository) ConfirmPresent(ctx context.Context, folderID int, paths []string) (bool, error) {
	if len(paths) == 0 {
		return true, nil
	}
	tag, err := r.pool.Exec(ctx, `UPDATE media_files SET updated_at = NOW()
		WHERE media_folder_id = $1 AND file_path = ANY($2) AND missing_since IS NULL`, folderID, paths)
	if err != nil {
		return false, fmt.Errorf("confirming present files: %w", err)
	}
	return tag.RowsAffected() == int64(len(paths)), nil
}
