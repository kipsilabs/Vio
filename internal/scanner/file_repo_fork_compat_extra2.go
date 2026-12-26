package scanner

import (
	"context"
	"errors"
	"fmt"
	"time"
)
import (
	"github.com/Silo-Server/silo-server/internal/models"
)

func (r *FileRepository) ListVirtualCandidatesNeedingRefresh(ctx context.Context, window, lead time.Duration, limit int) ([]*models.MediaFile, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("file repository is not configured")
	}
	if window <= 0 || lead <= 0 || limit <= 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+fileColumns+`
		FROM media_files
		WHERE (container = 'virtual' OR file_path LIKE 'virtual://%')
		  AND resolved_url IS NOT NULL
		  AND resolved_url_expires_at IS NOT NULL
		  AND resolved_url_expires_at > NOW()
		  AND resolved_url_expires_at <= NOW() + make_interval(secs => $1)
		  AND updated_at >= NOW() - make_interval(secs => $2)
		ORDER BY resolved_url_expires_at ASC
		LIMIT $3`,
		lead.Seconds(), window.Seconds(), limit)
	if err != nil {
		return nil, fmt.Errorf("list virtual candidates needing refresh: %w", err)
	}
	defer rows.Close()
	return scanMediaFiles(rows)
}

// VirtualProviderIdentity is one virtual candidate's durable provider identity,
// in the same tier order the resolver's dedup key uses. It is the payload the
// identity backfill writes onto a legacy row.

type VirtualProviderIdentity struct {
	VideoHash   string
	GUID        string
	ReleaseName string
	ReleaseSize int64
}

// ListVirtualIdentityBackfillRows returns one page of virtual candidate rows
// that never carried provider identity: both provider_video_hash and
// provider_guid are NULL or empty. Rows are ordered by id and keyset-paginated
// on afterID so a resumed backfill picks up where it stopped.
//
// A row that already carries a hash or a GUID is never returned, so the page
// shrinks as the backfill fills rows in and a resumed pass never reworks a row
// that already has identity. A non-virtual row is likewise never returned.

func (r *FileRepository) ListVirtualIdentityBackfillRows(ctx context.Context, afterID, limit int) ([]*models.MediaFile, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("file repository is not configured")
	}
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+fileColumns+`
		FROM media_files
		WHERE (container = 'virtual' OR file_path LIKE 'virtual://%')
		  AND virtual_owner_installation_id IS NOT NULL
		  AND (provider_video_hash IS NULL OR provider_video_hash = '')
		  AND (provider_guid IS NULL OR provider_guid = '')
		  AND id > $1
		ORDER BY id ASC
		LIMIT $2`,
		afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list virtual identity backfill rows: %w", err)
	}
	defer rows.Close()
	return scanMediaFiles(rows)
}

// CountVirtualIdentityBackfillRows counts the virtual rows still missing
// provider identity. It is the backfill's progress total and its one-shot gate:
// zero means there is nothing left to backfill.

func (r *FileRepository) CountVirtualIdentityBackfillRows(ctx context.Context) (int, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("file repository is not configured")
	}
	var count int
	if err := r.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM media_files
		WHERE (container = 'virtual' OR file_path LIKE 'virtual://%')
		  AND virtual_owner_installation_id IS NOT NULL
		  AND (provider_video_hash IS NULL OR provider_video_hash = '')
		  AND (provider_guid IS NULL OR provider_guid = '')`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count virtual identity backfill rows: %w", err)
	}
	return count, nil
}

// FillVirtualProviderIdentity writes a confidently matched candidate's durable
// identity onto a legacy virtual row, filling only the tiers the row is
// missing. An existing tier is never overwritten: the write is fenced to rows
// that carry neither a hash nor a GUID, and each column keeps its stored value
// via COALESCE. An identity with no usable tier is a no-op, so the caller can
// never blank an existing value or invent identity from nothing.
//
// expectedFilePath is the listing identity the matcher inspected; a row that
// rotated underneath performs no write, mirroring the other virtual-candidate
// CAS writes. It reports whether a row was actually updated.
