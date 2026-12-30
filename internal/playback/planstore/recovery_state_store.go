package planstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/Silo-Server/silo-server/internal/playback"
)

// AppendRecoveryExclusions unions confirmed exclusions into the attempt's
// durable recovery_state under a row lock. The transaction serializes
// concurrent appends on the attempt row, and the base_revision compare makes a
// writer that read a stale revision lose with ErrRecoveryRevisionConflictV3
// instead of clobbering a newer chain. The merge itself is the shared
// UnionRecoveryExclusions, so the memory and Postgres stores cannot drift.
func (s *Postgres) AppendRecoveryExclusions(ctx context.Context, sessionID string, baseRevision int64, exclusions []playback.RecoveryExclusionV3) (playback.RecoveryStateV3, int64, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var stateJSON []byte
	var revision int64
	err = tx.QueryRow(ctx, `
		SELECT recovery_state, recovery_revision FROM playback_v3_attempts
		WHERE session_id = $1::uuid AND expires_at > NOW()
		FOR UPDATE`, sessionID).Scan(&stateJSON, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return playback.RecoveryStateV3{}, 0, playback.ErrSessionNotFound
	}
	if err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	if baseRevision >= 0 && revision != baseRevision {
		return playback.RecoveryStateV3{}, revision, playback.ErrRecoveryRevisionConflictV3
	}
	var base playback.RecoveryStateV3
	if len(stateJSON) > 0 {
		if err := json.Unmarshal(stateJSON, &base); err != nil {
			return playback.RecoveryStateV3{}, 0, err
		}
	}
	merged := playback.UnionRecoveryExclusions(base, exclusions)
	mergedJSON, err := json.Marshal(merged)
	if err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	var next int64
	if err := tx.QueryRow(ctx, `
		UPDATE playback_v3_attempts
		SET recovery_state = $2, recovery_revision = recovery_revision + 1, updated_at = NOW()
		WHERE session_id = $1::uuid AND expires_at > NOW()
		RETURNING recovery_revision`, sessionID, mergedJSON).Scan(&next); err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	return merged, next, nil
}

func (s *Postgres) AppendRecipeExclusions(ctx context.Context, sessionID string, baseRevision int64, keys []string) (playback.RecoveryStateV3, int64, error) {
	if len(keys) == 0 {
		return playback.RecoveryStateV3{}, 0, nil
	}
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var stateJSON []byte
	var revision int64
	err = tx.QueryRow(ctx, `
		SELECT recovery_state, recovery_revision FROM playback_v3_attempts
		WHERE session_id = $1::uuid AND expires_at > NOW()
		FOR UPDATE`, sessionID).Scan(&stateJSON, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return playback.RecoveryStateV3{}, 0, playback.ErrSessionNotFound
	}
	if err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	if baseRevision >= 0 && revision != baseRevision {
		return playback.RecoveryStateV3{}, revision, playback.ErrRecoveryRevisionConflictV3
	}
	var state playback.RecoveryStateV3
	if len(stateJSON) > 0 {
		if err := json.Unmarshal(stateJSON, &state); err != nil {
			return playback.RecoveryStateV3{}, 0, err
		}
	}
	state.RecipeExclusions = playback.UnionRecipeExclusions(state.RecipeExclusions, keys)
	mergedJSON, err := json.Marshal(state)
	if err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	var next int64
	if err := tx.QueryRow(ctx, `
		UPDATE playback_v3_attempts
		SET recovery_state = $2, recovery_revision = recovery_revision + 1, updated_at = NOW()
		WHERE session_id = $1::uuid AND expires_at > NOW()
		RETURNING recovery_revision`, sessionID, mergedJSON).Scan(&next); err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	return state, next, nil
}

// RecordAudioReconciliation appends the settled reconciliation decision to
// the attempt's durable ledger under a row lock. The transaction serializes
// concurrent records on the attempt row, and the base-revision compare makes
// a writer that read a stale revision lose with
// ErrRecoveryRevisionConflictV3 instead of clobbering a newer decision.
// Recording the same (generation, session, decision, digest) twice is a no-op
// returning the stored ledger: retries and second replicas converge instead of
// minting a second event.
func (s *Postgres) RecordAudioReconciliation(ctx context.Context, sessionID string, baseRevision int64, entry playback.AudioReconcileEntryV3) (playback.AudioReconcileLedgerV3, int64, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return playback.AudioReconcileLedgerV3{}, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var ledgerJSON []byte
	var revision int64
	err = tx.QueryRow(ctx, `
		SELECT audio_reconcile_ledger, COALESCE((audio_reconcile_ledger->>'revision')::bigint, 0) FROM playback_v3_attempts
		WHERE session_id = $1::uuid AND expires_at > NOW()
		FOR UPDATE`, sessionID).Scan(&ledgerJSON, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return playback.AudioReconcileLedgerV3{}, 0, playback.ErrSessionNotFound
	}
	if err != nil {
		return playback.AudioReconcileLedgerV3{}, 0, err
	}
	if baseRevision >= 0 && revision != baseRevision {
		return playback.AudioReconcileLedgerV3{}, revision, playback.ErrRecoveryRevisionConflictV3
	}
	var base playback.AudioReconcileLedgerV3
	if len(ledgerJSON) > 0 {
		if err := json.Unmarshal(ledgerJSON, &base); err != nil {
			return playback.AudioReconcileLedgerV3{}, 0, err
		}
	}
	base.Revision = revision
	merged := playback.AppendAudioReconcileEntry(base, entry)
	if len(merged.Entries) == len(base.Entries) &&
		playback.AudioReconcileLedgerEntriesEqual(merged.Entries, base.Entries) {
		// The same decision is already recorded with the same delivery
		// state: report the stored ledger without taking the write lock's
		// revision. A retry must not look like a new decision to a caller
		// reading the revision it handed back.
		if err := tx.Commit(ctx); err != nil {
			return playback.AudioReconcileLedgerV3{}, 0, err
		}
		return base, revision, nil
	}
	merged.Revision = revision + 1
	mergedJSON, err := json.Marshal(merged)
	if err != nil {
		return playback.AudioReconcileLedgerV3{}, 0, err
	}
	var next int64
	if err := tx.QueryRow(ctx, `
		UPDATE playback_v3_attempts
		SET audio_reconcile_ledger = $2, updated_at = NOW()
		WHERE session_id = $1::uuid AND expires_at > NOW()
		RETURNING (audio_reconcile_ledger->>'revision')::bigint`, sessionID, mergedJSON).Scan(&next); err != nil {
		return playback.AudioReconcileLedgerV3{}, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return playback.AudioReconcileLedgerV3{}, 0, err
	}
	return merged, next, nil
}

// GetAudioReconcileLedger reads the durable reconciliation ledger and its
// revision.
func (s *Postgres) GetAudioReconcileLedger(ctx context.Context, sessionID string) (playback.AudioReconcileLedgerV3, int64, error) {
	var ledgerJSON []byte
	var revision int64
	err := s.db.QueryRow(ctx, `
		SELECT audio_reconcile_ledger, COALESCE((audio_reconcile_ledger->>'revision')::bigint, 0) FROM playback_v3_attempts
		WHERE session_id = $1::uuid AND expires_at > NOW()`, sessionID).Scan(&ledgerJSON, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return playback.AudioReconcileLedgerV3{}, 0, playback.ErrSessionNotFound
	}
	if err != nil {
		return playback.AudioReconcileLedgerV3{}, 0, err
	}
	var ledger playback.AudioReconcileLedgerV3
	if len(ledgerJSON) > 0 {
		if err := json.Unmarshal(ledgerJSON, &ledger); err != nil {
			return playback.AudioReconcileLedgerV3{}, 0, err
		}
	}
	ledger.Revision = revision
	return ledger, revision, nil
}

// GetRecoveryState reads the durable exclusion chain and its revision.
func (s *Postgres) GetRecoveryState(ctx context.Context, sessionID string) (playback.RecoveryStateV3, int64, error) {
	var stateJSON []byte
	var revision int64
	err := s.db.QueryRow(ctx, `
		SELECT recovery_state, recovery_revision FROM playback_v3_attempts
		WHERE session_id = $1::uuid AND expires_at > NOW()`, sessionID).Scan(&stateJSON, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return playback.RecoveryStateV3{}, 0, playback.ErrSessionNotFound
	}
	if err != nil {
		return playback.RecoveryStateV3{}, 0, err
	}
	var state playback.RecoveryStateV3
	if len(stateJSON) > 0 {
		if err := json.Unmarshal(stateJSON, &state); err != nil {
			return playback.RecoveryStateV3{}, 0, err
		}
	}
	return state, revision, nil
}
