package scanner

import (
	"context"
	"errors"
	"time"
)

// ClearVirtualCandidateFailed clears a virtual candidate's failed stamp when
// the row still describes the observed failed candidate.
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
