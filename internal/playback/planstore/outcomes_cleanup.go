package planstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// outcomeRetentionDays is how long a refusal row, and a plan row whose
	// session has no history row, are kept.
	outcomeRetentionDays = 90
	// outcomeCleanupBatch is how many plan rows one orphan-cleanup batch checks.
	outcomeCleanupBatch = 5000
)

const (
	// cleanupRefusalsSQL deletes refusals past retention. It resumes after
	// downtime on its own.
	cleanupRefusalsSQL = `DELETE FROM playback_start_refusals WHERE refused_at < now() - make_interval(days => $1)`

	// ensureOutcomeCursorSQL restores the singleton cursor row if it is gone,
	// so an emptied table cannot silently stop the orphan cleanup. Against a
	// row another replica holds locked it does nothing and does not wait.
	ensureOutcomeCursorSQL = `INSERT INTO playback_plan_outcome_cleanup_cursor DEFAULT VALUES ON CONFLICT DO NOTHING`

	// lockOutcomeCursorSQL takes the cursor row for this replica; no row
	// returned means another replica holds it.
	lockOutcomeCursorSQL = `SELECT TRUE FROM playback_plan_outcome_cleanup_cursor WHERE singleton FOR UPDATE SKIP LOCKED`

	// outcomeBatchBoundarySQL returns the created_at of the batch's last row:
	// the 5,000th plan row after the cursor and at or before the cutoff. No
	// row means fewer remain.
	outcomeBatchBoundarySQL = `
SELECT created_at FROM playback_plan_outcomes
WHERE created_at > (SELECT checked_to FROM playback_plan_outcome_cleanup_cursor)
  AND created_at <= now() - make_interval(days => $1)
ORDER BY created_at
OFFSET $2 LIMIT 1`

	outcomeCutoffSQL = `SELECT now() - make_interval(days => $1)`

	// deleteOutcomeOrphansSQL deletes the batch's plan rows with no history row
	// of the same session. Rows sharing the boundary's timestamp are in the
	// batch, so a tie is never skipped.
	deleteOutcomeOrphansSQL = `
DELETE FROM playback_plan_outcomes p
WHERE p.created_at > (SELECT checked_to FROM playback_plan_outcome_cleanup_cursor)
  AND p.created_at <= $1
  AND NOT EXISTS (SELECT 1 FROM admin_playback_history h WHERE h.session_id = p.session_id)`

	advanceOutcomeCursorSQL = `UPDATE playback_plan_outcome_cleanup_cursor SET checked_to = GREATEST(checked_to, $1)`
)

// cleanupStartRefusals deletes refusal rows older than the retention.
func (s *Postgres) cleanupStartRefusals(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, cleanupRefusalsSQL, outcomeRetentionDays); err != nil {
		return fmt.Errorf("delete expired start refusals: %w", err)
	}
	return nil
}

// cleanupPlanOutcomes deletes plan rows older than the retention whose session
// has no history row, one batch per transaction, until a batch is short or the
// context ends. One replica works at a time; the cursor records how far plan
// rows have been checked, so each row is checked once.
func (s *Postgres) cleanupPlanOutcomes(ctx context.Context) error {
	for ctx.Err() == nil {
		more, err := s.cleanupPlanOutcomeBatch(ctx)
		if err != nil {
			return fmt.Errorf("delete orphan plan outcomes: %w", err)
		}
		if !more {
			return nil
		}
	}
	return ctx.Err()
}

// cleanupPlanOutcomeBatch runs one batch and reports whether the batch was
// full, so another may follow.
func (s *Postgres) cleanupPlanOutcomeBatch(ctx context.Context) (bool, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, ensureOutcomeCursorSQL); err != nil {
		return false, err
	}
	var held bool
	if err := tx.QueryRow(ctx, lockOutcomeCursorSQL).Scan(&held); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	full := true
	var boundary time.Time
	err = tx.QueryRow(ctx, outcomeBatchBoundarySQL, outcomeRetentionDays, outcomeCleanupBatch-1).Scan(&boundary)
	if errors.Is(err, pgx.ErrNoRows) {
		full = false
		err = tx.QueryRow(ctx, outcomeCutoffSQL, outcomeRetentionDays).Scan(&boundary)
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, deleteOutcomeOrphansSQL, boundary); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, advanceOutcomeCursorSQL, boundary); err != nil {
		return false, err
	}
	return full, tx.Commit(ctx)
}
