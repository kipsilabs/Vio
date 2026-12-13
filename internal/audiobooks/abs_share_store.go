package audiobooks

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
)

// ABSShareStore implements abs.ShareStore against abs_media_item_shares.
type ABSShareStore struct {
	Pool *pgxpool.Pool
}

var _ abs.ShareStore = (*ABSShareStore)(nil)

// CreateShare inserts a share, mapping the table's unique constraints.
func (s *ABSShareStore) CreateShare(ctx context.Context, share abs.MediaItemShare) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO abs_media_item_shares
		  (id, slug, media_item_id, media_item_type, user_id, profile_id, is_downloadable, expires_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6::uuid, $7, $8, $9, $10)`,
		share.ID, share.Slug, share.MediaItemID, share.MediaItemType, share.UserID,
		profileArg(share.ProfileID), share.IsDownloadable, share.ExpiresAt, share.CreatedAt, share.UpdatedAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case "abs_media_item_shares_media_item_id_key":
				return abs.ErrItemAlreadyShared
			case "abs_media_item_shares_slug_key":
				return abs.ErrSlugInUse
			}
		}
		return fmt.Errorf("abs_share_store: create: %w", err)
	}
	return nil
}

// liveShareWhere keeps only shares that have not expired.
const liveShareWhere = ` AND (expires_at IS NULL OR expires_at > now())`

// GetShareBySlug returns the live share with the slug, or abs.ErrNotFound.
func (s *ABSShareStore) GetShareBySlug(ctx context.Context, slug string) (abs.MediaItemShare, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT id, slug, media_item_id, media_item_type, user_id,
		       COALESCE(profile_id::text, ''), is_downloadable, expires_at, created_at, updated_at
		FROM abs_media_item_shares
		WHERE slug = $1`+liveShareWhere, slug)
	var share abs.MediaItemShare
	var userID int
	var expiresAt *time.Time
	if err := row.Scan(&share.ID, &share.Slug, &share.MediaItemID, &share.MediaItemType, &userID,
		&share.ProfileID, &share.IsDownloadable, &expiresAt, &share.CreatedAt, &share.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return abs.MediaItemShare{}, abs.ErrNotFound
		}
		return abs.MediaItemShare{}, fmt.Errorf("abs_share_store: get by slug: %w", err)
	}
	share.UserID = strconv.Itoa(userID)
	share.ExpiresAt = expiresAt
	return share, nil
}

// SharesForItems returns the live share of each book that has one, keyed by
// content id.
func (s *ABSShareStore) SharesForItems(ctx context.Context, contentIDs []string) (map[string]abs.MediaItemShare, error) {
	out := make(map[string]abs.MediaItemShare, len(contentIDs))
	if len(contentIDs) == 0 {
		return out, nil
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id, slug, media_item_id, media_item_type, user_id,
		       COALESCE(profile_id::text, ''), is_downloadable, expires_at, created_at, updated_at
		FROM abs_media_item_shares
		WHERE media_item_id = ANY($1)`+liveShareWhere, contentIDs)
	if err != nil {
		return nil, fmt.Errorf("abs_share_store: shares for items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var share abs.MediaItemShare
		var userID int
		var expiresAt *time.Time
		if err := rows.Scan(&share.ID, &share.Slug, &share.MediaItemID, &share.MediaItemType, &userID,
			&share.ProfileID, &share.IsDownloadable, &expiresAt, &share.CreatedAt, &share.UpdatedAt); err != nil {
			return nil, fmt.Errorf("abs_share_store: shares for items scan: %w", err)
		}
		share.UserID = strconv.Itoa(userID)
		share.ExpiresAt = expiresAt
		out[share.MediaItemID] = share
	}
	return out, rows.Err()
}

// DeleteShare removes a share, reporting whether it existed.
func (s *ABSShareStore) DeleteShare(ctx context.Context, id string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM abs_media_item_shares WHERE id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("abs_share_store: delete: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
