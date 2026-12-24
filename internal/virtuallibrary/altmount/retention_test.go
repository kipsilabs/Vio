package altmount

import (
	"testing"
	"time"
)

// Completed/streamable releases are kept indefinitely: AltMount retains its
// imported copies for Stremio playback, so Vio must not age out the completion
// signal after altmountStateRetention and later re-list/re-probe/queue it.
func TestPruneKeepsCompletedReleasesIndefinitely(t *testing.T) {
	now := time.Now()
	old := now.Add(-altmountStateRetention - 24*time.Hour).Unix()
	pruned := pruneAltmountSnapshot(altmountStateSnapshot{
		Completed: map[string]altmountReleaseRecord{
			"kept": {CompletedAt: old, Size: 8_500_000_000},
		},
		Failed: map[string]altmountReleaseRecord{
			"expired-failure": {CompletedAt: old},
		},
	}, now)
	if _, ok := pruned.Completed["kept"]; !ok {
		t.Fatal("completed release was aged out; completed/streamable state must persist indefinitely")
	}
	if _, ok := pruned.Failed["expired-failure"]; ok {
		t.Fatal("old failed record was not pruned")
	}
}

// A later failed posting under the same canonical release must not erase a
// completed copy (different indexer, duplicate queue item, retry).
func TestCompletedWinsOverLaterFailedForSameRelease(t *testing.T) {
	now := time.Now()
	completedAt := now.Add(-time.Hour).Unix()
	failedAt := now.Unix()
	merged := mergeAltmountSnapshots(altmountStateSnapshot{
		Completed: map[string]altmountReleaseRecord{
			"same": {CompletedAt: completedAt, Size: 8_000_000_000},
		},
	}, altmountStateSnapshot{
		Failed: map[string]altmountReleaseRecord{
			"same": {CompletedAt: failedAt},
		},
	}, now)
	if _, ok := merged.Completed["same"]; !ok {
		t.Fatal("completed release disappeared after a later failed posting")
	}
	if _, ok := merged.Failed["same"]; ok {
		t.Fatal("failed posting remained alongside the completed copy")
	}
}
