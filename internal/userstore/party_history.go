package userstore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RemovePartyHistory deletes the requesting viewer's copies through the
// removal cutoff. The caller holds the history cutoff lock in this transaction,
// so a party write and a history reset cannot interleave.
func RemovePartyHistory(ctx context.Context, tx pgx.Tx, userID int, profileID string, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `WITH removed AS (
		DELETE FROM watch_together_dismissals WHERE user_id=$1 AND profile_id=$2
		AND content_id=ANY($3::text[]) AND hidden_at<=$4
	) DELETE FROM watch_together_history WHERE user_id=$1 AND profile_id=$2
		AND content_id=ANY($3::text[]) AND updated_at<=$4`, userID, profileID, ids, at)
	if err != nil {
		return fmt.Errorf("delete watch party history: %w", err)
	}
	return nil
}
