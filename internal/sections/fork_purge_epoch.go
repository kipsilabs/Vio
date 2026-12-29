package sections

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// editorialCandidateCacheEpoch is the process-global purge epoch the fork's
// resolved-list caches read. A destructive purge bumps it, so entries written
// under an older epoch are never read again. Package-global so every Fetcher
// instance (native API, recommendations, jellycompat) observes the same epoch.
// Upstream's fetcher invalidates through its own cache generation; this epoch
// remains the fork's list-level generation.
var editorialCandidateCacheEpoch atomic.Uint64

// InvalidateAllResolvedListCachesForPurge is the hard invalidation for
// destructive catalog changes (virtual-item purge). Unlike
// InvalidateResolvedListCache it drops every cached rail immediately — no
// debounce, no stale-while-refresh promotion — because there is no prior
// membership worth serving: the rows are gone. Callers must invoke it only
// after the purge transaction commits (never on dry-run or rollback).
// Cross-instance propagation rides on the caller's event-bus publish and the
// background revision poller; this clears the local process.
func InvalidateAllResolvedListCachesForPurge() {
	resolvedListInvalidationMu.Lock()
	if resolvedListInvalidationCancel != nil {
		resolvedListInvalidationSequence++
		resolvedListInvalidationCancel()
		resolvedListInvalidationCancel = nil
	}
	resolvedListInvalidationPending = false
	resolvedListLastInvalidation = resolvedListNow()
	resolvedListGeneration.Add(1)
	resolvedListInvalidationMu.Unlock()

	resolvedListCacheMu.Lock()
	resolvedListCache = make(map[string]resolvedListEntry)
	resolvedListLastPrune = time.Time{}
	resolvedListCacheMu.Unlock()

	editorialCandidateCacheEpoch.Add(1)
}

// ReconcilePurgeRevision records the newest observed database purge revision.
// Any observed revision newer than the last reconciled one performs exactly
// one hard invalidation and then records the observed revision. A negative
// revision forces reconciliation without advancing the watermark (used when
// an event carries no revision).
func ReconcilePurgeRevision(observedRevision int64) (reconciled bool) {
	purgeReconcileMu.Lock()
	defer purgeReconcileMu.Unlock()
	last := lastSeenPurgeRevision.Load()
	if observedRevision < 0 {
		InvalidateAllResolvedListCachesForPurge()
		return true
	}
	if observedRevision <= last {
		return false
	}
	InvalidateAllResolvedListCachesForPurge()
	lastSeenPurgeRevision.Store(observedRevision)
	return true
}

// StartPurgeRevisionPoller runs a background goroutine that reconciles the
// local caches with the shared database revision. The pub/sub event is the
// fast path; this poller is the recovery path for missed events. It polls
// every interval until ctx is canceled.
func StartPurgeRevisionPoller(ctx context.Context, pool *pgxpool.Pool, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var revision int64
				if err := pool.QueryRow(ctx, `SELECT revision FROM catalog_purge_revision WHERE id = 1`).Scan(&revision); err != nil {
					slog.WarnContext(ctx, "purge revision poll failed", "error", err)
					continue
				}
				ReconcilePurgeRevision(revision)
			}
		}
	}()
}

// LastSeenPurgeRevisionForTest returns the last reconciled database purge
// revision. Test-only.
func LastSeenPurgeRevisionForTest() int64 {
	return lastSeenPurgeRevision.Load()
}

// ResetResolvedListCacheForTestForPurge clears all process-global cache state
// including the purge epoch. Test-only.
func ResetResolvedListCacheForTestForPurge() {
	resetResolvedListCacheForTest()
	editorialCandidateCacheEpoch.Store(0)
	lastSeenPurgeRevision.Store(-1)
}

// ResolvedListPurgeEpochForTest returns the current purge epoch. Test-only.
func ResolvedListPurgeEpochForTest() uint64 {
	return editorialCandidateCacheEpoch.Load()
}
