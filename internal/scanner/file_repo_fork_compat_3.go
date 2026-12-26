package scanner

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/jackc/pgx/v5"
)

func (r *FileRepository) ClearVirtualResultPin(ctx context.Context, fileID int) error {
	if err := r.unpinVirtualResult(ctx, fileID, ""); err != nil {
		return fmt.Errorf("clear virtual result pin for file %d: %w", fileID, err)
	}
	return nil
}

// ReplaceVirtualResultPin conditionally updates a virtual file's path if it still
// matches expectedPath. This prevents concurrent playback sessions or stale attempts
// from clobbering a newer or already-updated file path.
//
// Collision semantics: the unique index media_files_virtual_file_owner_key
// (file_path, virtual_owner_installation_id, media_folder_id) means a replacement
// path can only be written to this row if no sibling row already owns that tuple.
// A unique violation (SQLSTATE 23505) therefore means the winning candidate is a
// separate live row that a concurrent scan/refresh already re-listed. Repointing
// this row would duplicate it and an unpin can collide the same way when the
// neutral path is owned too, so the existing owner row is adopted: the target is
// already pinned there, this row's stale evidence is cleared by id without
// rewriting file_path, and the update reports success. The clear is fenced on the
// losing row's path and updated_at observed before the CAS; if another session
// repaired this row after the collision, the update reports an error and leaves
// the newer path and evidence in place. A collision with no resolvable owner is
// a genuine failure and is returned as an error.

func (r *FileRepository) ReplaceVirtualResultPin(ctx context.Context, fileID int, expectedPath, replacementPath string) (bool, error) {
	res, err := replaceVirtualResultPinWithDB(ctx, r.pool, fileID, expectedPath, replacementPath)
	if err != nil {
		return false, fmt.Errorf("replace virtual result pin for file %d: %w", fileID, err)
	}
	return res.Replaced, nil
}

func replaceVirtualResultPinWithDB(ctx context.Context, db virtualPinDB, fileID int, expectedPath, replacementPath string) (virtualPinUpdate, error) {
	observed, found, err := readVirtualPinRevision(ctx, db, fileID)
	if err != nil {
		return virtualPinUpdate{}, err
	}
	if !found {
		return virtualPinUpdate{}, nil
	}
	tag, err := db.Exec(ctx, `
		UPDATE media_files
		SET file_path = $1,
			-- The replacement is a different provider candidate. Probe and
			-- delivery evidence belongs to the candidate that produced it, so
			-- clear it: otherwise the replacement looks probed and recently
			-- delivered (optimistic-start eligibility) without either.
			probe_updated_at = NULL,
			probe_source = NULL,
			last_delivered_at = NULL,
			resolution = NULL,
			codec_video = NULL,
			codec_audio = NULL,
			audio_channels = NULL,
			container = 'virtual',
			hdr = false,
			bitrate = NULL,
			video_tracks = '[]'::jsonb,
			audio_tracks = '[]'::jsonb,
			subtitle_tracks = '[]'::jsonb,
			-- The stored URL and its expiry describe the old candidate's bytes.
			-- Clearing them with the rest of the evidence means no URL survives
			-- pointing at a path this row no longer describes, and the
			-- durable-resume fast path cannot fire for the replacement until it
			-- has been resolved and probed itself.
			resolved_url = NULL,
			resolved_url_expires_at = NULL
		WHERE id = $2 AND file_path = $3`, replacementPath, fileID, expectedPath)
	if err != nil {
		if isUniqueViolation(err) {
			owner, adoptErr := adoptVirtualPinOwner(ctx, db, fileID, replacementPath, observed)
			if adoptErr != nil {
				return virtualPinUpdate{}, fmt.Errorf("replacement path is owned: %w (after %w)", adoptErr, err)
			}
			// The losing path remains on this row, but no dead URL or probe
			// evidence survives. The live candidate is represented by owner.
			return virtualPinUpdate{Replaced: true, Owner: owner}, nil
		}
		return virtualPinUpdate{}, err
	}
	return virtualPinUpdate{Replaced: tag.RowsAffected() > 0}, nil
}

// PlayableContentID returns the catalog item a media file plays as: its
// episode, otherwise its content item, otherwise its local extra. It returns
// ErrFileNotFound when no file has the id, and "" for an unlinked file.

func virtualNeutralLikePrefix(neutralPath string) string {
	base := neutralPath
	if i := strings.IndexByte(base, '?'); i >= 0 {
		base = base[:i]
	}
	var b strings.Builder
	b.Grow(len(base) + 1)
	for i := 0; i < len(base); i++ {
		switch c := base[i]; c {
		case '\\', '%', '_':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('%')
	return b.String()
}

// GetVirtualCandidateByNeutralPath retrieves a virtual candidate while ignoring
// the provider's rotating result selection. The stored path is matched with a
// left-anchored LIKE so the lookup is sargable; the exact neutral key is then
// confirmed in Go because a bare neutral key is also a prefix of sibling URIs
// (for example a longer content id under the same scheme/host/path).

func (r *FileRepository) GetVirtualCandidateByNeutralPath(ctx context.Context, neutralPath, contentID, episodeID string, ownerInstallationID int) (*models.MediaFile, error) {
	query := `SELECT ` + fileColumns + `
		FROM media_files
		WHERE virtual_owner_installation_id = $1
		  AND content_id = $2
		  AND COALESCE(episode_id, '') = COALESCE($3, '')
		  AND file_path LIKE $4 ESCAPE '\'
		  AND missing_since IS NULL
		ORDER BY id`
	rows, err := r.pool.Query(ctx, query, ownerInstallationID, contentID, episodeID, virtualNeutralLikePrefix(neutralPath))
	if err != nil {
		return nil, fmt.Errorf("querying virtual candidate by neutral path: %w", err)
	}
	defer rows.Close()
	files, err := scanMediaFiles(rows)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if stripVirtualResultParam(file.FilePath) == neutralPath {
			return file, nil
		}
	}
	return nil, ErrFileNotFound
}

// IsActivePath reports whether path is the exact logical path of a media file
// that is still active in the catalog. Scanner paths are authoritative here:
// they deliberately preserve readable symlinks instead of replacing them with
// their physical targets.

func (r *FileRepository) IsActivePath(ctx context.Context, path string) (bool, error) {
	var active bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM media_files
			WHERE file_path = $1
			  AND missing_since IS NULL
		)
	`, path).Scan(&active)
	if err != nil {
		return false, fmt.Errorf("checking active media file path: %w", err)
	}
	return active, nil
}

// IsActiveFile reports whether media file id is still active in the catalog
// at exactly path. Scanner paths are authoritative here, as for IsActivePath.
// The core checks a transcode node's source grant with it: a node may open a
// granted source only while this holds.

func (r *FileRepository) GetByHash(ctx context.Context, hash string) (*models.MediaFile, error) {
	query := `SELECT ` + fileColumns + ` FROM media_files WHERE file_hash = $1 LIMIT 1`
	return scanMediaFile(r.pool.QueryRow(ctx, query, hash))
}

// GetUnmatched returns media files where content_id is absent and the file
// is still present on disk (missing_since IS NULL). Results are capped at
// limit. Files are ordered so never-attempted files are processed first,
// then by ascending ID for deterministic batching.

func (r *FileRepository) GetUnmatched(ctx context.Context, limit int) ([]*models.MediaFile, error) {
	query := `SELECT ` + mfFileColumns + ` FROM media_files mf
		JOIN media_folders folders ON folders.id = mf.media_folder_id
		WHERE (mf.content_id IS NULL OR mf.content_id = '') AND mf.extra_id IS NULL
		  AND mf.missing_since IS NULL
		  AND mf.match_suppressed_at IS NULL
		  AND folders.enabled = true
		ORDER BY mf.match_attempted_at ASC NULLS FIRST, mf.id ASC
		LIMIT $1`
	rows, err := r.pool.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("querying unmatched files: %w", err)
	}
	defer rows.Close()

	return scanMediaFiles(rows)
}

// ClaimUnmatched atomically selects a batch of unmatched files and stamps the
// claim time so concurrent matcher loops do not process the same rows.

func (r *FileRepository) MarkMatchAttempted(ctx context.Context, fileID int) error {
	_, err := r.pool.Exec(ctx,
		"UPDATE media_files SET match_attempted_at = NOW() WHERE id = $1",
		fileID)
	return err
}

// IsMatchSuppressed reports whether a raw unmatched file has been canceled
// from background matching.

func (r *FileRepository) GetUnmatchedByFolderAndPathPrefix(ctx context.Context, folderID int, pathPrefix string, limit int) ([]*models.MediaFile, error) {
	query := `SELECT ` + mfFileColumns + ` FROM media_files mf
		JOIN media_folders folders ON folders.id = mf.media_folder_id
		WHERE mf.media_folder_id = $1
		  AND (mf.content_id IS NULL OR mf.content_id = '') AND mf.extra_id IS NULL
		  AND mf.missing_since IS NULL
		  AND mf.match_suppressed_at IS NULL
		  AND folders.enabled = true
		  AND (mf.file_path = $2 OR mf.file_path LIKE $3 ESCAPE '\')
		ORDER BY mf.id ASC`
	args := []any{folderID, pathPrefix, pathPrefixLike(pathPrefix)}
	if limit > 0 {
		query += ` LIMIT $4`
		args = append(args, limit)
	}
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying unmatched files by path prefix: %w", err)
	}
	defer rows.Close()

	return scanMediaFiles(rows)
}

// ClaimUnmatchedByFolderAndPathPrefix atomically claims unmatched files in a
// subtree. When attemptBefore is non-zero, rows already claimed during the same
// ingest run are excluded so a hard-failing file is attempted at most once.

func (r *FileRepository) ListIDsOutsideRoots(ctx context.Context, folderID int, roots []string) ([]int, error) {
	if len(roots) == 0 {
		rows, err := r.pool.Query(ctx, `SELECT id FROM media_files WHERE media_folder_id = $1 AND (container IS NULL OR container <> 'virtual') AND file_path NOT LIKE 'virtual://%'`, folderID)
		if err != nil {
			return nil, fmt.Errorf("querying file ids outside roots: %w", err)
		}
		defer rows.Close()

		ids := make([]int, 0)
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				return nil, fmt.Errorf("scanning file id outside roots: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterating file ids outside roots: %w", err)
		}
		return ids, nil
	}

	args := make([]any, 0, 1+len(roots)*2)
	args = append(args, folderID)
	coveredClauses, coveredArgs := rootCoverageClauses(roots, 2)
	args = append(args, coveredArgs...)

	query := `SELECT id FROM media_files WHERE media_folder_id = $1 AND (container IS NULL OR container <> 'virtual') AND file_path NOT LIKE 'virtual://%' AND NOT (` + strings.Join(coveredClauses, " OR ") + `)`
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying file ids outside roots: %w", err)
	}
	defer rows.Close()

	ids := make([]int, 0)
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning file id outside roots: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating file ids outside roots: %w", err)
	}
	return ids, nil
}

// GetByFolder returns all media files belonging to the specified folder.

func (r *FileRepository) GetByFolder(ctx context.Context, folderID int) ([]*models.MediaFile, error) {
	query := `SELECT ` + fileColumns + ` FROM media_files WHERE media_folder_id = $1 ORDER BY file_path ASC`
	rows, err := r.pool.Query(ctx, query, folderID)
	if err != nil {
		return nil, fmt.Errorf("querying files by folder: %w", err)
	}
	defer rows.Close()

	return scanMediaFiles(rows)
}

// GetByFolderAndPathPrefix returns all files for a folder that live under a
// subtree path.

func (r *FileRepository) GetByContentIDsPresentation(ctx context.Context, contentIDs []string) (map[string][]*models.MediaFile, error) {
	out := make(map[string][]*models.MediaFile, len(contentIDs))
	if len(contentIDs) == 0 {
		return out, nil
	}
	query := `SELECT ` + fileColumns + ` FROM media_files
		WHERE content_id = ANY($1) AND missing_since IS NULL
		ORDER BY COALESCE(presentation_part_index, 2147483647), file_path ASC, id ASC`
	rows, err := r.pool.Query(ctx, query, contentIDs)
	if err != nil {
		return nil, fmt.Errorf("querying presentation files by content_ids: %w", err)
	}
	defer rows.Close()
	files, err := scanMediaFiles(rows)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f == nil || f.ContentID == "" {
			continue
		}
		out[f.ContentID] = append(out[f.ContentID], f)
	}
	for id, group := range out {
		sortPresentationFiles(group)
		out[id] = group
	}
	return out, nil
}

// sortPresentationFiles orders multipart rows for one content ID: indexed rows
// by part index, then legacy rows without one by natural file path. The SQL
// ordering already places the null-index group last, so this only fixes the
// intra-group lexical order (part10 before part2) that SQL cannot express.

func mergeEpisodeFiles(direct, alias []*models.MediaFile) []*models.MediaFile {
	if len(alias) == 0 {
		return direct
	}
	seen := make(map[int]struct{}, len(direct)+len(alias))
	merged := make([]*models.MediaFile, 0, len(direct)+len(alias))
	for _, files := range [][]*models.MediaFile{direct, alias} {
		for _, file := range files {
			if file == nil {
				continue
			}
			if _, ok := seen[file.ID]; ok {
				continue
			}
			seen[file.ID] = struct{}{}
			merged = append(merged, file)
		}
	}
	return merged
}

// listFilesByEpisodeIDs is the direct media_files lookup behind
// ListByEpisodeIDs. It groups by the served episode ID, so a multi-episode
// file is listed under every requested episode it spans.

func (r *FileRepository) listFilesByEpisodeIDs(ctx context.Context, episodeIDs []string) (map[string][]*models.MediaFile, error) {
	grouped := make(map[string][]*models.MediaFile, len(episodeIDs))
	if len(episodeIDs) == 0 {
		return grouped, nil
	}

	query := `SELECT served.episode_id, ` + mfFileColumns + `
		FROM (` + catalog.ServedEpisodeFilesSQL + `) served(episode_id, file_id)
		JOIN media_files mf ON mf.id = served.file_id
		ORDER BY served.episode_id ASC,
		         CASE WHEN mf.episode_id = served.episode_id THEN 0 ELSE 1 END ASC,
		         mf.id ASC`
	rows, err := r.pool.Query(ctx, query, episodeIDs)
	if err != nil {
		return nil, fmt.Errorf("querying files by episode_ids: %w", err)
	}
	defer rows.Close()

	served := &servedEpisodeRows{Rows: rows}
	files, err := scanMediaFiles(served)
	if err != nil {
		return nil, err
	}
	for i, file := range files {
		grouped[served.episodeIDs[i]] = append(grouped[served.episodeIDs[i]], file)
	}
	return grouped, nil
}

func (r *FileRepository) listAliasFilesByCanonicalEpisodeIDs(ctx context.Context, canonicalEpisodeIDs []string) (map[string][]*models.MediaFile, error) {
	grouped := make(map[string][]*models.MediaFile, len(canonicalEpisodeIDs))
	mappingRows, err := r.pool.Query(ctx, `
		SELECT canonical_episode_id, alias_episode_id
		FROM episode_aliases
		WHERE canonical_episode_id = ANY($1)
		  AND alias_episode_id IS NOT NULL
		ORDER BY canonical_episode_id ASC, alias_episode_id ASC`, canonicalEpisodeIDs)
	if err != nil {
		return nil, fmt.Errorf("querying episode aliases: %w", err)
	}
	aliasToCanonical := make(map[string]string)
	aliasIDs := make([]string, 0, len(canonicalEpisodeIDs))
	for mappingRows.Next() {
		var canonicalID, aliasID string
		if err := mappingRows.Scan(&canonicalID, &aliasID); err != nil {
			mappingRows.Close()
			return nil, fmt.Errorf("scanning episode alias: %w", err)
		}
		if _, ok := aliasToCanonical[aliasID]; ok {
			continue
		}
		aliasToCanonical[aliasID] = canonicalID
		aliasIDs = append(aliasIDs, aliasID)
	}
	if err := mappingRows.Err(); err != nil {
		mappingRows.Close()
		return nil, fmt.Errorf("iterating episode aliases: %w", err)
	}
	mappingRows.Close()
	if len(aliasIDs) == 0 {
		return grouped, nil
	}

	filesByAlias, err := r.listFilesByEpisodeIDs(ctx, aliasIDs)
	if err != nil {
		return nil, err
	}
	for aliasID, files := range filesByAlias {
		canonicalID := aliasToCanonical[aliasID]
		if canonicalID == "" {
			continue
		}
		grouped[canonicalID] = append(grouped[canonicalID], files...)
	}
	for canonicalID := range grouped {
		sort.Slice(grouped[canonicalID], func(i, j int) bool {
			return grouped[canonicalID][i].ID < grouped[canonicalID][j].ID
		})
	}
	return grouped, nil
}

// ListOverlayFilesByEpisodeIDs returns a lightweight media-file projection for
// building overlay summaries, grouped by episode ID.

func (r *FileRepository) ReplaceContentID(ctx context.Context, oldContentID, newContentID string) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE media_files
		SET content_id = $1, updated_at = NOW()
		WHERE content_id = $2
	`, newContentID, oldContentID)
	if err != nil {
		return 0, fmt.Errorf("replacing content_id on files: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// UpdateContentIDByPathPrefix sets content_id on all present (non-missing)
// media files in a folder whose path starts with the given prefix. It returns
// the number of rows affected. This is used by the backfill script to bulk-link
// files under a canonical root to their owning content item.

func (r *FileRepository) UpdateContentIDByPathPrefix(ctx context.Context, folderID int, pathPrefix, contentID string) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE media_files
		SET content_id = $1, updated_at = NOW()
		WHERE media_folder_id = $2
		  AND missing_since IS NULL
		  AND (content_id IS NULL OR content_id = '') AND extra_id IS NULL
		  AND (file_path = $3 OR file_path LIKE $4 ESCAPE '\')
	`, contentID, folderID, pathPrefix, pathPrefixLike(pathPrefix))
	if err != nil {
		return 0, fmt.Errorf("updating content_id by path prefix: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// UpdateContentIDByObservedRootPath assigns one content item to all present
// files under the same observed root path in a media folder. Files an admin
// split pinned with a file-scope identity override keep their item. It returns
// the number of files relinked and the distinct content IDs they were linked
// to before, so the caller can reconcile memberships those items may have lost.

func (r *FileRepository) ClearContentID(ctx context.Context, fileID int) error {
	_, err := r.pool.Exec(ctx,
		"UPDATE media_files SET content_id = NULL, updated_at = NOW() WHERE id = $1",
		fileID)
	return err
}

// ClearContentLinksByPathPrefix removes content and episode link fields for
// present files beneath a specific root path in one media folder.

func (r *FileRepository) FindContentIDByRootPath(ctx context.Context, folderID int, rootPath, preferredType string) (string, error) {
	return findContentIDByRootPath(ctx, r.pool, folderID, rootPath, preferredType)
}

// FindContentIDByRootPathTx is FindContentIDByRootPath within the caller's
// transaction.

func (r *FileRepository) FindContentIDByRootPathTx(ctx context.Context, tx pgx.Tx, folderID int, rootPath, preferredType string) (string, error) {
	return findContentIDByRootPath(ctx, tx, folderID, rootPath, preferredType)
}

func (r *FileRepository) FindContentIDByGroupKey(
	ctx context.Context,
	folderID int,
	groupKeyVersion int,
	contentGroupKey string,
	preferredType string,
) (string, error) {
	query := `SELECT mf.content_id
		FROM media_files mf
		JOIN media_items mi ON mi.content_id = mf.content_id
		WHERE mf.media_folder_id = $1
		  AND mf.group_key_version = $2
		  AND mf.content_group_key = $3
		  AND mf.content_id IS NOT NULL
		  AND mf.missing_since IS NULL
		ORDER BY `

	args := []any{folderID, groupKeyVersion, contentGroupKey}
	if preferredType != "" {
		query += `CASE WHEN mi.type = $4 THEN 0 ELSE 1 END, `
		args = append(args, preferredType)
	}
	query += `CASE WHEN lower(trim(mi.status)) = 'matched' THEN 0 ELSE 1 END,
		mf.id ASC LIMIT 1`

	var contentID string
	err := r.pool.QueryRow(ctx, query, args...).Scan(&contentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("querying content_id by group key: %w", err)
	}
	return contentID, nil
}

// ListBySeriesUnlinked returns media files that have a content_id set but no
// episode_id. These files belong to a series but haven't been linked to a
// specific episode yet.

func (r *FileRepository) listFilesByEpisodeID(ctx context.Context, episodeID string) ([]*models.MediaFile, error) {
	query := `SELECT ` + fileColumns + ` FROM media_files
		WHERE id IN (SELECT served.file_id FROM (` + catalog.ServedEpisodeFilesSQL + `) served(episode_id, file_id))
		ORDER BY CASE WHEN episode_id = ANY($1::text[]) THEN 0 ELSE 1 END ASC, id ASC`
	rows, err := r.pool.Query(ctx, query, []string{episodeID})
	if err != nil {
		return nil, fmt.Errorf("querying files by episode_id: %w", err)
	}
	defer rows.Close()

	return scanMediaFiles(rows)
}

// listAliasFilesByCanonicalEpisodeID returns the present files owned by the
// alias rows of one canonical episode, ordered by file ID.

func (r *FileRepository) listAliasFilesByCanonicalEpisodeID(ctx context.Context, canonicalEpisodeID string) ([]*models.MediaFile, error) {
	query := `SELECT ` + fileColumns + ` FROM media_files
		WHERE episode_id IN (
			SELECT alias_episode_id
			FROM episode_aliases
			WHERE canonical_episode_id = $1
			  AND alias_episode_id IS NOT NULL
		)
		  AND missing_since IS NULL
		ORDER BY id ASC`
	rows, err := r.pool.Query(ctx, query, canonicalEpisodeID)
	if err != nil {
		return nil, fmt.Errorf("querying alias files by canonical episode_id: %w", err)
	}
	defer rows.Close()

	return scanMediaFiles(rows)
}

// FirstDurationsByEpisodeIDs returns the probed duration (seconds) of the
// first live file backing each episode id, using the same "first file with
// duration > 0, ordered by id" rule as the v1 API's contentDurationSeconds.
// Ids with no live probed file are absent from the map. Resolution is
// intentionally not access-scoped; callers have already filtered the items.
