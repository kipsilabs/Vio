package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Silo-Server/silo-server/internal/pathscope"
)

// BookCleanupScope describes the files a book scan can treat as absent.
// A full scan may also clean up rows left behind by removed library roots.
type BookCleanupScope struct {
	Full             bool
	Roots            []string
	ExactPath        string
	ProtectedRoots   []string
	WalkFailureRoots []string
	SeenPaths        map[string]bool
}

// ReconcileBookCleanupTx stages the walk's observations and reconciles book
// memberships and orphans. Trash removal must use the same transaction when
// consulting the staged paths.
func (r *LibraryItemRepository) ReconcileBookCleanupTx(ctx context.Context, tx pgx.Tx, folderID int, scope *BookCleanupScope) (int, int, []string, error) {
	if len(scope.SeenPaths) > 0 {
		// Bytewise keys: building the index by the database's language rules
		// takes several times as long, and only equality is ever asked of it.
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE book_scan_seen_paths (path text COLLATE "C" PRIMARY KEY) ON COMMIT DROP`); err != nil {
			return 0, 0, nil, fmt.Errorf("creating book scan observations: %w", err)
		}
		next, stop := iter.Pull(maps.Keys(scope.SeenPaths))
		defer stop()
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"pg_temp", "book_scan_seen_paths"}, []string{"path"}, pgx.CopyFromFunc(func() ([]any, error) {
			path, ok := next()
			if !ok {
				return nil, nil
			}
			return []any{path}, nil
		})); err != nil {
			return 0, 0, nil, fmt.Errorf("writing book scan observations: %w", err)
		}
	}
	return r.reconcileMembershipsTx(ctx, tx, folderID, nil, scope.ProtectedRoots, scope, reconcileMissingFiles)
}

// EligibleFilesSQL adds the scope for missing-file selection and trash. The
// caller supplies the missing_since check and aliases media_files as mf.
func (scope *BookCleanupScope) EligibleFilesSQL(firstArg int) (string, []any) {
	var sql string
	var args []any
	if !scope.Full {
		clauses, rootArgs := pathscope.RangeCoverageClauses("mf.file_path", scope.Roots, firstArg)
		args = rootArgs
		if scope.ExactPath != "" {
			clauses = append(clauses, fmt.Sprintf("mf.file_path = $%d", firstArg+len(args)))
			args = append(args, scope.ExactPath)
		}
		if len(clauses) == 0 {
			return " AND false", nil
		}
		sql += " AND (" + strings.Join(clauses, " OR ") + ")"
	}
	if clauses, rootArgs := pathscope.CoverageClauses("mf.file_path", scope.ProtectedRoots, firstArg+len(args)); len(clauses) > 0 {
		sql += " AND NOT (" + strings.Join(clauses, " OR ") + ")"
		args = append(args, rootArgs...)
	}
	if keep, keepArgs := scope.keepFilesSQL(firstArg + len(args)); keep != "" {
		sql += " AND NOT (" + keep + ")"
		args = append(args, keepArgs...)
	}
	return sql, args
}

func (scope *BookCleanupScope) keepFilesSQL(firstArg int) (string, []any) {
	clauses, args := pathscope.CoverageClauses("mf.file_path", scope.WalkFailureRoots, firstArg)
	if len(scope.SeenPaths) > 0 {
		clauses = append(clauses, `EXISTS (SELECT 1 FROM pg_temp.book_scan_seen_paths seen WHERE seen.path = mf.file_path)`)
	}
	return strings.Join(clauses, " OR "), args
}

const anyMediaFilePredicate = "TRUE"

func deleteStaleFolderMemberships(ctx context.Context, tx pgx.Tx, folderID int, contentIDs []string, scope *BookCleanupScope, keepAnyFile bool) ([]string, error) {
	args := []any{folderID}
	itemPredicate := ""
	if contentIDs != nil {
		args = append(args, contentIDs)
		itemPredicate = " AND mil.content_id = ANY($2::text[])"
	}
	keepFile := playableFileExists
	sameFolder := " AND mf.media_folder_id = mil.media_folder_id"
	if keepAnyFile {
		sameFolder = ""
		keepFile = anyMediaFilePredicate
	}
	if scope != nil {
		if !scope.Full {
			eligible, eligibleArgs := scope.EligibleFilesSQL(len(args) + 1)
			args = append(args, eligibleArgs...)
			// An item with no file row in any library has nothing outside the
			// scope to protect. An interrupted relink leaves one behind.
			itemPredicate += `
			  AND (EXISTS (
				SELECT 1
				FROM media_files mf
				WHERE mf.media_folder_id = mil.media_folder_id
				  AND mf.content_id = mil.content_id
				  AND mf.missing_since IS NOT NULL` + eligible + `
			  ) OR NOT EXISTS (
				SELECT 1 FROM media_files mf WHERE mf.content_id = mil.content_id
			  ))`
		}
		if keep, keepArgs := scope.keepFilesSQL(len(args) + 1); keep != "" {
			keepFile += " OR " + keep
			args = append(args, keepArgs...)
		}
	}

	// Manga series items (type='manga') are virtual parents with no media_file of
	// their own — their membership is keyed to having chapters, not files. Exclude
	// them here so file-presence reconciliation never sweeps a live series; orphan
	// series (no remaining chapters) are cleaned up separately by the manga scan.
	rows, err := tx.Query(ctx, `
		DELETE FROM media_item_libraries mil
		WHERE mil.media_folder_id = $1`+itemPredicate+`
		  AND NOT EXISTS (
			SELECT 1
			FROM media_files mf
			WHERE mf.content_id = mil.content_id`+sameFolder+`
			  AND (`+keepFile+`)
		  )
		  AND NOT EXISTS (
			SELECT 1
			FROM media_items mi
			WHERE mi.content_id = mil.content_id
			  AND mi.type = 'manga'
		  )
		RETURNING mil.content_id
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("deleting stale folder memberships: %w", err)
	}
	removed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading removed folder memberships: %w", err)
	}
	return removed, nil
}
