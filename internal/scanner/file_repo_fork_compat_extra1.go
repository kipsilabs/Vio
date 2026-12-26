package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)
import (
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/stream"
	"github.com/jackc/pgx/v5"
)

const (
	RawMatchBacklogGeneric   RawMatchBacklogMode = "generic"
	RawMatchBacklogNonSeries RawMatchBacklogMode = "non_series"
	RawMatchBacklogMixed     RawMatchBacklogMode = "mixed"
)

// Pool returns the underlying connection pool (used by tests).

const (
	RawMatchBacklogGeneric   RawMatchBacklogMode = "generic"
	RawMatchBacklogNonSeries RawMatchBacklogMode = "non_series"
	RawMatchBacklogMixed     RawMatchBacklogMode = "mixed"
)

// Pool returns the underlying connection pool (used by tests).

const (
	RawMatchBacklogGeneric   RawMatchBacklogMode = "generic"
	RawMatchBacklogNonSeries RawMatchBacklogMode = "non_series"
	RawMatchBacklogMixed     RawMatchBacklogMode = "mixed"
)

// Pool returns the underlying connection pool (used by tests).

func (r *FileRepository) SetVirtualCandidateStoreWindow(window func() time.Duration) *FileRepository {
	if r == nil {
		return r
	}
	r.virtualCandidateStoreWindow = window
	return r
}

// fileColumns is the list of columns returned by all SELECT queries.

func (r *FileRepository) SaveCopySafetyVerdict(ctx context.Context, id int, multi bool, size int64) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE media_files
		SET copy_safety_multi=$2, copy_safety_checked_size=$3, copy_safety_checked_at=NOW()
		WHERE id=$1`, id, multi, size)
	return err
}

// LoadCopySafetyVerdict returns the persisted multi-PPS verdict for id when a
// scan was recorded for the same file size.

func (r *FileRepository) LoadCopySafetyVerdict(ctx context.Context, id int, size int64) (multi bool, ok bool, err error) {
	var (
		multiVal *bool
		sizeVal  *int64
	)
	err = r.pool.QueryRow(ctx, `
		SELECT copy_safety_multi, copy_safety_checked_size
		FROM media_files
		WHERE id=$1 AND copy_safety_multi IS NOT NULL
		  AND copy_safety_checked_size=$2`, id, size).Scan(&multiVal, &sizeVal)
	if err != nil {
		return false, false, err
	}
	if multiVal == nil || sizeVal == nil || *sizeVal != size {
		return false, false, nil
	}
	return *multiVal, true, nil
}

type fileUpsertCapture struct {
	query string
	args  []any
}

func (c *fileUpsertCapture) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	c.query = query
	c.args = append([]any(nil), args...)
	return c
}

func virtualOwnerInstallationValue(mf models.MediaFile) any {
	if mf.VirtualOwnerInstallationSet || mf.VirtualOwnerInstallationID > 0 {
		return mf.VirtualOwnerInstallationID
	}
	return nil
}

// VirtualCandidate is provider-neutral technical metadata for one ephemeral
// stream choice. URI must remain a canonical virtual:// handle; provider URLs
// are resolved only when playback opens the selected file.

type VirtualCandidate struct {
	OwnerInstallationID int
	URI                 string
	Label               string
	Resolution          string
	CodecVideo          string
	CodecAudio          string
	HDR                 string
	FileSize            int64
	Bitrate             int
	AudioLanguages      []string
	SubtitleLanguages   []string
	AudioChannels       string
	HasAtmos            bool
	Is10Bit             bool
	IsMultiAudio        bool
	VisualTags          []string
	// ResolvedURL is the candidate's provider stream URL, persisted so a later
	// phase can reuse it. It is purely additive to URI. ResolvedURLExpiresAt
	// is the URL's parsed expiry (nil when unparseable).
	ResolvedURL          string
	ResolvedURLExpiresAt *time.Time
	// ProviderVideoHash, ProviderGUID, ProviderReleaseName and
	// ProviderReleaseSize are the candidate's durable identity, in the same
	// tier order as the resolver's dedup key. ProviderReleaseName is always
	// derived when the candidate has any usable name, so every row is
	// re-matchable by at least name+size.
	ProviderVideoHash   string
	ProviderGUID        string
	ProviderReleaseName string
	ProviderReleaseSize int64
	// ProviderRequestHeaders is the relay-forwardable header set (Referer,
	// Origin, User-Agent) the provider URL needs. It is stored with
	// ResolvedURL and preserved on omission, exactly like the URL.
	ProviderRequestHeaders map[string]string
}

// ReplaceVirtualCandidates atomically replaces the just-in-time candidates
// for one canonical source, episode, profile, and plugin owner. Provider result
// IDs can change between requests; replacement prevents stale rows from
// accumulating forever while retaining other profiles and installations.

func (r *FileRepository) ReplaceVirtualCandidates(ctx context.Context, source *models.MediaFile, candidates []VirtualCandidate) error {
	if r == nil || r.pool == nil {
		return errors.New("file repository is not configured")
	}
	if source == nil || source.ContentID == "" {
		return errors.New("virtual candidate source is required")
	}
	if len(candidates) == 0 {
		// An empty listing is a provider hiccup, not a statement that the title
		// lost every release. It must not rewrite, sweep, or otherwise touch the
		// persisted candidate state: a provider that intermittently returns a
		// zero-count answer would otherwise erase a healthy version list. The
		// provider failure is surfaced by the caller, and the next non-empty
		// listing replaces the rows as usual.
		return nil
	}
	if source.VirtualOwnerInstallationID <= 0 {
		for _, candidate := range candidates {
			if candidate.OwnerInstallationID > 0 {
				source.VirtualOwnerInstallationID = candidate.OwnerInstallationID
				break
			}
		}
		if source.VirtualOwnerInstallationID <= 0 && source.ContentID != "" {
			_ = r.pool.QueryRow(ctx, `SELECT COALESCE(virtual_owner_installation_id, 0) FROM media_items WHERE content_id = $1`, source.ContentID).Scan(&source.VirtualOwnerInstallationID)
		}
		if source.VirtualOwnerInstallationID <= 0 {
			_ = r.pool.QueryRow(ctx, `SELECT id FROM plugin_installations WHERE enabled = true ORDER BY id ASC LIMIT 1`).Scan(&source.VirtualOwnerInstallationID)
		}
	}
	if len(candidates) > 50 {
		candidates = candidates[:50]
	}
	group, ok := virtualCandidateGroup(source.FilePath)
	if !ok {
		return errors.New("virtual candidate source URI is invalid")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin virtual candidate replacement: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	keep := make(map[int]struct{}, len(candidates))
	owners := map[int]struct{}{source.VirtualOwnerInstallationID: {}}
	for _, candidate := range candidates {
		ownerInstallationID := candidate.OwnerInstallationID
		if ownerInstallationID <= 0 {
			ownerInstallationID = source.VirtualOwnerInstallationID
		}
		owners[ownerInstallationID] = struct{}{}
		candidateGroup, candidateOK := virtualCandidateGroup(candidate.URI)
		if !candidateOK || candidateGroup != group || !virtualCandidateSelection(candidate.URI) {
			return fmt.Errorf("virtual candidate URI is outside its source group")
		}
		fileSize := candidate.FileSize
		if fileSize < 0 {
			fileSize = 0
		}
		audioTracks, err := json.Marshal(syntheticAudioTracks(candidate))
		if err != nil {
			return fmt.Errorf("marshal virtual candidate audio tracks: %w", err)
		}
		subtitleTracks, err := json.Marshal(languageSubtitleTracks(candidate.SubtitleLanguages))
		if err != nil {
			return fmt.Errorf("marshal virtual candidate subtitle tracks: %w", err)
		}
		videoTracks, err := json.Marshal(syntheticVideoTracks(candidate))
		if err != nil {
			return fmt.Errorf("marshal virtual candidate video tracks: %w", err)
		}
		audioChannels := virtualChannelsCount(candidate.AudioChannels)
		bitrate := candidate.Bitrate
		if bitrate < 0 {
			bitrate = 0
		}
		// The expiry belongs to the URL it was parsed from. A candidate with
		// no URL must not carry an orphan expiry into the row; the update
		// below clears the stored expiry whenever a new URL replaces the old
		// one, so the pair always describes the same URL.
		var resolvedURLExpiresAt *time.Time
		if strings.TrimSpace(candidate.ResolvedURL) != "" {
			resolvedURLExpiresAt = candidate.ResolvedURLExpiresAt
		}
		// Request headers travel with the URL they authenticate. serializeJSONB
		// returns nil for an empty map, so a header-less candidate stores NULL
		// and the re-list preserves any previously stored set.
		providerRequestHeadersJSON, err := serializeJSONB(candidate.ProviderRequestHeaders)
		if err != nil {
			return fmt.Errorf("marshal virtual candidate request headers: %w", err)
		}
		var id int
		err = tx.QueryRow(ctx, `
			-- The provider display label is display-only metadata: it lives in
			-- edition_raw (the version flyout's fallback). Virtual files have no
			-- filename to parse a release name from, so release_name and
			-- release_group stay empty (the column default) on both insert and
			-- conflict update, matching upsertVirtualFileVariant and the cleanup
			-- migration 20260908140000_cleanup_virtual_release_metadata.sql.
			INSERT INTO media_files (
				content_id, episode_id, media_folder_id, file_path, file_size,
				resolution, codec_video, codec_audio, audio_channels, hdr, container, bitrate,
				edition_raw, release_name, release_group, audio_tracks, subtitle_tracks, video_tracks, probe_source,
				probe_updated_at, virtual_owner_installation_id,
				resolved_url, resolved_url_expires_at,
				provider_video_hash, provider_guid, provider_release_name, provider_release_size,
				provider_request_headers
			) VALUES (
				$1, NULLIF($2,''), $3, $4, $5,
				NULLIF($6,''), NULLIF($7,''), NULLIF($8,''), NULLIF($9,0), $10, 'virtual',
				NULLIF($11,0), $12, '', '', $13, $14, $15, 'virtual', NULL, $16,
				NULLIF($17,''), $18,
				NULLIF($19,''), NULLIF($20,''), NULLIF($21,''), NULLIF($22::bigint,0),
				$23
			)
			ON CONFLICT (file_path, virtual_owner_installation_id, media_folder_id)
				WHERE virtual_owner_installation_id IS NOT NULL
			DO UPDATE SET
				content_id=EXCLUDED.content_id,
				episode_id=EXCLUDED.episode_id,
				media_folder_id=EXCLUDED.media_folder_id,
				file_size=EXCLUDED.file_size,
				resolution = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.resolution
					ELSE EXCLUDED.resolution
				END,
				codec_video = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.codec_video
					ELSE EXCLUDED.codec_video
				END,
				codec_audio = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.codec_audio
					ELSE EXCLUDED.codec_audio
				END,
				audio_channels = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.audio_channels
					ELSE EXCLUDED.audio_channels
				END,
				hdr = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.hdr
					ELSE EXCLUDED.hdr
				END,
				container = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.container
					ELSE 'virtual'
				END,
				bitrate = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.bitrate
					ELSE EXCLUDED.bitrate
				END,
				edition_raw=EXCLUDED.edition_raw,
				release_name='',
				release_group='',
				audio_tracks = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.audio_tracks
					ELSE EXCLUDED.audio_tracks
				END,
				subtitle_tracks = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.subtitle_tracks
					ELSE EXCLUDED.subtitle_tracks
				END,
				video_tracks = CASE
					WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.video_tracks
					ELSE EXCLUDED.video_tracks
				END,
				probe_source='virtual',
				-- A re-list that no longer reports a provider URL must not
				-- erase the last resolved one; only a newer successful
				-- resolution overwrites it, and its expiry is replaced with it
				-- so the pair always describes the same URL.
				resolved_url = CASE
					WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.resolved_url
					ELSE media_files.resolved_url
				END,
				resolved_url_expires_at = CASE
					WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.resolved_url_expires_at
					ELSE media_files.resolved_url_expires_at
				END,
				-- Durable identity is preserved when a re-list omits a tier:
				-- a release that once carried a hash keeps it until a newer
				-- listing supplies a replacement.
				provider_video_hash=COALESCE(EXCLUDED.provider_video_hash, media_files.provider_video_hash),
				provider_guid=COALESCE(EXCLUDED.provider_guid, media_files.provider_guid),
				provider_release_name=COALESCE(EXCLUDED.provider_release_name, media_files.provider_release_name),
				provider_release_size=COALESCE(EXCLUDED.provider_release_size, media_files.provider_release_size),
				-- Request headers belong to the stored URL. A re-list that
				-- refreshes the URL replaces the complete header set, including
				-- clearing it when the new URL carries none: a header-less URL
				-- must not inherit the previous URL's credentials. A re-list
				-- that omits the URL preserves the stored set so a
				-- header-authenticated URL is not orphaned.
				provider_request_headers = CASE
					WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.provider_request_headers
					ELSE COALESCE(EXCLUDED.provider_request_headers, media_files.provider_request_headers)
				END,
				-- Registration is not a probe: preserve any existing real probe
				-- timestamp (NULL stays NULL) so the probe repair gate can fill
				-- real track inventory later.
				probe_updated_at = CASE WHEN media_files.probe_updated_at IS NULL THEN NULL ELSE media_files.probe_updated_at END,
				missing_since=NULL,
				-- A re-list is not a recovery. The provider still offering the
				-- release says nothing about the bytes that failed to arrive or
				-- failed to decode, so the persisted verdict survives the
				-- listing. Clearing is the job of MarkVirtualCandidateRecovered
				-- (real delivery), ClearVirtualCandidateFailed (a liveness
				-- success), or an explicit user retry/forced relink. A genuinely
				-- new row is inserted without a failed_at and is unaffected.
				-- Do not bump updated_at when the listing is unchanged: evidence
				-- writers use it as their CAS revision, and repeated discovery
				-- of the same unchanged listing was superseding in-flight probe
				-- writes.
				updated_at = CASE WHEN
					media_files.file_size IS DISTINCT FROM EXCLUDED.file_size
					OR media_files.edition_raw IS DISTINCT FROM EXCLUDED.edition_raw
					OR media_files.resolved_url IS DISTINCT FROM CASE WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.resolved_url ELSE media_files.resolved_url END
					OR media_files.resolved_url_expires_at IS DISTINCT FROM CASE WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.resolved_url_expires_at ELSE media_files.resolved_url_expires_at END
					OR media_files.provider_video_hash IS DISTINCT FROM COALESCE(EXCLUDED.provider_video_hash, media_files.provider_video_hash)
					OR media_files.provider_guid IS DISTINCT FROM COALESCE(EXCLUDED.provider_guid, media_files.provider_guid)
					OR media_files.provider_release_name IS DISTINCT FROM COALESCE(EXCLUDED.provider_release_name, media_files.provider_release_name)
					OR media_files.provider_release_size IS DISTINCT FROM COALESCE(EXCLUDED.provider_release_size, media_files.provider_release_size)
					OR media_files.provider_request_headers IS DISTINCT FROM CASE WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.provider_request_headers ELSE COALESCE(EXCLUDED.provider_request_headers, media_files.provider_request_headers) END
					OR media_files.missing_since IS NOT NULL
					OR (media_files.probe_updated_at IS NULL AND (
						media_files.resolution IS DISTINCT FROM EXCLUDED.resolution
						OR media_files.codec_video IS DISTINCT FROM EXCLUDED.codec_video
						OR media_files.codec_audio IS DISTINCT FROM EXCLUDED.codec_audio
						OR media_files.audio_channels IS DISTINCT FROM EXCLUDED.audio_channels
						OR media_files.hdr IS DISTINCT FROM EXCLUDED.hdr
						OR media_files.container IS DISTINCT FROM 'virtual'
						OR media_files.bitrate IS DISTINCT FROM EXCLUDED.bitrate
						OR media_files.audio_tracks IS DISTINCT FROM EXCLUDED.audio_tracks
						OR media_files.subtitle_tracks IS DISTINCT FROM EXCLUDED.subtitle_tracks
						OR media_files.video_tracks IS DISTINCT FROM EXCLUDED.video_tracks
					))
				THEN NOW() ELSE media_files.updated_at END
			RETURNING id`,
			source.ContentID, source.EpisodeID, source.MediaFolderID, candidate.URI,
			fileSize, candidate.Resolution, candidate.CodecVideo,
			candidate.CodecAudio, audioChannels, candidate.HDR != "", bitrate,
			candidate.Label, audioTracks, subtitleTracks, videoTracks,
			ownerInstallationID,
			candidate.ResolvedURL, resolvedURLExpiresAt,
			candidate.ProviderVideoHash, candidate.ProviderGUID,
			candidate.ProviderReleaseName, candidate.ProviderReleaseSize,
			providerRequestHeadersJSON,
		).Scan(&id)
		if err != nil {
			return fmt.Errorf("upsert virtual candidate: %w", err)
		}
		keep[id] = struct{}{}
	}

	ownerIDs := make([]int64, 0, len(owners))
	for ownerID := range owners {
		ownerIDs = append(ownerIDs, int64(ownerID))
	}
	rows, err := tx.Query(ctx, `
		SELECT id, file_path
		FROM media_files
		WHERE content_id=$1
		  AND COALESCE(episode_id,'')=$2
		  AND media_folder_id=$3
		  AND virtual_owner_installation_id=ANY($4::bigint[])
		  AND (container='virtual' OR file_path LIKE 'virtual://%')`,
		source.ContentID, source.EpisodeID, source.MediaFolderID, ownerIDs)
	if err != nil {
		return fmt.Errorf("list existing virtual candidates: %w", err)
	}
	var stale []int
	for rows.Next() {
		var id int
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return fmt.Errorf("scan existing virtual candidate: %w", err)
		}
		existingGroup, valid := virtualCandidateGroup(path)
		if !valid || existingGroup != group || !virtualCandidateSelection(path) {
			continue
		}
		if _, exists := keep[id]; !exists {
			stale = append(stale, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate existing virtual candidates: %w", err)
	}
	rows.Close()
	if len(stale) > 0 && len(keep) > 0 {
		// Candidate store window. A positive window keeps a listed candidate
		// row around even after the provider's re-list drops it, so a replay of
		// the viewer's saved pick still finds the persisted URL instead of
		// being refused or rotated to a sibling. The window is measured from
		// updated_at (refreshed on every re-list upsert and on a stored-URL
		// refresh), and zero disables it, restoring the sweep below unchanged.
		windowSeconds := 0.0
		if r.virtualCandidateStoreWindow != nil {
			if window := r.virtualCandidateStoreWindow(); window > 0 {
				windowSeconds = window.Seconds()
			}
		}
		// Retention: candidate identity is a provider result id that can churn
		// between listings, but a version a user actually played is recorded as
		// user_watch_progress.last_file_id. Keep stale rows that are still
		// someone's last-played file so a known-working version does not vanish
		// from the version list when the provider re-lists with new result ids.
		// A retained row keeps its failed_at. A failed retained row stays out
		// of the auto-pick (a re-list no longer clears the verdict), and the
		// resolver drops SourceFailed candidates before the version-list sink,
		// so a failed release is neither re-persisted nor offered for manual
		// retry through the version list. Only a real delivery
		// (MarkVirtualCandidateRecovered) or a liveness success
		// (ClearVirtualCandidateFailed) clears the verdict; the next listing
		// then re-adds the release if the provider still offers it.
		//
		// A row that actually delivered media bytes (last_delivered_at set) is
		// retained on the same principle even if no progress row points at it:
		// "once worked" is stronger evidence than "recently listed". These
		// retained rows have no cleanup path here; a future retention TTL may
		// prune them (not implemented).
		if _, err := tx.Exec(ctx, `
			DELETE FROM media_files
			WHERE id = ANY($1::bigint[])
			  AND `+virtualCandidateRetentionSQL("$2"), stale, windowSeconds); err != nil {
			return fmt.Errorf("delete stale virtual candidates: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit virtual candidate replacement: %w", err)
	}
	return nil
}

// upsertVirtualCandidateSQL inserts one virtual candidate row under a source,
// preserving probed evidence and provider identity exactly like the provider
// listing replacement path.

const upsertVirtualCandidateSQL = `
		INSERT INTO media_files (
			content_id, episode_id, media_folder_id, file_path, file_size,
			resolution, codec_video, codec_audio, audio_channels, hdr, container, bitrate,
			edition_raw, release_name, release_group, audio_tracks, subtitle_tracks, video_tracks, probe_source,
			probe_updated_at, virtual_owner_installation_id,
			resolved_url, resolved_url_expires_at,
			provider_video_hash, provider_guid, provider_release_name, provider_release_size,
			provider_request_headers
		) VALUES (
			$1, NULLIF($2,''), $3, $4, $5,
			NULLIF($6,''), NULLIF($7,''), NULLIF($8,''), NULLIF($9,0), $10, 'virtual',
			NULLIF($11,0), $12, '', '', $13, $14, $15, 'virtual', NULL, $16,
			NULLIF($17,''), $18,
			NULLIF($19,''), NULLIF($20,''), NULLIF($21,''), NULLIF($22::bigint,0),
			$23
		)
		ON CONFLICT (file_path, virtual_owner_installation_id, media_folder_id)
			WHERE virtual_owner_installation_id IS NOT NULL
		DO UPDATE SET
			content_id=EXCLUDED.content_id,
			episode_id=EXCLUDED.episode_id,
			media_folder_id=EXCLUDED.media_folder_id,
			file_size=EXCLUDED.file_size,
			resolution = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.resolution ELSE EXCLUDED.resolution END,
			codec_video = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.codec_video ELSE EXCLUDED.codec_video END,
			codec_audio = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.codec_audio ELSE EXCLUDED.codec_audio END,
			audio_channels = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.audio_channels ELSE EXCLUDED.audio_channels END,
			hdr = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.hdr ELSE EXCLUDED.hdr END,
			container = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.container ELSE 'virtual' END,
			bitrate = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.bitrate ELSE EXCLUDED.bitrate END,
			edition_raw=EXCLUDED.edition_raw,
			release_name='', release_group='',
			audio_tracks = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.audio_tracks ELSE EXCLUDED.audio_tracks END,
			subtitle_tracks = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.subtitle_tracks ELSE EXCLUDED.subtitle_tracks END,
			video_tracks = CASE WHEN media_files.probe_updated_at IS NOT NULL THEN media_files.video_tracks ELSE EXCLUDED.video_tracks END,
			probe_source='virtual',
			resolved_url = CASE WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.resolved_url ELSE media_files.resolved_url END,
			resolved_url_expires_at = CASE WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.resolved_url_expires_at ELSE media_files.resolved_url_expires_at END,
			provider_video_hash=COALESCE(EXCLUDED.provider_video_hash, media_files.provider_video_hash),
			provider_guid=COALESCE(EXCLUDED.provider_guid, media_files.provider_guid),
			provider_release_name=COALESCE(EXCLUDED.provider_release_name, media_files.provider_release_name),
			provider_release_size=COALESCE(EXCLUDED.provider_release_size, media_files.provider_release_size),
			provider_request_headers = CASE WHEN EXCLUDED.resolved_url IS NOT NULL THEN EXCLUDED.provider_request_headers ELSE COALESCE(EXCLUDED.provider_request_headers, media_files.provider_request_headers) END,
			probe_updated_at = CASE WHEN media_files.probe_updated_at IS NULL THEN NULL ELSE media_files.probe_updated_at END,
			missing_since=NULL,
			updated_at=NOW()
		RETURNING id`

// virtualCandidateOwnerInstallation resolves the owner installation for a
// single candidate upsert, preferring the candidate's own owner, then the
// source row, then the item's stored owner or the first enabled installation.

func (r *FileRepository) virtualCandidateOwnerInstallation(ctx context.Context, source *models.MediaFile, candidate VirtualCandidate) int {
	if candidate.OwnerInstallationID > 0 {
		return candidate.OwnerInstallationID
	}
	if source.VirtualOwnerInstallationID > 0 {
		return source.VirtualOwnerInstallationID
	}
	var ownerID int
	if source.ContentID != "" {
		_ = r.pool.QueryRow(ctx, `SELECT COALESCE(virtual_owner_installation_id, 0) FROM media_items WHERE content_id = $1`, source.ContentID).Scan(&ownerID)
	}
	if ownerID <= 0 {
		_ = r.pool.QueryRow(ctx, `SELECT id FROM plugin_installations WHERE enabled = true ORDER BY id ASC LIMIT 1`).Scan(&ownerID)
	}
	source.VirtualOwnerInstallationID = ownerID
	return ownerID
}

// UpsertVirtualCandidate inserts or updates one virtual candidate row under a
// source without sweeping or rewriting the source's other candidates. It is
// used when a completed indexer release becomes a playable version; the
// provider listing replacement path remains ReplaceVirtualCandidates.

func (r *FileRepository) UpsertVirtualCandidate(ctx context.Context, source *models.MediaFile, candidate VirtualCandidate) (int, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("file repository is not configured")
	}
	if source == nil || source.ContentID == "" {
		return 0, errors.New("virtual candidate source is required")
	}
	ownerInstallationID := r.virtualCandidateOwnerInstallation(ctx, source, candidate)
	group, ok := virtualCandidateGroup(source.FilePath)
	if !ok {
		return 0, errors.New("virtual candidate source URI is invalid")
	}
	candidateGroup, candidateOK := virtualCandidateGroup(candidate.URI)
	if !candidateOK || candidateGroup != group || !virtualCandidateSelection(candidate.URI) {
		return 0, errors.New("virtual candidate URI is outside its source group")
	}
	fileSize := max(candidate.FileSize, 0)
	audioTracks, err := json.Marshal(syntheticAudioTracks(candidate)) //nolint:errchkjson // synthetic track slices cannot fail to marshal
	if err != nil {
		return 0, fmt.Errorf("marshal virtual candidate audio tracks: %w", err)
	}
	subtitleTracks, err := json.Marshal(languageSubtitleTracks(candidate.SubtitleLanguages)) //nolint:errchkjson // synthetic track slices cannot fail to marshal
	if err != nil {
		return 0, fmt.Errorf("marshal virtual candidate subtitle tracks: %w", err)
	}
	videoTracks, err := json.Marshal(syntheticVideoTracks(candidate))
	if err != nil {
		return 0, fmt.Errorf("marshal virtual candidate video tracks: %w", err)
	}
	audioChannels := virtualChannelsCount(candidate.AudioChannels)
	bitrate := max(candidate.Bitrate, 0)
	var resolvedURLExpiresAt *time.Time
	if strings.TrimSpace(candidate.ResolvedURL) != "" {
		resolvedURLExpiresAt = candidate.ResolvedURLExpiresAt
	}
	providerRequestHeadersJSON, err := serializeJSONB(candidate.ProviderRequestHeaders)
	if err != nil {
		return 0, fmt.Errorf("marshal virtual candidate request headers: %w", err)
	}
	var id int
	err = r.pool.QueryRow(ctx, upsertVirtualCandidateSQL,
		source.ContentID, source.EpisodeID, source.MediaFolderID, candidate.URI,
		fileSize, candidate.Resolution, candidate.CodecVideo,
		candidate.CodecAudio, audioChannels, candidate.HDR != "", bitrate,
		candidate.Label, audioTracks, subtitleTracks, videoTracks,
		ownerInstallationID,
		candidate.ResolvedURL, resolvedURLExpiresAt,
		candidate.ProviderVideoHash, candidate.ProviderGUID,
		candidate.ProviderReleaseName, candidate.ProviderReleaseSize,
		providerRequestHeadersJSON,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert virtual candidate: %w", err)
	}
	return id, nil
}

// virtualCandidateRetentionSQL returns the SQL predicate that protects a stale
// or dead virtual-candidate row from deletion. windowArg names the placeholder
// carrying the candidate store window in seconds. The re-list sweep in
// ReplaceVirtualCandidates and the dead-candidate prune in
// PruneDeadVirtualCandidates share it, so the two retention rules can never
// drift apart. The predicate assumes the row under test is media_files.id.
//
// A row is retained when any of these hold:
//   - it delivered media bytes (last_delivered_at not null): "once worked" is
//     stronger evidence than "recently listed";
//   - it is still inside the candidate store window (a positive window keeps a
//     listed candidate trusted for replay even after a re-list drops it);
//   - it is some user's last-played file (user_watch_progress.last_file_id);
//   - a live playback attempt's effective_media_file_id points at it (the
//     FK is ON DELETE CASCADE, so deleting the row would destroy live session
//     state; the FK's key-share lock serializes this against a new insert);
//   - an open ABS-compatible session references it (ON DELETE SET NULL, so
//     deleting the row would silently strip a live session's file identity).

func virtualCandidateRetentionSQL(windowArg string) string {
	return `last_delivered_at IS NULL
			  -- Keep a candidate inside the candidate store window: it is still
			  -- trusted for replay even though this listing dropped it. Zero
			  -- seconds disables the clause (updated_at is never in the future).
			  AND updated_at < NOW() - make_interval(secs => ` + windowArg + `)
			  AND NOT EXISTS (
				SELECT 1 FROM user_watch_progress p
				WHERE p.last_file_id = media_files.id
			  )
			  -- Never delete a row a live playback attempt points at. The
			  -- attempt's effective_media_file_id has an ON DELETE CASCADE
			  -- foreign key, so deleting the row would destroy the attempt and
			  -- session state out from under an active stream. The sweep runs on
			  -- every version-list fetch, so without this guard a long session is
			  -- unprotected for most of its life (last_delivered_at is only
			  -- written after a direct stream finishes). The FK's key-share lock
			  -- serializes this against a concurrent attempt insert, so the
			  -- check cannot race a new attempt. The live window matches the
			  -- planstore's retention: an expired attempt is already cleanup.
			  AND NOT EXISTS (
				SELECT 1 FROM playback_v3_attempts a
				WHERE a.expires_at > NOW()
				  AND a.effective_media_file_id = media_files.id
			  )
			  -- The same protection for the ABS-compatible session table: an
			  -- open session references its media file with ON DELETE SET NULL,
			  -- so deleting the row silently strips a live session's file
			  -- identity.
			  AND NOT EXISTS (
				SELECT 1 FROM abs_playback_sessions s
				WHERE s.media_file_id = media_files.id
				  AND s.closed_at IS NULL
			  )`
}

// virtualCandidateWindowSeconds returns the configured candidate store window
// in seconds, or zero when the window is disabled (nil reader or non-positive
// value). The retention predicate treats zero as "no window protection".

func (r *FileRepository) virtualCandidateWindowSeconds() float64 {
	if r == nil || r.virtualCandidateStoreWindow == nil {
		return 0
	}
	if window := r.virtualCandidateStoreWindow(); window > 0 {
		return window.Seconds()
	}
	return 0
}

// PruneDeadAbsentVirtualCandidates deletes the named virtual candidate rows
// unless the candidate retention rule protects them. ids are candidate rows the
// refresh has already proven both absent from the fresh listing and dead (a
// failed_at verdict or an AltMount failed verdict); this method re-applies the
// same retention predicate the re-list sweep uses, so a last-played, delivered,
// in-window, or live-session row is never deleted even when dead and absent.
// Passing the caller's evidence rather than re-deriving it keeps the "when in
// doubt, keep" rule in one place: a missed prune is a cosmetic leftover, a
// wrong prune is data loss.
//
// Rows that are not virtual candidates (the provider-neutral source row, a
// local file) are ignored. It returns the number of rows actually deleted.

func (r *FileRepository) PruneDeadAbsentVirtualCandidates(ctx context.Context, ids []int) (int, error) {
	if r == nil || r.pool == nil {
		return 0, errors.New("file repository is not configured")
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM media_files
		WHERE id = ANY($1::bigint[])
		  AND (container = 'virtual' OR file_path LIKE 'virtual://%')
		  AND `+virtualCandidateRetentionSQL("$2"), ids, r.virtualCandidateWindowSeconds())
	if err != nil {
		return 0, fmt.Errorf("prune dead virtual candidates: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func virtualCandidateGroup(raw string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "virtual" || parsed.Host == "" {
		return "", false
	}
	query := parsed.Query()
	query.Del("result")
	parsed.RawQuery = query.Encode()
	parsed.Fragment = ""
	return parsed.String(), true
}

// ListVirtualCandidatesNeedingRefresh returns the virtual candidate rows whose
// signed stored URL is approaching expiry and still inside the candidate store
// window, oldest expiry first. It feeds the bounded background refresh pass.
//
// Selection is deliberately narrow:
//   - only rows that carry a signaled expiry (resolved_url_expires_at) are
//     eligible: a NULL expiry is the durable unsigned-provider case and must
//     never be re-fetched;
//   - already-expired rows are excluded (the pass only pre-warms a live URL);
//   - rows are confined to the trust window (updated_at inside it), so a row
//     the server no longer trusts is never touched;
//   - a zero window or lead matches nothing, so the pass is inert when the
//     window is disabled.
//
// limit caps one pass; the caller also bounds its own batch.
//
// Cooldown ordering note: the refresher holds its per-row failure cooldown in
// memory (it is deliberately not durable — a restart clears it and the next
// pass retries), so this query cannot exclude cooling-down rows itself. The
// caller filters them after the cap. When every row in the batch is cooling
// down the pass cheaply skips them; rows beyond the cap wait for the next
// pass. The per-row cooldown (an hour) is shorter than the pass's lead window
// (two hours), so a skipped row becomes eligible again before its URL lapses.
