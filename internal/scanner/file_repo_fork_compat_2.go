package scanner

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/stream"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (r *FileRepository) FillVirtualProviderIdentity(ctx context.Context, fileID int, expectedFilePath string, identity VirtualProviderIdentity) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("file repository is not configured")
	}
	if fileID <= 0 || expectedFilePath == "" {
		return false, nil
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE media_files
		SET provider_video_hash = COALESCE(provider_video_hash, NULLIF($2, '')),
		    provider_guid = COALESCE(provider_guid, NULLIF($3, '')),
		    provider_release_name = COALESCE(provider_release_name, NULLIF($4, '')),
		    provider_release_size = COALESCE(provider_release_size, NULLIF($5::bigint, 0))
		WHERE id = $1
		  AND file_path = $6
		  AND (provider_video_hash IS NULL OR provider_video_hash = '')
		  AND (provider_guid IS NULL OR provider_guid = '')
		  AND (NULLIF($2, '') IS NOT NULL
		       OR NULLIF($3, '') IS NOT NULL
		       OR NULLIF($4, '') IS NOT NULL)`,
		fileID, identity.VideoHash, identity.GUID, identity.ReleaseName, identity.ReleaseSize, expectedFilePath)
	if err != nil {
		return false, fmt.Errorf("fill virtual provider identity: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// VirtualCandidateDeliveryGrace is how long after a virtual candidate's last
// successful delivery a later failure is forgiven (failed_at is not stamped).
// A release that played recently should not be branded dead because the
// provider flapped today: within the window the row stays selectable and the
// auto-pick keeps preferring it for a re-verify. After the window, an absence
// of fresh delivery evidence means a failure stamps normally. The same window
// guards the transport no-bytes marker.

const recordVirtualAdoptionRefusalSQL = `
	INSERT INTO virtual_adoption_refusals (file_id, expected_path, refusal_count, expires_at)
	VALUES ($1, $2, 1, now() + ($3 * interval '1 second'))
	ON CONFLICT (file_id, expected_path) DO UPDATE
	SET refusal_count = CASE
	        WHEN virtual_adoption_refusals.expires_at > now()
	        THEN virtual_adoption_refusals.refusal_count + 1
	        ELSE 1
	    END,
	    expires_at = now() + ($3 * interval '1 second')
	RETURNING refusal_count
`

// sweepVirtualAdoptionRefusalsSQL deletes a bounded batch of expired marks so
// the table cannot retain refusal state past its window. It is best-effort and
// intentionally bounded: the sweep runs alongside the rare refusal write, not as
// a table-wide scan.

const sweepVirtualAdoptionRefusalsSQL = `
	DELETE FROM virtual_adoption_refusals
	WHERE ctid IN (
	    SELECT ctid FROM virtual_adoption_refusals
	    WHERE expires_at <= now()
	    LIMIT $1
	)
`

// virtualAdoptionRefusalSweepBatch caps how many expired marks one refusal write
// reclaims.

const virtualAdoptionRefusalSweepBatch = 512

// RecordVirtualAdoptionRefusal atomically increments the durable
// consecutive-refusal count for one virtual row and pinned path and returns the
// new count. It is the cross-replica trigger that reaches the bounded-refusal
// decision: a restarted process or a different replica continues the same count
// instead of restarting at zero, so the durable terminal decision is reached
// regardless of which replica served the earlier refusals. An entry older than
// ttl is treated as absent and restarts at one, so a provider that recovers is
// not permanently treated as stale.
//
// It returns the current database error unchanged; callers must treat a store
// error as a recoverable infrastructure failure, never as a refusal.

func (r *FileRepository) RecordVirtualAdoptionRefusal(ctx context.Context, fileID int, expectedPath string, ttl time.Duration) (int, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(expectedPath) == "" || ttl <= 0 {
		return 0, nil
	}
	var count int
	if err := r.pool.QueryRow(ctx, recordVirtualAdoptionRefusalSQL, fileID, expectedPath, ttl.Seconds()).Scan(&count); err != nil {
		return 0, err
	}
	// Bounded, best-effort reclamation of expired marks; a failure here changes
	// nothing about the count just recorded.
	_, _ = r.pool.Exec(ctx, sweepVirtualAdoptionRefusalsSQL, virtualAdoptionRefusalSweepBatch)
	return count, nil
}

// ClearVirtualAdoptionRefusal drops the durable refusal mark for one row and
// pinned path after a write landed, so the bound resets on success. A missing
// row is not an error.

func (r *FileRepository) ClearVirtualAdoptionRefusal(ctx context.Context, fileID int, expectedPath string) error {
	if r == nil || r.pool == nil {
		return errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(expectedPath) == "" {
		return nil
	}
	_, err := r.pool.Exec(ctx, `DELETE FROM virtual_adoption_refusals WHERE file_id = $1 AND expected_path = $2`, fileID, expectedPath)
	return err
}

// CountVirtualAdoptionRefusal returns the live durable consecutive-refusal count
// for one row and pinned path, or zero when no live mark exists. It never
// increments, so a caller can decide whether the bound was reached without
// itself advancing the count.

func (r *FileRepository) CountVirtualAdoptionRefusal(ctx context.Context, fileID int, expectedPath string) (int, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(expectedPath) == "" {
		return 0, nil
	}
	var count int
	err := r.pool.QueryRow(ctx, `SELECT refusal_count FROM virtual_adoption_refusals WHERE file_id = $1 AND expected_path = $2 AND expires_at > now()`, fileID, expectedPath).Scan(&count)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return count, nil
}

// RecordVirtualAdoptionRefusalTx is RecordVirtualAdoptionRefusal bound to the
// caller's transaction, so the increment commits atomically with the evidence
// write or terminal decision it belongs to. The atomic upsert and TTL semantics
// are identical to the pool variant; the expired-row sweep is deliberately not
// run here (it would acquire a second pooled connection while the transaction is
// open). The caller runs SweepVirtualAdoptionRefusals best-effort after commit.

func (r *FileRepository) RecordVirtualAdoptionRefusalTx(ctx context.Context, tx pgx.Tx, fileID int, expectedPath string, ttl time.Duration) (int, error) {
	if r == nil || tx == nil {
		return 0, errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(expectedPath) == "" || ttl <= 0 {
		return 0, nil
	}
	var count int
	if err := tx.QueryRow(ctx, recordVirtualAdoptionRefusalSQL, fileID, expectedPath, ttl.Seconds()).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// lockVirtualAdoptionRowSQL takes the media_files row lock the locked refusal
// recorder serializes on. It is the same lock the transactional evidence saver
// takes first, so every replica reconciles one row in the same order
// (media_files before virtual_adoption_refusals) and cannot deadlock.

const lockVirtualAdoptionRowSQL = `SELECT id FROM media_files WHERE id = $1 FOR UPDATE`

// RecordVirtualAdoptionRefusalLocked records one consecutive refusal for a
// virtual row and pinned path under the media_files row lock, so a refusal
// increment taken outside the evidence transaction (the same-release sibling
// rotation trigger) serializes on the same row-first order as the evidence write
// and its clear. It reports the live count read under that lock, so a bound
// decision cannot rest on a count a concurrent evidence write or clear has
// already invalidated. A missing row is a no-op: there is nothing to count
// against, and a refusal row for a vanished file would only fail its foreign
// key. The expired-row sweep runs best-effort after commit.

func (r *FileRepository) RecordVirtualAdoptionRefusalLocked(ctx context.Context, fileID int, expectedPath string, ttl time.Duration) (int, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(expectedPath) == "" || ttl <= 0 {
		return 0, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin adoption refusal transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.Background())
		}
	}()

	var lockedID int
	lockErr := tx.QueryRow(ctx, lockVirtualAdoptionRowSQL, fileID).Scan(&lockedID)
	if errors.Is(lockErr, pgx.ErrNoRows) {
		return 0, nil
	}
	if lockErr != nil {
		return 0, fmt.Errorf("lock virtual row for adoption refusal: %w", lockErr)
	}

	count, err := r.RecordVirtualAdoptionRefusalTx(ctx, tx, fileID, expectedPath, ttl)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit adoption refusal transaction: %w", err)
	}
	committed = true
	_, _ = r.pool.Exec(ctx, sweepVirtualAdoptionRefusalsSQL, virtualAdoptionRefusalSweepBatch)
	return count, nil
}

// ClearVirtualAdoptionRefusalTx is ClearVirtualAdoptionRefusal bound to the
// caller's transaction, so a successful evidence write and the exact-pin clear
// commit together. A cancel or database interruption can therefore never leave a
// cleared write behind a still-live threshold, or a live threshold behind a
// committed write.

func (r *FileRepository) ClearVirtualAdoptionRefusalTx(ctx context.Context, tx pgx.Tx, fileID int, expectedPath string) error {
	if r == nil || tx == nil {
		return errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(expectedPath) == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `DELETE FROM virtual_adoption_refusals WHERE file_id = $1 AND expected_path = $2`, fileID, expectedPath)
	return err
}

// SweepVirtualAdoptionRefusals runs the bounded, best-effort reclamation of
// expired refusal marks. The transactional record path hands the sweep to the
// caller's post-commit step so the sweep never holds a second connection inside
// the transaction; a failure changes nothing about any recorded count.

func (r *FileRepository) SweepVirtualAdoptionRefusals(ctx context.Context) error {
	if r == nil || r.pool == nil {
		return errors.New("file repository is not configured")
	}
	_, err := r.pool.Exec(ctx, sweepVirtualAdoptionRefusalsSQL, virtualAdoptionRefusalSweepBatch)
	return err
}

// virtualAdoptionTerminalRefusalSQL stamps the durable terminal refusal for a
// row whose pinned adoption the bounded decision has exhausted. It is fenced on
// the candidate identity AND the evidence revision the decision observed: the
// row is only stamped while it still describes the exact candidate and still
// carries the updated_at/probe_updated_at the decision was taken from. A newer
// evidence write that advanced the row therefore wins over a stale terminal
// instead of being condemned by it. The transport delivery grace is applied like
// MarkVirtualCandidateFailed, so a release that recently delivered is not
// terminally fenced by refusals alone.

var virtualAdoptionTerminalRefusalSQL = `
	UPDATE media_files SET failed_at = NOW(), updated_at = NOW()
	WHERE id = $1
	  AND file_path = $2
	  AND failed_at IS NOT DISTINCT FROM $3
	  AND updated_at = $4
	  AND probe_updated_at IS NOT DISTINCT FROM $5
	  AND (container = 'virtual' OR file_path LIKE 'virtual://%')
	  AND ` + virtualCandidateFailureGracePredicate(6) + `
	RETURNING id
`

// markVirtualAdoptionTerminalRefusal is the shared terminal stamp behind the
// pool and transaction entry points. q is the pool or the caller's transaction;
// it reports whether a marker was installed. A stale revision (a newer evidence
// write committed since the decision) makes the stamp a no-op rather than a
// stale terminal.

func (r *FileRepository) markVirtualAdoptionTerminalRefusal(ctx context.Context, q fileQueryer, fileID int, expectedFilePath string, observedFailedAt *time.Time, observedUpdatedAt time.Time, observedProbeUpdatedAt *time.Time) (bool, error) {
	if r == nil || q == nil {
		return false, errors.New("file repository is not configured")
	}
	if fileID <= 0 || strings.TrimSpace(expectedFilePath) == "" {
		return false, nil
	}
	var id int
	err := q.QueryRow(ctx, virtualAdoptionTerminalRefusalSQL,
		fileID, expectedFilePath, observedFailedAt, observedUpdatedAt, observedProbeUpdatedAt,
		VirtualCandidateDeliveryGrace.Seconds()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// MarkVirtualAdoptionTerminalRefusal installs the revision-fenced terminal
// refusal outside a transaction. It is the non-transactional fast path a caller
// uses when it can pre-empt the write (the args builder); the authoritative
// decision runs inside the evidence transaction.

func (r *FileRepository) MarkVirtualAdoptionTerminalRefusal(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time, observedUpdatedAt time.Time, observedProbeUpdatedAt *time.Time) (bool, error) {
	return r.markVirtualAdoptionTerminalRefusal(ctx, r.pool, fileID, expectedFilePath, observedFailedAt, observedUpdatedAt, observedProbeUpdatedAt)
}

// MarkVirtualAdoptionTerminalRefusalTx is MarkVirtualAdoptionTerminalRefusal
// bound to the caller's transaction, so the terminal verdict commits with the
// refusal count that reached the bound and is serialized on the same row lock as
// the evidence write.

func (r *FileRepository) MarkVirtualAdoptionTerminalRefusalTx(ctx context.Context, tx pgx.Tx, fileID int, expectedFilePath string, observedFailedAt *time.Time, observedUpdatedAt time.Time, observedProbeUpdatedAt *time.Time) (bool, error) {
	return r.markVirtualAdoptionTerminalRefusal(ctx, tx, fileID, expectedFilePath, observedFailedAt, observedUpdatedAt, observedProbeUpdatedAt)
}

func virtualCandidateSelection(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return strings.TrimSpace(parsed.Query().Get("result")) != ""
}

const (
	virtualResolution2160p = "2160p"
	videoRangeHDR          = "HDR"
)

func virtualResolutionDimensions(resolution string) (int, int) {
	switch strings.ToLower(strings.TrimSpace(resolution)) {
	case "4320p", "8k":
		return 7680, 4320
	case virtualResolution2160p, "4k", "uhd":
		return 3840, 2160
	case "1080p", "1080i":
		return 1920, 1080
	case "720p":
		return 1280, 720
	case "480p", "sd":
		return 720, 480
	default:
		return 0, 0
	}
}

func virtualChannelsCount(ch string) int {
	ch = strings.TrimSpace(ch)
	switch {
	case strings.HasPrefix(ch, "7.1"):
		return 8
	case strings.HasPrefix(ch, "5.1"):
		return 6
	case strings.HasPrefix(ch, "2.0") || ch == "2":
		return 2
	case strings.HasPrefix(ch, "1.0") || ch == "1":
		return 1
	default:
		return 0
	}
}

func extractDeclaredDVProfile(label string) int {
	lower := strings.ToLower(label)
	// "dv"/"dovi" followed by digit: "dv8" -> 8, "dovi7" -> 7. A trailing
	// digit boundary prevents "dv80" from matching profile 8.
	for _, p := range []struct {
		prefix  string
		profile int
	}{
		{"dv8", 8},
		{"dv7", 7},
		{"dv5", 5},
		{"dovi8", 8},
		{"dovi7", 7},
		{"dovi5", 5},
	} {
		if idx := strings.Index(lower, p.prefix); idx >= 0 {
			next := lower[idx+len(p.prefix):]
			if next == "" || next[0] < '0' || next[0] > '9' {
				return p.profile
			}
		}
	}
	// "profile 8"/"profile.8" with a digit boundary: "profile 80" must not
	// match profile 8 (a "." separator like "Profile.8.HDR10" is fine).
	for _, p := range []struct {
		prefix  string
		profile int
	}{
		{"profile 8", 8},
		{"profile.8", 8},
		{"profile 7", 7},
		{"profile.7", 7},
		{"profile 5", 5},
		{"profile.5", 5},
	} {
		if idx := strings.Index(lower, p.prefix); idx >= 0 {
			next := lower[idx+len(p.prefix):]
			if next == "" || !isASCIIDigitVirtual(next[0]) {
				return p.profile
			}
		}
	}
	return 0
}

func isASCIIDigitVirtual(b byte) bool { return b >= '0' && b <= '9' }

func syntheticVideoTracks(candidate VirtualCandidate) []models.VideoTrack {
	if candidate.Resolution == "" && candidate.CodecVideo == "" && candidate.HDR == "" && len(candidate.VisualTags) == 0 {
		return []models.VideoTrack{}
	}

	videoCodec := strings.TrimSpace(candidate.CodecVideo)
	width, height := virtualResolutionDimensions(candidate.Resolution)
	bitDepth := 0
	if candidate.Is10Bit {
		bitDepth = 10
	}

	hasDV := false
	hasHDR10Plus := false
	hasHDR10 := false
	hasHLG := false
	hasGenericHDR := false

	for _, tag := range candidate.VisualTags {
		switch strings.ToLower(tag) {
		case "dv":
			hasDV = true
		case "hdr10+":
			hasHDR10Plus = true
		case "hdr10":
			hasHDR10 = true
		case "hlg":
			hasHLG = true
		case "hdr":
			hasGenericHDR = true
		}
	}
	if !hasDV && strings.EqualFold(candidate.HDR, "dv") {
		hasDV = true
	}
	if !hasHDR10Plus && strings.EqualFold(candidate.HDR, "hdr10+") {
		hasHDR10Plus = true
	}
	if !hasHDR10 && strings.EqualFold(candidate.HDR, "hdr10") {
		hasHDR10 = true
	}
	if !hasHLG && strings.EqualFold(candidate.HDR, "hlg") {
		hasHLG = true
	}
	if !hasGenericHDR && strings.EqualFold(candidate.HDR, "hdr") {
		hasGenericHDR = true
	}
	// A Dolby Vision release tag cannot be true of a codec whose bitstream has
	// no way to carry a DV RPU (see playback.CodecCarriesDolbyVisionV3). An
	// "H.264 DV" listing is a mislabel; writing DV onto it would make the
	// planner tone-map an SDR file instead of serving it directly. An unknown
	// codec keeps the declaration.
	if hasDV && videoCodec != "" && !playback.CodecCarriesDolbyVisionV3(videoCodec) {
		hasDV = false
	}

	videoRange := "SDR"
	videoRangeType := "SDR"
	dvProfile := 0
	dolbyVision := ""

	if hasDV {
		videoRange = "DolbyVision"
		dolbyVision = "Dolby Vision"
		dvProfile = extractDeclaredDVProfile(candidate.Label)
		if hasHDR10Plus {
			videoRangeType = "DOVIWithHDR10Plus"
		} else if hasHDR10 {
			videoRangeType = "DOVIWithHDR10"
		} else if hasHLG {
			videoRangeType = "DOVIWithHLG"
		} else {
			videoRangeType = "DOVI"
		}
	} else if hasHDR10Plus {
		videoRange = videoRangeHDR
		videoRangeType = "HDR10Plus"
	} else if hasHDR10 {
		videoRange = videoRangeHDR
		videoRangeType = "HDR10"
	} else if hasHLG {
		videoRange = videoRangeHDR
		videoRangeType = "HLG"
	} else if hasGenericHDR {
		videoRange = videoRangeHDR
		videoRangeType = videoRangeHDR
	}

	bitrate := candidate.Bitrate
	if bitrate <= 0 {
		bitrate = 0
	}
	frameRate := ""

	vt := models.VideoTrack{
		Codec:          videoCodec,
		Width:          width,
		Height:         height,
		BitDepth:       bitDepth,
		FrameRate:      frameRate,
		Bitrate:        bitrate,
		VideoRange:     videoRange,
		VideoRangeType: videoRangeType,
		DVProfile:      dvProfile,
		DolbyVision:    dolbyVision,
		HDR10Plus:      hasHDR10Plus,
	}
	return []models.VideoTrack{vt}
}

func syntheticAudioTracks(candidate VirtualCandidate) []models.AudioTrack {
	codec := strings.TrimSpace(candidate.CodecAudio)
	channels := virtualChannelsCount(candidate.AudioChannels)

	languages := candidate.AudioLanguages
	if len(languages) == 0 {
		if codec != "" || candidate.Resolution != "" {
			t := models.AudioTrack{
				Index:    -1,
				Codec:    codec,
				Channels: channels,
				Default:  true,
			}
			if candidate.HasAtmos {
				t.Title = "Dolby Atmos"
			}
			return []models.AudioTrack{t}
		}
		return []models.AudioTrack{}
	}

	result := make([]models.AudioTrack, 0, len(languages))
	for i, lang := range languages {
		lang = strings.TrimSpace(lang)
		if lang == "" {
			continue
		}
		t := models.AudioTrack{
			Index:    -1,
			Language: lang,
			Codec:    codec,
			Channels: channels,
			Default:  i == 0,
		}
		if candidate.IsMultiAudio {
			t.Languages = languages
		}
		if candidate.HasAtmos {
			t.Title = "Dolby Atmos"
		}
		result = append(result, t)
	}
	return result
}

func languageAudioTracks(languages []string) []models.AudioTrack {
	result := make([]models.AudioTrack, 0, len(languages))
	for _, language := range languages {
		if language = strings.TrimSpace(language); language != "" {
			result = append(result, models.AudioTrack{Language: language})
		}
	}
	return result
}

func languageSubtitleTracks(languages []string) []models.SubtitleTrack {
	// Collapse language aliases onto one entry per base language so a re-list
	// cannot persist two placeholder rows for the same language (for example
	// "EN-US" and "ENG" from a release name).
	deduped := stream.DedupeLanguageAliases(languages)
	result := make([]models.SubtitleTrack, 0, len(deduped))
	for _, language := range deduped {
		result = append(result, models.SubtitleTrack{Language: language})
	}
	return result
}

// identityColumnDefaults normalizes the identity/grouping zero values the way
// every media_files write must persist them. Upsert and UpdateIdentity both go
// through it so the full and metadata-only scan paths converge on identical
// stored values.

func stripVirtualResultParam(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := parsed.Query()
	if strings.TrimSpace(q.Get("result")) == "" {
		return raw
	}
	q.Del("result")
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

// virtualPinDB is the narrow database surface the virtual pin writes need.
// *pgxpool.Pool implements it; tests substitute a scripted fake so the
// collision paths can be exercised without a live Postgres.

type virtualPinDB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// virtualCandidateEvidenceResetSQL clears the probe, delivery and resolved-URL
// evidence a candidate produced and reports the live owner of the target path.
// It deliberately does not touch file_path: a row that lost a path-ownership
// race keeps its dead pin but must not keep a stored URL or evidence that
// describe the candidate that failed.
//
// The owner lookup and the clear are one statement so no repair can commit
// between them: a repair that rotates this row and writes fresh evidence makes
// the revision fence (file_path and updated_at observed before the failed CAS)
// match no row, and the update count stays zero. The caller must treat that as
// a concurrent modification, never as a clean success, so the new evidence is
// never erased. The owner predicate is: the exact target path, the same
// virtual owner installation and media folder, the same content and episode,
// a different row id, and no missing_since stamp.
//
// Placeholders: $1 losing row id, $2 target path, $3 observed file_path,
// $4 observed updated_at.

const virtualCandidateEvidenceResetSQL = `
	WITH owner AS (
		SELECT owner.id, owner.file_path
		FROM media_files current
		JOIN media_files owner
		  ON owner.file_path = $2
		 AND owner.virtual_owner_installation_id IS NOT DISTINCT FROM current.virtual_owner_installation_id
		 AND owner.media_folder_id IS NOT DISTINCT FROM current.media_folder_id
		 AND owner.content_id = current.content_id
		 AND owner.episode_id IS NOT DISTINCT FROM current.episode_id
		 AND owner.id <> current.id
		 AND owner.missing_since IS NULL
		WHERE current.id = $1
		LIMIT 1
	),
	cleared AS (
		UPDATE media_files
		SET probe_updated_at = NULL,
			probe_source = NULL,
			last_delivered_at = NULL,
			resolution = NULL,
			codec_video = NULL,
			codec_audio = NULL,
			audio_channels = NULL,
			container = 'virtual',
			hdr = false,
			bitrate = NULL,
			video_tracks = '[]'::jsonb,
			audio_tracks = '[]'::jsonb,
			subtitle_tracks = '[]'::jsonb,
			resolved_url = NULL,
			resolved_url_expires_at = NULL,
			-- Advance the revision so a stale evidence writer that snapshotted the
			-- pre-reset row cannot CAS its dead evidence back in after the clear.
			updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
		WHERE id = $1
		  AND file_path = $3
		  AND updated_at = $4
		  AND EXISTS (SELECT 1 FROM owner)
		RETURNING id
	)
	SELECT owner.id, owner.file_path, (SELECT count(*) FROM cleared)::int
	FROM owner`

// virtualPinUpdate reports where a pin replacement landed. Replaced is true
// when the requested target is represented in the catalog: either this row
// took the path, or a sibling owner row already held it. Owner is set to that
// sibling when the target path was already owned.

type virtualPinUpdate struct {
	Replaced bool
	Owner    *models.MediaFile
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// errVirtualPinRevisionSuperseded reports that a collision cleanup matched no
// row because the losing row was rotated after the failed CAS. A newer repair
// owns the row now, so its path and evidence must be left alone.

var errVirtualPinRevisionSuperseded = errors.New("virtual pin row changed after the failed update")

// virtualPinRevision is the losing row's state as observed before a pin CAS.
// The collision fallback fences its evidence reset on this revision: only the
// row that lost the CAS may be cleared, and only while it still holds the
// state the caller observed.

type virtualPinRevision struct {
	filePath  string
	updatedAt time.Time
}

// readVirtualPinRevision snapshots the row a pin write is about to CAS. It must
// run before the write: a read after a 23505 could observe a newer repair that
// another session already committed, and clearing against that revision would
// erase the healthy evidence the repair just wrote.

func readVirtualPinRevision(ctx context.Context, db virtualPinDB, fileID int) (virtualPinRevision, bool, error) {
	var rev virtualPinRevision
	err := db.QueryRow(ctx, `
		SELECT file_path, updated_at FROM media_files WHERE id = $1`, fileID).
		Scan(&rev.filePath, &rev.updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return virtualPinRevision{}, false, nil
	}
	if err != nil {
		return virtualPinRevision{}, false, fmt.Errorf("read virtual pin revision: %w", err)
	}
	return rev, true, nil
}

// adoptVirtualPinOwner handles a target path that a sibling already owns. The
// winning candidate is already pinned on that row, so the replacement must not
// be attempted again (the unique index would reject it forever). This row's
// candidate evidence is cleared by id without rewriting file_path: its stored
// URL and probe facts described the candidate that just failed, and keeping
// them would let the durable-resume fast path serve those dead bytes.
//
// The clear is revision-fenced to observed, the state read before the CAS that
// lost. A concurrent repair that rotated this row and committed fresh evidence
// makes the fence miss; that is reported as errVirtualPinRevisionSuperseded
// instead of success so the repair survives.

func adoptVirtualPinOwner(ctx context.Context, db virtualPinDB, fileID int, targetPath string, observed virtualPinRevision) (*models.MediaFile, error) {
	var ownerID int
	var ownerPath string
	var cleared int
	err := db.QueryRow(ctx, virtualCandidateEvidenceResetSQL,
		fileID, targetPath, observed.filePath, observed.updatedAt).
		Scan(&ownerID, &ownerPath, &cleared)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("resolve path owner for %q: no live owner row", targetPath)
	}
	if err != nil {
		return nil, fmt.Errorf("clear stale candidate evidence for %q: %w", targetPath, err)
	}
	if cleared == 0 {
		return nil, fmt.Errorf("%w: %q no longer matches the observed path %q at %s",
			errVirtualPinRevisionSuperseded, targetPath, observed.filePath, observed.updatedAt.Format(time.RFC3339Nano))
	}
	return &models.MediaFile{ID: ownerID, FilePath: ownerPath}, nil
}

// unpinVirtualResult strips the pinned ?result= selection from a virtual
// file's path, preserving every other query parameter. It is a no-op when the
// row vanished, no longer matches expectedPath (CAS), or carries no result
// parameter. expectedPath "" skips the CAS check.
//
// The path is read and then CAS'd in one statement rather than held under a
// row lock: a concurrent rotation makes the CAS match no row, which is already
// the intended no-op. Avoiding a transaction also lets a 23505 be explained by
// an owner lookup instead of aborting the transaction that produced it.
//
// A 23505 here means the neutral no-pin path is also owned by a sibling row
// (a provider re-list materialized it concurrently). The unpinned state already
// exists on that owner, so this row's dead candidate evidence is cleared by id
// and the operation reports success instead of leaving a stale pin behind. The
// clear is fenced on the path and updated_at observed before the failed CAS; a
// concurrent repair of this row is reported as an error and left untouched.

func (r *FileRepository) unpinVirtualResult(ctx context.Context, fileID int, expectedPath string) error {
	return unpinVirtualResultWithDB(ctx, r.pool, fileID, expectedPath)
}

func unpinVirtualResultWithDB(ctx context.Context, db virtualPinDB, fileID int, expectedPath string) error {
	observed, found, err := readVirtualPinRevision(ctx, db, fileID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	currentPath := observed.filePath
	if expectedPath != "" && currentPath != expectedPath {
		return nil
	}
	neutralPath := stripVirtualResultParam(currentPath)
	if neutralPath == currentPath {
		return nil
	}
	_, err = db.Exec(ctx, `
		UPDATE media_files
		SET file_path = $1
		WHERE id = $2 AND file_path = $3`, neutralPath, fileID, currentPath)
	if err != nil {
		if isUniqueViolation(err) {
			if _, adoptErr := adoptVirtualPinOwner(ctx, db, fileID, neutralPath, observed); adoptErr != nil {
				return fmt.Errorf("update path: %w (adopt path owner: %w)", err, adoptErr)
			}
			return nil
		}
		return fmt.Errorf("update path: %w", err)
	}
	return nil
}

// ClearVirtualResultPin strips the pinned ?result= selection from a virtual
// file's path so the next playback re-lists live provider candidates instead
// of resolving a cached link that just failed (expired or 5xx-ing debrid
// links otherwise brick the title: the pin survives every failover). No-op
// when the row has no pin or vanished concurrently.
