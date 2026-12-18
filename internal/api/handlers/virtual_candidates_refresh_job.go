package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/adminjob"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/events"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/notifications"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/prowlarr"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/resolver"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/stream"
)

const (
	// virtualIndexerSearchBudget bounds the on-demand indexer search. It is
	// deliberately smaller than one provider request: the search is best-effort
	// and degrades to an altmount-only result rather than holding the job.
	virtualIndexerSearchBudget = 10 * time.Second
	// contentIDKey is the shared log/serialization key for a content id. It is
	// also the JSON field name every catalog event carries.
	contentIDKey = "content_id"
	// episodeIDKey is the shared log/serialization key for an episode id.
	episodeIDKey = "episode_id"
)

// VirtualCandidatesRefreshJobService accepts the asynchronous "Refresh List":
// it validates access through the same watch-detail path the version list uses,
// resolves the item's indexer-search identity once, and queues one job per
// title. A second request for an in-flight title returns the existing job; a
// refresh the caller owns is canceled through CancelRefreshJob instead.
type VirtualCandidatesRefreshJobService struct {
	// Detail validates the target and the caller's access.
	Detail VirtualCandidatesDetailReader
	// Items / Episodes resolve the indexer-search identity.
	Items interface {
		GetByID(ctx context.Context, contentID string) (*models.MediaItem, error)
	}
	Episodes interface {
		GetByID(ctx context.Context, contentID string) (*models.Episode, error)
	}
	// Files resolves the item's media files so the request can name a media
	// folder. Nil disables the lookup; the job resolves the folder from the
	// provider sources instead.
	ContentFiles VirtualCandidateFiles
	EpisodeFiles VirtualCandidateFiles
	// Jobs creates the durable refresh job.
	Jobs *adminjob.Repository
	// CancelRegistry bridges a running refresh's cancellation to its in-process
	// context on this node. Nil (or a job owned by another node) still cancels
	// durably through the job row; the owning runner observes CancelRequested.
	CancelRegistry *adminjob.CancelRegistry
}

// CreateRefreshJob validates the request, builds the job payload, and queues it.
// An in-flight job for the same title is returned as-is so the caller answers
// 202 with the existing job rather than a conflict. Cancellation of an owned
// in-flight refresh is the separate CancelRefreshJob command, so a retried
// start never stops the work it started.
func (s *VirtualCandidatesRefreshJobService) CreateRefreshJob(ctx context.Context, userID int, profileID, contentID string, filter catalog.AccessFilter) (*models.AdminJob, error) {
	if s == nil || s.Jobs == nil || s.Detail == nil {
		return nil, apiError(503, "unavailable", "Virtual candidates refresh is unavailable")
	}
	if _, err := s.Detail.WatchDetail(ctx, userID, profileID, contentID, filter); err != nil {
		return nil, err
	}
	req := adminjob.VirtualCandidatesRefreshRequest{
		ContentID:     contentID,
		UserID:        userID,
		ProfileID:     profileID,
		MediaFolderID: s.firstFolderID(ctx, contentID),
	}
	if episode, err := s.episodeFor(ctx, contentID); err == nil && episode != nil {
		req.EpisodeID = episode.ContentID
		req.SeasonNumber = episode.SeasonNumber
		req.EpisodeNumber = episode.EpisodeNumber
		// An indexer search for an episode queries the series title; release
		// names carry the series name, not the episode name. Fall back to the
		// episode row's own external ids when the series cannot be resolved.
		req.IMDbID = episode.ImdbID
		req.TMDBID = episode.TmdbID
		req.TVDBID = episode.TvdbID
		if series, seriesErr := s.itemFor(ctx, episode.SeriesID); seriesErr == nil && series != nil {
			req.Title = series.Title
			req.Year = int32(series.Year)
			if series.ImdbID != "" {
				req.IMDbID = series.ImdbID
			}
			if series.TmdbID != "" {
				req.TMDBID = series.TmdbID
			}
			if series.TvdbID != "" {
				req.TVDBID = series.TvdbID
			}
		}
	} else if item, err := s.itemFor(ctx, contentID); err == nil && item != nil {
		req.Title = item.Title
		req.Year = int32(item.Year)
		req.IMDbID = item.ImdbID
		req.TMDBID = item.TmdbID
		req.TVDBID = item.TvdbID
	}
	job, err := s.Jobs.CreateVirtualCandidatesRefresh(ctx, userID, req, "Queued virtual candidates refresh")
	if err != nil {
		var conflict *adminjob.ActiveJobConflictError
		if errors.As(err, &conflict) && conflict.Job != nil {
			return conflict.Job, nil
		}
		return nil, apiError(500, "internal_error", "Failed to queue the refresh")
	}
	return job, nil
}

// CancelRefreshJob cancels the caller's in-flight refresh for a title. It is the
// second press of a locked Refresh control: the job is canceled (queued) or
// marked for cancellation (running) and returned so the control can unlock.
// Cancellation is non-destructive to candidates already persisted, and the
// automatic re-listing intervals are untouched. A refresh owned by another
// account is refused, preserving the refusal semantics of a second press that a
// caller has no authority to act on.
func (s *VirtualCandidatesRefreshJobService) CancelRefreshJob(ctx context.Context, userID int, profileID, contentID string, filter catalog.AccessFilter) (*models.AdminJob, error) {
	if s == nil || s.Jobs == nil || s.Detail == nil {
		return nil, apiError(503, "unavailable", "Virtual candidates refresh is unavailable")
	}
	if _, err := s.Detail.WatchDetail(ctx, userID, profileID, contentID, filter); err != nil {
		return nil, err
	}
	active, err := s.Jobs.GetActiveVirtualRefreshByContentID(ctx, contentID)
	if err != nil {
		if errors.Is(err, adminjob.ErrJobNotFound) {
			return nil, apiError(409, "not_cancellable", "There is no refresh to cancel")
		}
		return nil, apiError(500, "internal_error", "Failed to load the refresh")
	}
	if active.CreatedByUserID != userID {
		return nil, apiError(403, "forbidden", "This refresh belongs to another account")
	}
	expiresAt := time.Now().UTC().Add(7 * 24 * time.Hour)
	switch active.Status {
	case adminjob.StatusQueued:
		// A queued job releases its unique active-job lock the moment it turns
		// terminal, so cancel it here rather than waiting for the runner to
		// claim and acknowledge it.
		canceled, cancelErr := s.Jobs.CancelQueued(ctx, active.ID, "Virtual candidates refresh canceled", expiresAt)
		if cancelErr == nil {
			return canceled, nil
		}
		if !errors.Is(cancelErr, adminjob.ErrJobNotCancellable) {
			return nil, apiError(500, "internal_error", "Failed to cancel the refresh")
		}
		// The job advanced to running between the lookup and the cancel; fall
		// through to the running path.
	case adminjob.StatusRunning:
	default:
		return nil, apiError(409, "not_cancellable", "The refresh is no longer running")
	}
	updated, err := s.Jobs.RequestCancellation(ctx, active.ID)
	if err != nil {
		if errors.Is(err, adminjob.ErrJobNotCancellable) || errors.Is(err, adminjob.ErrJobNotFound) {
			return nil, apiError(409, "not_cancellable", "The refresh is no longer running")
		}
		return nil, apiError(500, "internal_error", "Failed to cancel the refresh")
	}
	// Cancel the in-process context promptly on this node; a job running on
	// another node observes the durable CancelRequested through its runner.
	if s.CancelRegistry != nil {
		s.CancelRegistry.Cancel(active.ID)
	}
	return updated, nil
}

func (s *VirtualCandidatesRefreshJobService) itemFor(ctx context.Context, contentID string) (*models.MediaItem, error) {
	if s.Items == nil {
		return nil, nil
	}
	return s.Items.GetByID(ctx, contentID)
}

func (s *VirtualCandidatesRefreshJobService) episodeFor(ctx context.Context, contentID string) (*models.Episode, error) {
	if s.Episodes == nil {
		return nil, nil
	}
	return s.Episodes.GetByID(ctx, contentID)
}

func (s *VirtualCandidatesRefreshJobService) firstFolderID(ctx context.Context, contentID string) int {
	for _, lookup := range []VirtualCandidateFiles{s.ContentFiles, s.EpisodeFiles} {
		if lookup == nil {
			continue
		}
		files, err := lookup(ctx, contentID)
		if err != nil {
			continue
		}
		if folderID := firstMediaFolderID(files); folderID > 0 {
			return folderID
		}
	}
	// A fileless episode has no row of its own to name a library. Its series
	// still owns a virtual source row, so resolve the series and use that
	// source's library for the indexer-release scope.
	if s.ContentFiles == nil || s.Episodes == nil {
		return 0
	}
	episode, err := s.episodeFor(ctx, contentID)
	if err != nil || episode == nil || episode.SeriesID == "" {
		return 0
	}
	files, err := s.ContentFiles(ctx, episode.SeriesID)
	if err != nil {
		return 0
	}
	return firstMediaFolderID(files)
}

func firstMediaFolderID(files []*models.MediaFile) int {
	for _, file := range files {
		if file != nil && file.MediaFolderID > 0 {
			return file.MediaFolderID
		}
	}
	return 0
}

// IndexerReleaseSearcher is the on-demand indexer lookup the refresh job runs.
// It is a narrow slice so the executor can be unit-tested with a fake.
type IndexerReleaseSearcher interface {
	SearchMonitoredReleases(ctx context.Context, item virtuallibrary.MonitoredMedia, episode *virtuallibrary.VirtualEpisode) ([]virtuallibrary.SearchItem, error)
}

// VirtualCandidatesRefreshExecutor runs the asynchronous refresh pipeline:
// provider re-list and persist first (fatal on failure), then a best-effort
// indexer search whose failure degrades to an altmount-only result, then a
// cleanup pass that prunes dead candidates the fresh listing no longer offers,
// and finally a catalog invalidation so every client reloads the version list.
// Between persist and prune, AltMount's authoritative failed verdicts are
// stamped onto persisted rows (unknown and downloading releases are left
// alone): a release the provider itself reports as failed stops being
// offered without waiting for a playback failure to prove it.
//
// The refresh is list-only by design: it never opens a candidate's media URL
// (no ffprobe, no anchor probe, no range fetch). Touching a ProviderURL can
// activate the provider (an AltMount Stremio link starts fetching on first
// access), so bulk-probing every listed candidate would turn one refresh into
// N downloads and hammer the indexer. Verified track inventory arrives with an
// explicit Play of one candidate instead.
type VirtualCandidatesRefreshExecutor struct {
	// Refresh performs step (a): force-list and persist the provider candidates.
	Refresh *VirtualCandidatesRefreshService
	// ProviderRefresher forces a fresh provider classification snapshot before
	// the listing so the resolver classifies against current AltMount
	// completed/failed state, not a cached snapshot. Nil skips it; a failure
	// is warned and the job continues (classification then uses the snapshot
	// the resolver already has).
	ProviderRefresher VirtualProviderStateRefresher
	// Pruner deletes persisted candidate rows that are both absent from the
	// fresh listing and dead, while honoring the same retention keep-list the
	// re-list sweep uses. Nil skips it.
	Pruner VirtualCandidatePruner
	// ReleaseDownloading reports whether AltMount is actively fetching a
	// release, for the pending-candidate count. Nil skips the count. An
	// unconfigured provider (known=false) never marks a release pending.
	ReleaseDownloading func(releaseName string) (downloading bool, known bool)
	// ReleaseFailed reports whether AltMount's authoritative snapshot records
	// a release as failed. Nil means unknown: an empty name or an
	// unconfigured provider never indicts a row.
	ReleaseFailed func(releaseName string) (failed bool, known bool)
	// MarkFailed stamps a durable failed verdict on a row AltMount declares
	// failed. Nil disables stamping.
	MarkFailed func(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) error
	// MarkFailedDetailed stamps a durable failed verdict and reports whether
	// the write actually committed. When provided, it is preferred so fenced-out
	// updates or delivery-grace refusals are not counted as stamped.
	MarkFailedDetailed func(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) (committed bool, err error)
	// MarkProviderFailedDetailed is the provider-verdict stamp. It reports
	// whether the write committed and bypasses the delivery grace: an explicit
	// AltMount failure is a verdict about the release, so a short serve before
	// the fast-fail must not keep the row selectable for seven days. When
	// provided, reconcileAltMountVerdicts prefers it over MarkFailedDetailed.
	MarkProviderFailedDetailed func(ctx context.Context, fileID int, expectedFilePath string, observedFailedAt *time.Time) (committed bool, err error)
	// ReleaseStreamURL builds a direct AltMount stream URL for a release whose
	// completed file AltMount's native health list reports. Nil disables
	// materializing completed indexer requests.
	ReleaseStreamURL func(ctx context.Context, releaseName string) (string, bool)
	// PersistCandidate inserts or updates one completed indexer release as a
	// playable virtual candidate, without replacing the provider listing rows.
	PersistCandidate func(ctx context.Context, source *models.MediaFile, candidate VirtualPlaybackStream) error
	// Store persists the indexer-only releases (step c).
	Store *virtuallibrary.IndexerReleaseStore
	// Searcher is the on-demand Prowlarr lookup (step b). Nil skips the search.
	Searcher IndexerReleaseSearcher
	// Events publishes the catalog invalidation (step e). Nil skips it.
	Events *notifications.Hub
	Logger *slog.Logger

	searchBudget time.Duration
}

// reconcileAltMountVerdicts stamps a durable failed verdict on persisted rows
// AltMount explicitly reports as failed, and only those: unknown releases are
// left alone (a missing completed entry is not evidence — on-demand fetching
// may still serve them), downloading releases are pending, and rows that
// already carry a verdict are skipped. It runs on explicit user refresh after
// the provider snapshot was forced fresh, so the verdicts reflect current
// provider state rather than a cached or single-probe view. Stamped rows
// disappear from version pickers via the existing failed-row removal.
//
// The AltMount verdict is keyed by release name, but every row carrying that
// release needs its own stamp: a release commonly has several result=
// variants, and stamping only the first leaves its siblings selectable. The
// per-release lookup result is cached so the verdict is still computed once.
func (e *VirtualCandidatesRefreshExecutor) reconcileAltMountVerdicts(ctx context.Context, contentID, episodeID string, sources []*models.MediaFile) (stamped int) {
	if e == nil || e.ReleaseFailed == nil || e.MarkFailed == nil {
		return 0
	}
	verdicts := make(map[string]bool)
	for _, file := range sources {
		if file == nil || file.ID <= 0 || file.FailedAt != nil {
			continue
		}
		name := strings.TrimSpace(file.ProviderReleaseName)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, decided := verdicts[key]; !decided {
			verdicts[key] = e.altMountReleaseIndicts(name)
		}
		if !verdicts[key] {
			continue
		}
		if e.stampAltMountVerdict(ctx, file, contentID, episodeID) {
			stamped++
		}
	}
	if stamped > 0 {
		e.logger().InfoContext(ctx, "virtual candidates refresh: stamped AltMount-failed releases as unplayable",
			"component", "api", contentIDKey, contentID, episodeIDKey, episodeID, "candidates", stamped)
	}
	return stamped
}

func (e *VirtualCandidatesRefreshExecutor) stampAltMountVerdict(ctx context.Context, file *models.MediaFile, contentID, episodeID string) bool {
	if e.MarkProviderFailedDetailed != nil {
		committed, err := e.MarkProviderFailedDetailed(ctx, file.ID, file.FilePath, file.FailedAt)
		if err != nil {
			e.logger().WarnContext(ctx, "virtual candidates refresh: failed to stamp provider-failed release",
				"component", "api", contentIDKey, contentID, episodeIDKey, episodeID, "file_id", file.ID, "error", err)
			return false
		}
		return committed
	}
	if e.MarkFailedDetailed != nil {
		committed, err := e.MarkFailedDetailed(ctx, file.ID, file.FilePath, file.FailedAt)
		if err != nil {
			e.logger().WarnContext(ctx, "virtual candidates refresh: failed to stamp AltMount-failed release",
				"component", "api", contentIDKey, contentID, episodeIDKey, episodeID, "file_id", file.ID, "error", err)
			return false
		}
		return committed
	}
	if err := e.MarkFailed(ctx, file.ID, file.FilePath, file.FailedAt); err != nil {
		e.logger().WarnContext(ctx, "virtual candidates refresh: failed to stamp AltMount-failed release",
			"component", "api", contentIDKey, contentID, episodeIDKey, episodeID, "file_id", file.ID, "error", err)
		return false
	}
	return true
}

// altMountReleaseIndicts reports whether AltMount's authoritative snapshot
// indicts a release name. A release it is still fetching is pending, not
// failed, and an unconfigured provider is unknown, so both leave it alone.
func (e *VirtualCandidatesRefreshExecutor) altMountReleaseIndicts(name string) bool {
	if e.ReleaseDownloading != nil {
		if downloading, known := e.ReleaseDownloading(name); known && downloading {
			return false
		}
	}
	failed, known := e.ReleaseFailed(name)
	return known && failed
}

// VirtualProviderStateRefresher forces a fresh virtual provider classification
// snapshot (AltMount's completed/failed history) before the refresh lists. It is
// implemented by *virtuallibrary.Service.
type VirtualProviderStateRefresher interface {
	RefreshProviderState(ctx context.Context) error
}

// VirtualCandidatePruner removes persisted provider-candidate rows that the
// fresh listing no longer offers and that are dead, without touching any row
// the sweep's retention keeps. It is implemented by *CandidateDeadPruner.
type VirtualCandidatePruner interface {
	PruneDeadAbsentCandidates(ctx context.Context, contentID, episodeID string, sources []*models.MediaFile, fresh []VirtualPlaybackStream) (int, error)
}

// Execute runs the pipeline. It returns an error only for a non-degradable
// failure: a provider listing that could not be persisted. A provider-state
// refresh, indexer search, or candidate prune is a warning, never a failed
// job.
func (e *VirtualCandidatesRefreshExecutor) Execute(ctx context.Context, req adminjob.VirtualCandidatesRefreshRequest, progress func(current, total int, message string)) (*adminjob.VirtualCandidatesRefreshResult, error) {
	if e == nil || e.Refresh == nil {
		return nil, errors.New("virtual candidates refresh executor is not configured")
	}
	logger := e.logger()
	report := func(current, total int, message string) {
		if progress != nil {
			progress(current, total, message)
		}
	}
	const totalSteps = 5

	// Force the provider's authoritative completed/failed snapshot current
	// before the listing. Classification runs on every serve, so a stale
	// history would let a release that just failed (or just completed) be
	// persisted under the old verdict for up to one refresh interval.
	report(0, totalSteps, "Refreshing provider state")
	if e.ProviderRefresher != nil {
		if err := e.ProviderRefresher.RefreshProviderState(ctx); err != nil {
			logger.WarnContext(ctx, "virtual candidates refresh: provider state refresh failed; classifying against cached state",
				"component", "api", contentIDKey, req.ContentID, "error", err)
		}
	}

	report(1, totalSteps, "Listing provider candidates")
	sources, streams, err := e.Refresh.RefreshSourcesAllowEmpty(ctx, req.ContentID, req.UserID, req.ProfileID)
	if err != nil {
		return nil, fmt.Errorf("list provider candidates: %w", err)
	}
	completedStreams := e.materializeCompletedIndexerReleases(ctx, req, sources, streams)
	if len(completedStreams) > 0 {
		streams = append(streams, completedStreams...)
	}
	result := &adminjob.VirtualCandidatesRefreshResult{
		ContentID:          req.ContentID,
		EpisodeID:          req.EpisodeID,
		ProviderCandidates: len(streams),
	}

	report(2, totalSteps, "Searching indexers")
	indexerReleases, searchOK := e.searchIndexerReleases(ctx, req)
	result.IndexerSearchOK = searchOK

	report(3, totalSteps, "Persisting indexer releases")
	persisted, err := e.persistIndexerReleases(ctx, req, sources, streams, indexerReleases)
	if err != nil {
		return nil, fmt.Errorf("persist indexer releases: %w", err)
	}
	result.IndexerReleases = len(persisted)
	result.Releases = persisted

	// Reconcile AltMount's authoritative verdicts with the persisted provider
	// rows: releases AltMount reports as failed get a durable failed_at stamp
	// so version pickers stop offering them. Unknown and downloading releases
	// are untouched — only an explicit failed verdict indicts a row.
	//
	// Indexer-only releases persisted in step 3 are deliberately excluded.
	// They are rows in the indexer-release table, not provider candidates: the
	// failed_at verdict this function writes belongs to a MediaFile/result=
	// pin, and those rows have neither. Their requestable state is separate,
	// so an AltMount failure for another provider release does not touch them.
	e.reconcileAltMountVerdicts(ctx, req.ContentID, req.EpisodeID, sources)

	// Count freshly listed candidates AltMount is still fetching: these are
	// the releases playback will wait for rather than skip. Best-effort and
	// informational only. Counted per release, not per variant: one release
	// with several result= variants is one pending release.
	if e.ReleaseDownloading != nil {
		seen := make(map[string]struct{})
		for _, stream := range streams {
			name := strings.TrimSpace(stream.ProviderReleaseName)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			if downloading, known := e.ReleaseDownloading(name); known && downloading {
				result.PendingCandidates++
			}
		}
	}

	// Prune after persistence: a row the fresh listing dropped is now provably
	// absent, so the only question left is whether it is dead and unprotected.
	// A prune failure is cleanup-only and must not fail an otherwise good
	// refresh; the next run retries it.
	report(4, totalSteps, "Pruning dead candidates")
	if e.Pruner != nil {
		pruned, pruneErr := e.Pruner.PruneDeadAbsentCandidates(ctx, req.ContentID, req.EpisodeID, sources, streams)
		if pruneErr != nil {
			logger.WarnContext(ctx, "virtual candidates refresh: dead-candidate prune failed",
				"component", "api", contentIDKey, req.ContentID, episodeIDKey, req.EpisodeID, "error", pruneErr)
		} else {
			result.PrunedCandidates = pruned
		}
	}

	// Publish only after persistence: a client that reloads on the event must
	// read the new rows, not the pre-refresh list.
	e.publishVersionsUpdated(ctx, req.ContentID)

	report(totalSteps, totalSteps, "Refresh complete")
	logger.InfoContext(ctx, "virtual candidates refresh complete",
		"component", "api", contentIDKey, req.ContentID, episodeIDKey, req.EpisodeID,
		"provider_candidates", result.ProviderCandidates, "indexer_releases", result.IndexerReleases,
		"indexer_search_ok", result.IndexerSearchOK, "enriched", result.Enriched,
		"pruned_candidates", result.PrunedCandidates)
	return result, nil
}

// materializeCompletedIndexerReleases turns queued indexer requests whose
// AltMount download finished into ordinary playable virtual candidates. The
// queued indexer row is removed only after the candidate row is persisted, so a
// failed write never loses the request. A release the provider already lists
// is simply removed from the indexer list (the provider listing persists it);
// an AltMount failure marks the queued row failed so the client can retry.
func (e *VirtualCandidatesRefreshExecutor) materializeCompletedIndexerReleases(ctx context.Context, req adminjob.VirtualCandidatesRefreshRequest, sources []*models.MediaFile, streams []VirtualPlaybackStream) []VirtualPlaybackStream {
	if e == nil || e.Store == nil || e.ReleaseStreamURL == nil || e.PersistCandidate == nil {
		return nil
	}
	scope := virtuallibrary.IndexerReleaseScope{ContentID: req.ContentID, EpisodeID: req.EpisodeID, MediaFolderID: req.MediaFolderID}
	var source *models.MediaFile
	for _, candidate := range sources {
		if candidate == nil || candidate.ContentID == "" {
			continue
		}
		source = candidate
		scope = virtuallibrary.IndexerReleaseScope{ContentID: candidate.ContentID, EpisodeID: candidate.EpisodeID, MediaFolderID: candidate.MediaFolderID}
		break
	}
	if source == nil {
		return nil
	}
	releases, err := e.Store.ListIndexerReleases(ctx, scope)
	if err != nil {
		e.logger().WarnContext(ctx, "virtual candidates refresh: failed to list queued indexer releases",
			"component", "api", contentIDKey, req.ContentID, "error", err)
		return nil
	}
	var completed []VirtualPlaybackStream
	for _, release := range releases {
		if release.EnqueueState != virtuallibrary.IndexerReleaseStateQueued {
			continue
		}
		name := strings.TrimSpace(release.Title)
		if name == "" {
			continue
		}
		searchItem := virtuallibrary.SearchItem{
			GUID: release.GUID, Title: release.Title, Size: release.SizeBytes, Protocol: release.Protocol,
		}
		if indexerReleaseMatchesAnyProvider(searchItem, streams) {
			if err := e.Store.DeleteIndexerRelease(ctx, scope, release.GUID); err != nil {
				e.logger().WarnContext(ctx, "virtual candidates refresh: failed to clear completed indexer release",
					"component", "api", contentIDKey, req.ContentID, "error", err)
			}
			continue
		}
		if e.ReleaseDownloading != nil {
			if downloading, known := e.ReleaseDownloading(name); known && downloading {
				continue
			}
		}
		if e.ReleaseFailed != nil {
			if failed, known := e.ReleaseFailed(name); known && failed {
				if err := e.Store.MarkIndexerReleaseFailed(ctx, scope, release.GUID, "provider import failed"); err != nil {
					e.logger().WarnContext(ctx, "virtual candidates refresh: failed to mark indexer release failed",
						"component", "api", contentIDKey, req.ContentID, "error", err)
				}
				continue
			}
		}
		streamURL, ok := e.ReleaseStreamURL(ctx, name)
		if !ok || strings.TrimSpace(streamURL) == "" {
			continue
		}
		candidate, ok := completedIndexerReleaseCandidate(release, source, streamURL)
		if !ok {
			continue
		}
		if err := e.PersistCandidate(ctx, source, candidate); err != nil {
			e.logger().WarnContext(ctx, "virtual candidates refresh: failed to materialize completed indexer release",
				"component", "api", contentIDKey, req.ContentID, "error", err)
			continue
		}
		if err := e.Store.DeleteIndexerRelease(ctx, scope, release.GUID); err != nil {
			e.logger().WarnContext(ctx, "virtual candidates refresh: materialized release but failed to clear indexer row",
				"component", "api", contentIDKey, req.ContentID, "error", err)
		}
		completed = append(completed, candidate)
		e.logger().InfoContext(ctx, "virtual candidates refresh: materialized completed indexer release",
			"component", "api", contentIDKey, req.ContentID, "release_id", release.ID, "file_id", candidate.ID)
	}
	return completed
}

// completedIndexerReleaseCandidate builds the playable virtual candidate for a
// queued indexer release whose file AltMount has imported. The result= id is
// stable for the release GUID and the direct AltMount stream URL is persisted
// so playback serves it without relying on the provider addon's filtered list.
func completedIndexerReleaseCandidate(release virtuallibrary.IndexerRelease, source *models.MediaFile, streamURL string) (VirtualPlaybackStream, bool) {
	if source == nil {
		return VirtualPlaybackStream{}, false
	}
	group, ok := virtualCandidateGroupURI(source.FilePath)
	if !ok {
		return VirtualPlaybackStream{}, false
	}
	cand := stream.StreamCandidate{
		URL: streamURL, Name: release.Title, Title: release.Title,
	}
	cand.BehaviorHints.Filename = release.Title
	cand.BehaviorHints.VideoHash = "indexer:" + release.GUID
	cand.FileSize = release.SizeBytes
	stream.ParseStreamDetails(&cand)
	if release.SizeBytes > 0 {
		cand.FileSize = release.SizeBytes
	}
	id := stream.CandidateVariantID(cand)
	parsed, err := url.Parse(group)
	if err != nil {
		return VirtualPlaybackStream{}, false
	}
	query := parsed.Query()
	query.Set("result", id)
	parsed.RawQuery = query.Encode()
	releaseName := resolver.CandidateReleaseName(cand)
	return VirtualPlaybackStream{
		ID: id, Label: release.Title, URI: parsed.String(),
		Resolution: cand.Resolution, CodecVideo: cand.CodecVideo, CodecAudio: cand.CodecAudio,
		HDR: cand.HDR, FileSize: cand.FileSize, Container: cand.Container,
		Bitrate:        cand.Bitrate,
		AudioLanguages: cand.AudioLanguages, SubtitleLanguages: cand.SubtitleLanguages,
		AudioChannels: cand.AudioChannels, HasAtmos: cand.HasAtmos, Is10Bit: cand.Is10Bit,
		IsMultiAudio: cand.IsMultiAudio, VisualTags: cand.VisualTags, AudioTags: cand.AudioTags,
		OwnerInstallationID: source.VirtualOwnerInstallationID,
		ProviderURL:         streamURL,
		ProviderGUID:        "indexer:" + release.GUID,
		ProviderReleaseName: releaseName,
	}, true
}

// searchIndexerReleases runs the on-demand search under its own budget. A
// failure or timeout is warned and reported as not-ok; the caller continues
// with the altmount-only result.
func (e *VirtualCandidatesRefreshExecutor) searchIndexerReleases(ctx context.Context, req adminjob.VirtualCandidatesRefreshRequest) ([]virtuallibrary.SearchItem, bool) {
	if e.Searcher == nil || strings.TrimSpace(req.Title) == "" {
		return nil, false
	}
	budget := e.searchBudget
	if budget <= 0 {
		budget = virtualIndexerSearchBudget
	}
	searchCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	item := virtuallibrary.MonitoredMedia{
		Key:       req.ContentID,
		MediaType: trailerItemTypeMovie,
		Title:     req.Title,
		Year:      req.Year,
		IMDbID:    req.IMDbID,
		TMDBID:    req.TMDBID,
		TVDBID:    req.TVDBID,
	}
	var episode *virtuallibrary.VirtualEpisode
	if req.SeasonNumber > 0 && req.EpisodeNumber > 0 {
		item.MediaType = trailerItemTypeSeries
		episode = &virtuallibrary.VirtualEpisode{Season: req.SeasonNumber, Episode: req.EpisodeNumber}
	}
	releases, err := e.Searcher.SearchMonitoredReleases(searchCtx, item, episode)
	if err != nil {
		e.logger().WarnContext(ctx, "virtual candidates refresh: indexer search failed; continuing altmount-only",
			"component", "api", contentIDKey, req.ContentID, "error", err)
		return nil, false
	}
	return releases, true
}

// persistIndexerReleases filters the search to usenet releases the provider
// does not already have, caps the batch, and upserts them for the item scope.
func (e *VirtualCandidatesRefreshExecutor) persistIndexerReleases(ctx context.Context, req adminjob.VirtualCandidatesRefreshRequest, sources []*models.MediaFile, streams []VirtualPlaybackStream, releases []virtuallibrary.SearchItem) ([]adminjob.IndexerReleaseResult, error) {
	if e.Store == nil {
		return nil, nil
	}
	// The scope is derived from the provider source rows, not the media_id.
	// An episode's media_id is its episode id while its virtual rows carry
	// content_id = series id and episode_id = episode id, so the source rows
	// are the only correct scope. Fall back to the request fields when no
	// source is available (the provider re-list always yields at least one).
	scope := virtuallibrary.IndexerReleaseScope{ContentID: req.ContentID, EpisodeID: req.EpisodeID, MediaFolderID: req.MediaFolderID}
	for _, source := range sources {
		if source == nil || source.ContentID == "" {
			continue
		}
		scope = virtuallibrary.IndexerReleaseScope{
			ContentID:     source.ContentID,
			EpisodeID:     source.EpisodeID,
			MediaFolderID: source.MediaFolderID,
		}
		break
	}

	deduped := make([]virtuallibrary.IndexerRelease, 0, len(releases))
	for i := range releases {
		release := releases[i]
		if !strings.EqualFold(strings.TrimSpace(release.Protocol), "usenet") {
			continue
		}
		if indexerReleaseMatchesAnyProvider(release, streams) {
			continue
		}
		deduped = append(deduped, indexerReleaseRow(release))
		if len(deduped) >= virtuallibrary.MaxIndexerReleasesPerContent {
			break
		}
	}
	if len(deduped) == 0 {
		return nil, nil
	}
	if err := e.Store.UpsertIndexerReleases(ctx, scope, deduped); err != nil {
		return nil, err
	}
	// Re-read to obtain the server-assigned row ids. The upsert keys on guid,
	// so an existing row keeps its id and a new row gets one; the wire result
	// must carry the real ids the request endpoint resolves.
	persisted, err := e.Store.ListIndexerReleases(ctx, scope)
	if err != nil {
		return nil, err
	}
	return indexerReleaseResults(persisted), nil
}

// indexerReleaseMatchesAnyProvider reports whether the provider already lists
// the release. The provider set includes every fresh listing stream, including
// badge-confirmed/cached ones (they are part of the listing), so a cached
// release is never offered as an indexer-only request.
func indexerReleaseMatchesAnyProvider(release virtuallibrary.SearchItem, streams []VirtualPlaybackStream) bool {
	for _, stream := range streams {
		name := strings.TrimSpace(stream.ProviderReleaseName)
		if name == "" {
			name = strings.TrimSpace(stream.Label)
		}
		if name == "" {
			continue
		}
		if prowlarr.IndexerReleaseMatchesProvider(release, name, stream.FileSize) {
			return true
		}
	}
	return false
}

func indexerReleaseRow(release virtuallibrary.SearchItem) virtuallibrary.IndexerRelease {
	row := virtuallibrary.IndexerRelease{
		GUID:           release.GUID,
		Title:          release.Title,
		NormalizedName: release.NormalizedTitle(),
		Protocol:       release.Protocol,
		Indexer:        release.Indexer,
		IndexerID:      release.IndexerID,
		SizeBytes:      release.Size,
		DownloadURL:    release.DownloadURL,
		EnqueueState:   virtuallibrary.IndexerReleaseStateNotDownloaded,
		ExpireAt:       time.Now().Add(virtuallibrary.IndexerReleaseTTLDefault),
	}
	score := release.QualityScore()
	row.FormatScore = &score
	if published, err := time.Parse(time.RFC3339, strings.TrimSpace(release.PublishDate)); err == nil {
		row.PublishedAt = &published
	} else if published, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(release.PublishDate)); err == nil {
		row.PublishedAt = &published
	}
	return row
}

func indexerReleaseResults(rows []virtuallibrary.IndexerRelease) []adminjob.IndexerReleaseResult {
	out := make([]adminjob.IndexerReleaseResult, 0, len(rows))
	for _, row := range rows {
		meta := row.Meta()
		out = append(out, adminjob.IndexerReleaseResult{
			ReleaseID:     fmt.Sprintf("%d", row.ID),
			Title:         row.Title,
			Resolution:    meta.Resolution,
			CodecVideo:    meta.CodecVideo,
			CodecAudio:    meta.CodecAudio,
			HDR:           meta.HDR,
			SizeBytes:     row.SizeBytes,
			Indexer:       row.Indexer,
			PublishedAt:   row.PublishedAt,
			FormatScore:   row.FormatScore,
			Protocol:      row.Protocol,
			DownloadState: virtuallibrary.IndexerReleaseStateNotDownloaded,
		})
	}
	return out
}

// virtualVersionsUpdatedEvent is the catalog event name every client listens
// for to invalidate a title's version/quality list. The async Refresh List
// executor and the first-playback candidate sink must publish byte-identical
// events so one client subscription serves both paths.
const virtualVersionsUpdatedEvent = "catalog.item.changed"

// publishVirtualVersionsUpdatedEvent announces that a title's persisted version
// list changed, on the catalog channel. It is the single authority for the
// event's channel, name, and payload shape; callers must not build their own
// versions_updated payload or the two production paths would drift apart. A nil
// hub or an empty content id publishes nothing. A nil logger falls back to the
// default logger, so call sites without a configured one (the playback sink)
// keep logging.
func publishVirtualVersionsUpdatedEvent(ctx context.Context, logger *slog.Logger, hub *events.Hub, contentID string) {
	if hub == nil || strings.TrimSpace(contentID) == "" {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	if err := hub.PublishJSON(ctx, events.ChannelCatalog, virtualVersionsUpdatedEvent, map[string]any{
		contentIDKey: contentID,
		"change":     "versions_updated",
	}, events.PublishOptions{}); err != nil {
		logger.WarnContext(ctx, "virtual versions_updated publish failed",
			"component", "api", contentIDKey, contentID, "error", err)
	}
}

// publishVersionsUpdated emits the catalog invalidation the refresh executor
// owns, through the shared event authority so it matches the first-playback
// sink's event exactly.
func (e *VirtualCandidatesRefreshExecutor) publishVersionsUpdated(ctx context.Context, contentID string) {
	if e == nil || e.Events == nil {
		return
	}
	publishVirtualVersionsUpdatedEvent(ctx, e.logger(), e.Events.EventsHub(), contentID)
}

func (e *VirtualCandidatesRefreshExecutor) logger() *slog.Logger {
	if e == nil || e.Logger == nil {
		return slog.Default()
	}
	return e.Logger
}
