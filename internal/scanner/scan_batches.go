package scanner

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/Silo-Server/silo-server/internal/fspath"
	"github.com/Silo-Server/silo-server/internal/models"
)

// defaultFullScanBatchSize is how many files of a library root a full scan
// holds per-file state for at a time: their scan-state rows, item statuses and
// root and group assignments. A root's memory use then follows the batch, not
// the root's size. Workers may still be finishing one batch while the next is
// loaded, so up to two batches are held at once.
const defaultFullScanBatchSize = 5000

func (s *Scanner) fullScanBatchSize() int {
	if s.scanBatchSize > 0 {
		return s.scanBatchSize
	}
	return defaultFullScanBatchSize
}

// scanBatch is the per-file state of one batch of a scope's primary files.
type scanBatch struct {
	existingByPath   map[string]*scanStateFile
	contentStatuses  map[string]string
	rootAssignments  map[string]fileRootAssignment
	groupAssignments map[string]fileGroupAssignment
}

type scanJob struct {
	path  string
	batch *scanBatch
}

// scopeRun is the state one scope's file processing shares across batches: the
// root and group tallies that span the whole scope, and the counters.
type scopeRun struct {
	folder         *models.MediaFolder
	scope          string
	totalFiles     int
	roots          *scanRootInference
	groups         *scanGroupInference
	groupOverrides map[string]models.MediaGroupOverride
	subtitleCache  *externalSubtitleDirCache

	newCount, updatedCount, unchangedCount, noVideoCount, retiredCount, errorCount, processedCount atomic.Int64

	// failedPaths collects destinations whose processing failed this scope
	// (for example a cancelled relink candidate lookup): sweeps protect
	// these subtrees so a held move source is not swept as abandoned.
	mu          sync.Mutex
	failedPaths []string
}

// newScopeRun loads the scope's overrides and starts its inference.
func (s *Scanner) newScopeRun(
	ctx context.Context,
	folder *models.MediaFolder,
	reconcileRoots []string,
	totalFiles int,
) (*scopeRun, error) {
	rootOverrides, err := s.loadRootOverrides(ctx, folder.ID, reconcileRoots)
	if err != nil {
		return nil, fmt.Errorf("loading root overrides: %w", err)
	}
	identityOverrides, err := s.loadIdentityOverrides(ctx, folder.ID)
	if err != nil {
		return nil, fmt.Errorf("loading identity overrides: %w", err)
	}
	groupOverrides, err := s.loadGroupOverrides(ctx, folder.ID)
	if err != nil {
		return nil, fmt.Errorf("loading group overrides: %w", err)
	}
	return &scopeRun{
		folder:         folder,
		scope:          firstScope(reconcileRoots),
		totalFiles:     totalFiles,
		roots:          newScanRootInference(folder.Type, folder.ID, rootOverrides, folder.Paths...),
		groups:         newScanGroupInference(folder.Type, folder.ID, identityOverrides),
		groupOverrides: groupOverrides,
		subtitleCache:  newExternalSubtitleDirCache(folder.Type),
	}, nil
}

// inference returns the scope's root and group snapshots, covering every batch
// loaded so far.
func (run *scopeRun) inference() (rootInferenceResult, groupInferenceResult) {
	groupInference := run.groups.result()
	applyGroupOverrides(&groupInference, run.groupOverrides)
	return run.roots.result(), groupInference
}

func (run *scopeRun) progress(phase, message string) ProgressUpdate {
	return ProgressUpdate{
		Phase:           phase,
		Message:         message,
		CurrentScope:    run.scope,
		TotalFiles:      run.totalFiles,
		FilesDiscovered: run.totalFiles,
		FilesProcessed:  int(run.processedCount.Load()),
		New:             int(run.newCount.Load()),
		Updated:         int(run.updatedCount.Load()),
		Unchanged:       int(run.unchangedCount.Load()),
		Errors:          int(run.errorCount.Load()),
	}
}

// processPrimaryPaths runs the scope's primary files through processFile, in
// walk order and a batch at a time. Each batch's scan state is read just
// before its files are processed and dropped once they are done.
func (s *Scanner) processPrimaryPaths(ctx context.Context, run *scopeRun, primaryPaths []string) error {
	var wg sync.WaitGroup
	jobs := make(chan scanJob, s.workerCount())
	for range s.workerCount() {
		wg.Go(func() {
			for job := range jobs {
				if ctx.Err() != nil {
					continue
				}
				s.processScanJob(ctx, run, job)
			}
		})
	}
	stopProgress := run.logProgress(ctx)
	stopStatistics := s.refreshImportStatistics(ctx, run)

	var loadErr error
	for paths := range slices.Chunk(primaryPaths, s.fullScanBatchSize()) {
		if ctx.Err() != nil {
			break
		}
		// Files already known to hold no video take no part in inference.
		paths, knownNoVideo, retiredNoVideo, err := s.dropNoVideoPaths(ctx, run.folder, paths)
		var batch *scanBatch
		if err == nil {
			run.noVideoCount.Add(int64(knownNoVideo))
			run.retiredCount.Add(int64(retiredNoVideo))
			run.processedCount.Add(int64(knownNoVideo))
			batch, err = s.loadScanBatch(ctx, run, paths)
		}
		if err != nil {
			// A read the cancellation cut short is that cancellation, which
			// the caller reports; it is not a failed scan.
			if ctx.Err() == nil {
				loadErr = err
			}
			break
		}
		for _, path := range paths {
			jobs <- scanJob{path: path, batch: batch}
		}
	}
	close(jobs)
	wg.Wait()
	stopProgress()
	stopStatistics()
	return loadErr
}

// loadScanBatch infers the roots and groups of one batch of files, adding them
// to the scope's tallies, and reads the batch's cataloged scan state.
func (s *Scanner) loadScanBatch(ctx context.Context, run *scopeRun, paths []string) (*scanBatch, error) {
	rootAssignments := run.roots.add(paths)
	s.logRootInferenceDisagreements(rootAssignments)
	groupAssignments := run.groups.add(paths, rootAssignments)

	existing, err := s.fileRepo.GetScanStateByFolderAndPaths(ctx, run.folder.ID, paths)
	if err != nil {
		return nil, fmt.Errorf("getting existing files for folder %d path %q: %w", run.folder.ID, run.scope, err)
	}
	existingByPath := make(map[string]*scanStateFile, len(existing))
	for _, f := range existing {
		existingByPath[f.FilePath] = f
	}
	contentStatuses, err := s.itemRepo.GetStatusByIDs(ctx, collectScanStateContentIDs(existing))
	if err != nil {
		return nil, fmt.Errorf("loading item statuses for folder %d path %q: %w", run.folder.ID, run.scope, err)
	}
	return &scanBatch{
		existingByPath:   existingByPath,
		contentStatuses:  contentStatuses,
		rootAssignments:  rootAssignments,
		groupAssignments: groupAssignments,
	}, nil
}

func (s *Scanner) processScanJob(ctx context.Context, run *scopeRun, job scanJob) {
	path, batch := job.path, job.batch
	action, updateReasons, processErr := s.processFile(ctx, path, run.folder, batch.existingByPath, batch.contentStatuses, batch.rootAssignments[path], batch.groupAssignments[path], run.subtitleCache)
	if processErr != nil {
		slog.ErrorContext(ctx, "scanner: file processing failed", "component", "scanner", "path", path, "error", processErr)
		run.errorCount.Add(1)
		run.mu.Lock()
		run.failedPaths = append(run.failedPaths, path)
		run.mu.Unlock()
		return
	}
	switch action {
	case actionNew:
		run.newCount.Add(1)
		slog.DebugContext(ctx, "scanner: new file added", "component", "scanner", "path", path)
	case actionUpdated:
		run.updatedCount.Add(1)
		slog.DebugContext(ctx, "scanner: file updated", "component", "scanner", "path", path, "reasons", updateReasons)
	case actionUnchanged:
		run.unchangedCount.Add(1)
	case actionNoVideoRetired:
		run.retiredCount.Add(1)
		run.noVideoCount.Add(1)
	case actionNoVideo:
		run.noVideoCount.Add(1)
	}
	run.processedCount.Add(1)
}

// logProgress reports the scope's processing progress on an interval until the
// returned function is called.
func (run *scopeRun) logProgress(ctx context.Context) (stop func()) {
	return reportProgressEvery(ctx, scanProgressLogInterval, func() ProgressUpdate {
		update := run.progress("processing", "Processing discovered files")
		slog.InfoContext(ctx, "scanner: processing progress", "component", "scanner",
			"folder_id", run.folder.ID,
			"scope", run.scope,
			"processed", update.FilesProcessed,
			"total", update.TotalFiles,
			"new", update.New,
			"updated", update.Updated,
			"unchanged", update.Unchanged,
			"no_video", run.noVideoCount.Load(),
			"errors", update.Errors,
		)
		return update
	})
}

// processScopeExtras ingests a scope's extras and adds the outcome to result.
// A canceled scan leaves them alone.
func (s *Scanner) processScopeExtras(
	ctx context.Context,
	folder *models.MediaFolder,
	extras []extraCandidate,
	result *ScanResult,
	deferred *deferredAttachment,
) error {
	if scanCanceled(ctx) {
		return nil
	}
	existingByPath, err := s.loadExtraScanState(ctx, folder.ID, extras)
	if err != nil {
		// A read the cancellation cut short is that cancellation, which the
		// caller reports; it is not a failed scan.
		return errUnlessCanceled(ctx, err)
	}
	if scanCanceled(ctx) {
		return nil
	}
	stats := s.processExtraFiles(ctx, folder, extras, existingByPath, result.Sidecars, deferred)
	stats.addTo(result)
	return nil
}

// scanCanceled reports whether the scan's context has been canceled.
func scanCanceled(ctx context.Context) bool {
	return ctx.Err() != nil
}

// errUnlessCanceled returns err, or nil when the scan was canceled: an error
// the cancellation caused is reported by the caller as that cancellation.
func errUnlessCanceled(ctx context.Context, err error) error {
	if scanCanceled(ctx) {
		return nil
	}
	return err
}

// loadExtraScanState reads the cataloged scan state of a scope's extras.
// Extras are processed together after the primary files, because binding one
// to its parent looks at the scope's other extras, so their rows are held
// together too; a library has far fewer of them than primary files.
func (s *Scanner) loadExtraScanState(ctx context.Context, folderID int, extras []extraCandidate) (map[string]*scanStateFile, error) {
	existingByPath := make(map[string]*scanStateFile)
	if s.extraRepo == nil {
		return existingByPath, nil
	}
	paths := make([]string, 0, len(extras))
	for _, candidate := range extras {
		paths = append(paths, candidate.Path)
	}
	for chunk := range slices.Chunk(paths, s.fullScanBatchSize()) {
		existing, err := s.fileRepo.GetScanStateByFolderAndPaths(ctx, folderID, chunk)
		if err != nil {
			return nil, fmt.Errorf("getting existing extras for folder %d: %w", folderID, err)
		}
		for _, f := range existing {
			existingByPath[f.FilePath] = f
		}
	}
	return existingByPath, nil
}

func (stats extrasScanStats) log(ctx context.Context, folderID int) {
	if stats.New+stats.Updated+len(stats.Deferred)+stats.Errors > 0 {
		slog.InfoContext(ctx, "scanner: processed extras", "component", "scanner",
			"folder_id", folderID,
			"new", stats.New,
			"updated", stats.Updated,
			"unchanged", stats.Unchanged,
			"deferred", len(stats.Deferred),
			"errors", stats.Errors,
		)
	}
}

func (s *Scanner) prepareExtraFile(ctx context.Context, lookup extraParentLookup, info os.FileInfo, extraID string, existing *scanStateFile) *models.MediaFile {
	modified := normalizeFileModifiedAt(info.ModTime())
	file := &models.MediaFile{
		MediaFolderID: lookup.folderID, FilePath: lookup.candidate.Path, FileSize: info.Size(),
		FileModifiedAt: &modified, ExtraID: extraID,
	}
	s.probeExtraFile(ctx, file, existing)
	return file
}

func (s *Scanner) reloadExtraFile(ctx context.Context, lookup extraParentLookup, parentID string) (*models.MediaFile, error) {
	state, err := s.loadExtraScanState(ctx, lookup.folderID, []extraCandidate{lookup.candidate})
	if err != nil {
		return nil, err
	}
	path := lookup.candidate.Path
	info, err := fspath.Stat(path)
	if err != nil {
		return nil, err
	}
	return s.prepareExtraFile(ctx, lookup, info, extraContentID(path, parentID, state[path]), state[path]), nil
}

// unclaimedExtras counts the unresolved paths no other pending movie job
// carries. A sibling or second version still matching attaches the rest when
// it finishes, so they must not park this movie's job. A job whose file is
// gone or became an extra will be dropped without attaching, and one beneath
// a skipped series root will never run, so neither carries anything. Two
// jobs that have both matched can finish at once, so only the one with the
// lower file ID leaves the path to the other and one retries.
func (s *Scanner) unclaimedExtras(ctx context.Context, batch models.MovieExtraBatch, deferred []extraCandidate) (int, error) {
	if len(deferred) == 0 {
		return 0, nil
	}
	paths := make([]string, len(deferred))
	for i, extra := range deferred {
		paths[i] = extra.Path
	}
	var claimed int
	err := s.fileRepo.pool.QueryRow(ctx, `
		SELECT count(DISTINCT path)
		FROM movie_match_queue q
		JOIN media_files mf ON mf.id = q.media_file_id AND mf.missing_since IS NULL AND mf.extra_id IS NULL
		LEFT JOIN media_items mi ON mi.content_id = mf.content_id
		CROSS JOIN unnest(q.deferred_extra_paths) AS path
		WHERE q.media_folder_id = $1 AND q.media_file_id <> $2 AND q.state = 'pending'
		  AND `+notUnderSkippedSeries+`
		  AND (q.media_file_id > $2 OR NULLIF(mf.content_id, '') IS NULL
		       OR lower(trim(COALESCE(mi.status, ''))) IN ('pending', 'unmatched', 'ambiguous'))
		  AND path = ANY($3::text[])`, batch.FolderID, batch.FileID, paths).Scan(&claimed)
	if err != nil {
		return 0, fmt.Errorf("checking other movie jobs for extras: %w", err)
	}
	return len(paths) - claimed, nil
}
