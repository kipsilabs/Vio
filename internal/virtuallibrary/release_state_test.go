package virtuallibrary

import (
	"context"
	"testing"

	"github.com/Silo-Server/silo-server/internal/virtuallibrary/releasestate"
)

// TestServiceReleaseStateIsProviderAgnostic proves completed/streamable state
// learned from any Stremio manifest (probe/playback/backfill) short-circuits
// future probes and is never downgraded by a later failed report.
func TestServiceReleaseStateIsProviderAgnostic(t *testing.T) {
	svc := &Service{
		releaseStates: releasestate.New(nil, nil),
	}
	svc.RecordReleaseCompleted(context.Background(), "AIO.Streams.Release.2025.1080p.H.264-FLUX", 8_000_000_000, "playback")
	if !svc.ReleaseStateCompleted("aio streams release 2025 1080p 264-flux", 0) {
		t.Fatal("canonical equivalent release name did not match completed state")
	}
	svc.RecordReleaseObservation(context.Background(), releasestate.Observation{
		ProviderKey: "AIO.Streams.Release.2025.1080p.H.264-FLUX",
		Size:        8_000_000_000,
		State:       releasestate.StateFailed,
		Source:      "some-indexer",
	})
	if failed, known := svc.ReleaseFailed("AIO.Streams.Release.2025.1080p.H.264-FLUX"); failed || !known {
		t.Fatalf("completed release reported failed=%v known=%v", failed, known)
	}
	if cached, known := svc.ReleaseCached("AIO.Streams.Release.2025.1080p.H.264-FLUX", 8_000_000_000); !cached || !known {
		t.Fatalf("completed release reported cached=%v known=%v", cached, known)
	}
}
