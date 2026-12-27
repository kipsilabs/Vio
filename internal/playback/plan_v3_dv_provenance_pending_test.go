package playback

import (
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

// unprobedDVFixtureV3 is a provider-declared Dolby Vision row: the range and
// label are known, but no DOVI configuration record, profile or base-layer
// provenance was ever probed. probed stamps the row without adding those facts,
// which is the shape a probe that found no DOVI record leaves behind.
func unprobedDVFixtureV3(probed bool) *models.MediaFile {
	file := managedDynamicRangeFileV3(0, 0, false)
	file.FilePath = "virtual://movie/tt1255833?result=deadbeef"
	file.Container = "virtual"
	file.HDR = true
	file.VideoTracks[0].VideoRange = "DolbyVision"
	file.VideoTracks[0].VideoRangeType = "DOVI"
	file.VideoTracks[0].DolbyVision = "Dolby Vision"
	if probed {
		stamp := time.Now()
		file.ProbeUpdatedAt = &stamp
	}
	return file
}

func TestPlanPlaybackV3UnprobedDVProvenanceAsksForTheProbe(t *testing.T) {
	file := unprobedDVFixtureV3(false)
	// Guard the fixture: the row must carry planner-grade static video fields,
	// or the retryable answer would come from the older metadata gate instead
	// of the DV provenance gate this test covers.
	if !routeVideoMetadataCompleteV3(SourceDescriptorFromFileV3(file, -1)) {
		t.Fatalf("fixture is not statically complete: %s", DVProvenancePendingDetailV3(SourceDescriptorFromFileV3(file, -1)))
	}
	if VirtualRouteVideoMetadataCompleteV3(file) {
		t.Fatal("an unprobed DV row must not skip the probe")
	}
	result := planManagedDynamicRangeV3(t, file, validStartRequestV3())
	if result.Terminal == nil || result.Terminal.Reason != "source_metadata_incomplete" {
		t.Fatalf("terminal = %#v, want retryable source_metadata_incomplete: %s", result.Terminal, ExplainPlannerResultV3(result))
	}
	if !result.Terminal.Retryable {
		t.Fatalf("DV provenance incompleteness must stay retryable")
	}
	if !strings.Contains(result.Terminal.Detail, "dolby vision") {
		t.Fatalf("detail %q does not name the missing DV facts", result.Terminal.Detail)
	}
}

func TestPlanPlaybackV3ProbedDVWithoutProvenanceKeepsTheTerminal(t *testing.T) {
	// A probe already looked for the DOVI record, so a missing profile and base
	// layer is a fact about the bitstream. Asking for another probe would never
	// converge and would hide the real refusal from the version picker.
	file := unprobedDVFixtureV3(true)
	if DVProvenancePendingV3(file, SourceDescriptorFromFileV3(file, -1)) {
		t.Fatal("a probed row is not pending")
	}
	if !VirtualRouteVideoMetadataCompleteV3(file) {
		t.Fatal("a probed row with no DOVI record must stay statically complete")
	}
	result := planManagedDynamicRangeV3(t, file, validStartRequestV3())
	if result.Terminal == nil || result.Terminal.Reason != TerminalHDRTranscodeUnsupportedV3 {
		t.Fatalf("terminal = %#v, want %s: %s", result.Terminal, TerminalHDRTranscodeUnsupportedV3, ExplainPlannerResultV3(result))
	}
	if result.Terminal.Retryable {
		t.Fatal("a probed DV row with no provable base layer is a non-retryable refusal")
	}
}

func TestDVProvenancePendingV3OnlyHoldsRowsThatCanStillLearnAProfile(t *testing.T) {
	file := unprobedDVFixtureV3(false)
	if !DVProvenancePendingV3(file, SourceDescriptorFromFileV3(file, -1)) {
		t.Fatal("an unprobed virtual DV row with no profile is pending")
	}
	// A profile already recorded by a probe is the scanner's answer; the
	// legacy-provenance repair owns completing the base-layer flags.
	file.VideoTracks[0].DVProfile = 8
	if DVProvenancePendingV3(file, SourceDescriptorFromFileV3(file, -1)) {
		t.Fatal("a known DV profile is not pending")
	}
	// A local row is probed by the ingest/repair path, not the virtual probe.
	local := unprobedDVFixtureV3(false)
	local.FilePath = "/media/movie.mkv"
	local.Container = "mkv"
	if DVProvenancePendingV3(local, SourceDescriptorFromFileV3(local, -1)) {
		t.Fatal("a local row is not the virtual probe's pending case")
	}
}
