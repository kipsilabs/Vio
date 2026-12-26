package scanner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// VirtualCandidateDeliveryGrace is how long after a virtual candidate's last
// successful delivery a later failure is forgiven (failed_at is not stamped).
// A release that played recently should not be branded dead because the
// provider flapped today: within the window the row stays selectable and the
// auto-pick keeps preferring it for a re-verify. After the window, an absence
// of fresh delivery evidence means a failure stamps normally. The same window
// guards the transport no-bytes marker.
const VirtualCandidateDeliveryGrace = 7 * 24 * time.Hour

// virtualCandidateFailureGracePredicate is the SQL predicate the transport
// failed_at stamp applies: known-good rows inside the delivery grace are
// skipped, while rows that never delivered (or whose last delivery is stale)
// stamp as before. gracePlaceholder is the 1-based index of the query
// placeholder that carries the grace in seconds, so the one rule can be embedded
// in statements whose placeholders differ. The decode-rejection stamp
// deliberately omits this clause: bytes that cannot be decoded are unplayable
// regardless of delivery evidence. The transport no-bytes marker in NewRouter
// delegates here (MarkVirtualCandidateFailed), so this predicate is the single
// definition of the rule.
func virtualCandidateFailureGracePredicate(gracePlaceholder int) string {
	return fmt.Sprintf(`(last_delivered_at IS NULL OR last_delivered_at < NOW() - make_interval(secs => $%d))`, gracePlaceholder)
}

// MarkVirtualCandidateFailed stamps a virtual candidate row as known-bad after
// a transport produced no bytes (corrupted NZB, dead provider URL). The
// auto-pick skips failed candidates. The verdict survives a provider re-list
// (ReplaceVirtualCandidates no longer clears it): only real delivery
// (MarkVirtualCandidateRecovered), a liveness success
// (ClearVirtualCandidateFailed), or an explicit user retry clears it.
//
// A known-good row (last_delivered_at set) inside VirtualCandidateDeliveryGrace
// is not stamped: the failure is treated as a transient flap and the candidate
// stays eligible for the next auto-pick. This is the "prefer a release that
// once delivered" rule, paired with the retention guard in
// ReplaceVirtualCandidates that never deletes known-good rows.
//
// The write is fenced on the candidate identity the caller actually inspected:
// expectedFilePath must still be the row's file_path and observedFailedAt must
// still be the row's failed_at. A concurrent candidate rotation (the row's
// file_path now points at a replacement candidate) or a newer failure stamp
// therefore makes the write a no-op instead of mis-marking the replacement or
// clearing fresh evidence. This mirrors ReplaceVirtualResultPin's
// `WHERE id=$1 AND file_path=$2` guard.
func (r *FileRepository) MarkVirtualCandidateFailed(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) error {
	_, err := r.MarkVirtualCandidateFailedDetailed(ctx, fileID, expectedFilePath, observedFailedAt)
	return err
}

// MarkVirtualCandidateFailedDetailed stamps a virtual candidate row as
// known-bad, returning whether the update actually committed. A nil error
// from a fenced-out write or a delivery-grace skip returns committed=false.
func (r *FileRepository) MarkVirtualCandidateFailedDetailed(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) (bool, error) {
	return r.markVirtualCandidateFailedDetailed(ctx, fileID, expectedFilePath, observedFailedAt, true)
}

// MarkVirtualCandidateDecodeRejected stamps a virtual candidate row as
// known-bad after a decoder rejected the source, bypassing the delivery grace
// that MarkVirtualCandidateFailed applies. A decode verdict is a statement
// about the bytes themselves — they are unplayable by the executor that just
// tried — so a candidate that delivered recently is still branded dead and the
// auto-pick rotates instead of re-selecting the same undecodable release
// forever. Transport failures keep the grace behavior: a provider flap is
// forgiven for a candidate that demonstrably delivered; an undecodable release
// is not.
//
// The identity/failed_at fence is identical to MarkVirtualCandidateFailed, so a
// rotation or a newer stamp is never mis-marked by a stale verdict.
func (r *FileRepository) MarkVirtualCandidateDecodeRejected(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) error {
	_, err := r.markVirtualCandidateFailedDetailed(ctx, fileID, expectedFilePath, observedFailedAt, false)
	return err
}

// MarkVirtualCandidateProviderFailed stamps a virtual candidate row as
// known-bad after the provider source of truth (AltMount) explicitly reports
// the release failed, bypassing the delivery grace that
// MarkVirtualCandidateFailed applies. The provider's verdict is about the
// released source, not a transient transport flap: a release that delivered a
// short serve before AltMount fast-failed it must disappear from version lists
// and the auto-pick instead of being forgiven for seven days. The
// identity/failed_at fence is identical to MarkVirtualCandidateFailed.
func (r *FileRepository) MarkVirtualCandidateProviderFailed(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) error {
	_, err := r.markVirtualCandidateFailedDetailed(ctx, fileID, expectedFilePath, observedFailedAt, false)
	return err
}

// MarkVirtualCandidateProviderFailedDetailed is the committed-bool form of
// MarkVirtualCandidateProviderFailed.
func (r *FileRepository) MarkVirtualCandidateProviderFailedDetailed(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) (bool, error) {
	return r.markVirtualCandidateFailedDetailed(ctx, fileID, expectedFilePath, observedFailedAt, false)
}

// markVirtualCandidateFailedDetailed is the shared failed_at stamp. applyGrace selects
// the transport rule: true (MarkVirtualCandidateFailed) skips known-good rows
// inside VirtualCandidateDeliveryGrace, false (MarkVirtualCandidateDecodeRejected)
// stamps regardless of delivery evidence. The fence and the placeholder order
// are identical either way; only the grace clause is conditional.
func (r *FileRepository) markVirtualCandidateFailedDetailed(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time, applyGrace bool) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("file repository is not configured")
	}
	if fileID <= 0 {
		return false, nil
	}
	query := `UPDATE media_files SET failed_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND file_path = $2 AND failed_at IS NOT DISTINCT FROM $3`
	args := []any{fileID, expectedFilePath, observedFailedAt}
	if applyGrace {
		query += `
		  AND ` + virtualCandidateFailureGracePredicate(4)
		args = append(args, VirtualCandidateDeliveryGrace.Seconds())
	}
	tag, err := r.pool.Exec(ctx, query, args...)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ClearVirtualCandidateFailed clears the failed_at stamp on a virtual candidate
// row after a liveness check resolved its pinned result successfully, so the
// auto-pick considers it again. No-op when the row is not virtual or has
// vanished.
//
// Like MarkVirtualCandidateFailed, the write is fenced on the candidate
// identity the check inspected: expectedFilePath must still be the row's
// file_path and observedFailedAt must still be the row's failed_at, so a
// concurrent rotation or a newer failure stamp is never cleared by a stale
// success.
func (r *FileRepository) ClearVirtualCandidateFailed(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) error {
	if r == nil || r.pool == nil {
		return errors.New("file repository is not configured")
	}
	if fileID <= 0 {
		return nil
	}
	_, err := r.pool.Exec(ctx, `UPDATE media_files SET failed_at = NULL, updated_at = NOW() WHERE id = $1 AND file_path = $2 AND failed_at IS NOT DISTINCT FROM $3 AND (container = 'virtual' OR file_path LIKE 'virtual://%')`, fileID, expectedFilePath, observedFailedAt)
	return err
}

// MarkVirtualCandidateRecovered records durable delivery evidence for a
// virtual candidate: it clears the failed_at stamp and sets last_delivered_at
// after that candidate actually delivered media bytes to a client. This is the
// transport-delivery counterpart to ClearVirtualCandidateFailed: the caller
// passes the candidate identity the transport served (the row's file_path AT
// DELIVERY TIME, which a session retains even after the row rotates) and the
// failure timestamp observed when the transport started, so the write only
// lands when the row still describes the delivered candidate in the observed
// health state. A rotated row (now describing candidate B) or a newer failure
// stamp on candidate A is never cleared or re-stamped by a late delivery of A.
//
// The two column writes are deliberately one UPDATE: delivery evidence and the
// failed_at clear happen atomically, so a reader never sees a cleared stamp
// without the corresponding delivery timestamp (or vice versa).
func (r *FileRepository) MarkVirtualCandidateRecovered(ctx context.Context, fileID int, deliveredFilePath string, observedFailedAt *time.Time) error {
	if r == nil || r.pool == nil {
		return errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(deliveredFilePath) == "" {
		return nil
	}
	_, err := r.pool.Exec(ctx, `UPDATE media_files SET failed_at = NULL, last_delivered_at = NOW(), updated_at = NOW() WHERE id = $1 AND file_path = $2 AND failed_at IS NOT DISTINCT FROM $3 AND (container = 'virtual' OR file_path LIKE 'virtual://%')`, fileID, deliveredFilePath, observedFailedAt)
	return err
}
