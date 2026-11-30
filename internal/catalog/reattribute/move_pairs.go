package reattribute

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// MovePairs moves all episode-level user state for each pair on the caller's
// transaction, for episodes merged within one series (an episode order
// change finding two rows for one episode). Run covers moves between items.
//
// Ported from upstream internal/catalog/reattribute/reattribute.go:192 for the
// episode order change in internal/metadata. It must stay behaviour-compatible
// with upstream: it delegates to movePairs, which the fork already carries.
func MovePairs(ctx context.Context, tx pgx.Tx, pairs []IDPair) (*Report, error) {
	report := &Report{}
	if len(pairs) == 0 {
		return report, nil
	}
	if err := movePairs(ctx, tx, pairs, report); err != nil {
		return nil, err
	}
	report.EpisodePairsMoved = len(pairs)
	return report, nil
}
