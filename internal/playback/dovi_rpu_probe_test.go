package playback

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The real failure exits 0: ffmpeg treats a per-packet bitstream-filter error
// as non-fatal and keeps running, so only stderr reveals that every packet was
// rejected. Trusting the exit code alone is what let a broken strip reach a
// live session.
func TestProbeOutputDetectsRejectedPackets(t *testing.T) {
	rejected := `[dovi_rpu @ 0x55] Failed to read unit 1 (type 39).
[dovi_rpu @ 0x55] Failed to read access unit from packet.
[vost#0:0/copy @ 0x55] Error applying bitstream filters to a packet: Invalid data found when processing input`

	if !dvRPUOutputFailed(rejected) {
		t.Fatal("a stream of rejected packets was read as success")
	}
	if dvRPUOutputFailed("") {
		t.Fatal("clean output was read as a failure")
	}
	if dvRPUOutputFailed("[hevc @ 0x55] Stream #0:0: Video: hevc") {
		t.Fatal("ordinary progress output was read as a failure")
	}
}

func writeProbeFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "film.mkv")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write probe fixture: %v", err)
	}
	return path
}

// Anything that stops the probe from reaching a conclusion — a cancelled
// request, a cold mount that outruns the timeout, an ffmpeg that will not
// start — must leave the strip on and leave the cache empty. Caching it would
// disable the strip for that file for every later viewer, which is the
// opposite of the nil-probe rule above.
func TestInconclusiveProbeIsNeitherFatalNorCached(t *testing.T) {
	path := writeProbeFile(t, "not really a movie")
	probe := NewDVRPUProbe()

	// A binary that does not exist fails to start: no verdict on the file.
	if !probe.CanStrip(context.Background(), filepath.Join(t.TempDir(), "no-such-ffmpeg"), path) {
		t.Fatal("an ffmpeg that could not run suppressed the strip")
	}
	probe.mu.Lock()
	cached := len(probe.results)
	probe.mu.Unlock()
	if cached != 0 {
		t.Fatalf("an inconclusive probe was cached: %d entries", cached)
	}
}
