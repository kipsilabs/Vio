package catalog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Silo-Server/silo-server/internal/models"
)

const (
	episodeLabelsColumn   = "episode_labels"
	releaseDateTextColumn = columnReleaseDate + "::text"
)

// EpisodeAliasExclusionSQL drops an episode row that is only a layout alias.
// The expression is a fixed column or a package-owned alias, never caller input.
func EpisodeAliasExclusionSQL(episodeIDExpr string) string {
	return fmt.Sprintf(`NOT EXISTS (
		SELECT 1
		FROM episode_aliases ea
		WHERE ea.alias_episode_id = %s
	)`, episodeIDExpr)
}

func appendListedLibraryAccessConditions(keyColumn string, filter AccessFilter, conditions *[]string, args *[]any, argIdx *int) {
	if filter.AllowedLibraryIDs == nil && len(filter.DisabledLibraryIDs) == 0 {
		*conditions = append(*conditions, InSomeLibraryWhere(keyColumn))
		return
	}
	appendLibraryAccessConditions(keyColumn, filter, conditions, args, argIdx)
}

func (r *SearchIndexEventRepository) disabledByActiveProvider() bool {
	return r != nil && r.activeProviderKnown && r.activeProvider != SearchProviderMeilisearch
}

// CustomTags returns the item's custom tags; none for an item that has none
// or does not exist.
func (r *ItemRepository) CustomTags(ctx context.Context, contentID string) ([]string, error) {
	var tags []string
	err := r.pool.QueryRow(ctx, `SELECT custom_tags FROM media_items WHERE content_id = $1`, contentID).Scan(&tags)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading custom tags of %s: %w", contentID, err)
	}
	return tags, nil
}

// getAccessibleByID reads the row and authorizes it in one statement.
func (r *ItemRepository) getAccessibleByID(ctx context.Context, contentID string, filter AccessFilter) (*models.MediaItem, error) {
	items, err := r.GetByIDsWithAccess(ctx, []string{contentID}, filter)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, ErrItemNotFound
	}
	return items[0], nil
}

func (r *ItemRepository) SetEpisodeMetadataState(ctx context.Context, contentID string, incomplete bool, checkedAt *time.Time) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE media_items
		SET episode_metadata_incomplete = $2, episode_metadata_last_checked_at = $3, updated_at = NOW()
		WHERE content_id = $1`, contentID, incomplete, checkedAt)
	if err != nil {
		return fmt.Errorf("setting episode metadata state: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrItemNotFound
	}
	return nil
}

const (
	VirtualRankingSourceProfile = "profile"
	VirtualRankingSourceDefault = "default"
)

type VirtualRankingCriterion struct {
	Attribute string
	Direction string
}

type VirtualRanking struct {
	ProfileLabel string
	Source       string
	Criteria     []VirtualRankingCriterion
}

type VirtualRankingSource func(ctx context.Context, contentID string, files []*models.MediaFile) map[int]VirtualRanking

// EnqueueSearchIndexUpsert queues the upsert event for a title the caller
// writes. Pass the transaction that writes the catalog change, so the event
// commits with it.
func EnqueueSearchIndexUpsert(ctx context.Context, execer itemExecer, contentID string) error {
	return NewSearchIndexEventRepository(nil).EnqueueUpsert(ctx, execer, contentID)
}
