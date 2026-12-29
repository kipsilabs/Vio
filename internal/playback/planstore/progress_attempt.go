package planstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/Silo-Server/silo-server/internal/playback"
)

func (s *Postgres) GetProgressAttempt(ctx context.Context, sessionID string) (*playback.AttemptRecordV3, error) {
	record := playback.AttemptRecordV3{SessionID: sessionID}
	plan, request := &record.CurrentPlan, &record.NormalizedRequest
	err := s.db.QueryRow(ctx, `
		SELECT playback_attempt_id, session_id::text, user_id, profile_id, requested_media_file_id, effective_media_file_id,
		       stopped_at, COALESCE(stop_receipt->>'stop_id', ''), login_session_id, COALESCE(party_preparation_revision, 0),
		       COALESCE(current_plan->>'delivery', ''), (current_plan->'source'->>'duration_seconds')::float8,
		       COALESCE(normalized_request->>'progress_persistence', ''),
		       NULLIF(normalized_request->'watch_party_preparation', 'null'::jsonb),
		       COALESCE(normalized_request->'client_features', '[]'::jsonb),
		       NULLIF(normalized_request->'multipart_start', 'null'::jsonb)
		FROM playback_v3_attempts
		WHERE session_id = $1::uuid AND expires_at > NOW()`, sessionID).Scan(
		&record.PlaybackAttemptID, &record.SessionID, &record.UserID, &record.ProfileID,
		&record.RequestedMediaFileID, &record.EffectiveMediaFileID,
		&record.StoppedAt, &record.StopID, &record.LoginSessionID, &record.PartyPreparationRevision,
		&plan.Delivery, &plan.Source.DurationSeconds,
		&request.ProgressPersistence, &request.WatchPartyPreparation, &request.ClientFeatures, &request.MultipartStart,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, playback.ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// decodePauseSequence reads which sample last changed the pause state. ApplyProgress
// stores it with the sample; a server too old to do so leaves it out.
func decodePauseSequence(data []byte) (int64, error) {
	if len(data) == 0 {
		return 0, nil
	}
	var stored struct {
		PauseSequence int64 `json:"pause_sequence"`
	}
	err := json.Unmarshal(data, &stored)
	return stored.PauseSequence, err
}

func (s *Postgres) ReleaseMultipartHold(ctx context.Context, sessionID string) error {
	_, err := s.db.Exec(ctx, `
		UPDATE playback_v3_attempts SET normalized_request = normalized_request #- '{multipart_start,hold_until_seconds}'
		WHERE session_id = $1::uuid AND normalized_request #> '{multipart_start,hold_until_seconds}' IS NOT NULL`, sessionID)
	return err
}
