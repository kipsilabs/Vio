package playback

import (
	"encoding/json"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// multiAudioReplanFixture is a virtual-style HDR source with two audio tracks
// and a non-default selection, which is the shape a seek replan carries after
// a sibling adaptation.
func multiAudioReplanFixture() PlannerInputV3 {
	file := detailedFixtureFileV3()
	file.Container = "mkv"
	file.CodecVideo = "hevc"
	file.VideoTracks = []models.VideoTrack{{
		Codec: "hevc", Profile: "Main 10", Level: 153, Width: 3840, Height: 2160,
		FrameRate: "24000/1001", Bitrate: 72_000, BitDepth: 10,
		VideoRange: "HDR", VideoRangeType: "HDR10",
	}}
	file.AudioTracks = []models.AudioTrack{
		{Index: 0, Codec: "eac3", Channels: 6, Layout: "5.1", Language: "en", Default: true},
		{Index: 1, Codec: "eac3", Channels: 6, Layout: "5.1", Language: "de"},
	}
	file.CodecAudio = "eac3"
	file.AudioChannels = 6
	req := validStartRequestV3()
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()
	req.Capabilities.HDRDetails = &HDRCapabilitiesV3{HDR10: true}
	req.ClientPlaybackContext.Output.HDRDetails = req.Capabilities.HDRDetails
	return PlannerInputV3{
		Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 1,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
		Registry: testTransformationRegistryV3(),
	}
}

// A seek replan carries the previous plan's attempt key and the selected audio
// track. If a planner answers with a different track each time, the client
// sends track_change without end. Pin that both planners keep the requested
// track and agree on the replan.
func TestCandidateReplanKeepsTheRequestedAudioTrack(t *testing.T) {
	output := func(in PlannerInputV3) string {
		return in.Request.ClientPlaybackContext.Output.OutputContextID
	}
	run := func(name string, plan func(PlannerInputV3) PlannerResultV3) PlannerResultV3 {
		input := multiAudioReplanFixture()
		first := plan(input)
		if first.Plan == nil {
			t.Fatalf("%s first plan: %s", name, ExplainPlannerResultV3(first))
		}
		if first.Plan.SelectedTracks.Audio == nil || first.Plan.SelectedTracks.Audio.Index == nil || *first.Plan.SelectedTracks.Audio.Index != 1 {
			sel, _ := json.Marshal(first.Plan.SelectedTracks)
			t.Fatalf("%s first plan selected %s, want audio index 1", name, sel)
		}
		replan := input
		replan.AttemptedKeys = []string{PlanAttemptKeyV3(*first.Plan, output(input), nil)}
		second := plan(replan)
		if second.Plan == nil {
			t.Fatalf("%s replan: %s", name, ExplainPlannerResultV3(second))
		}
		if second.Plan.SelectedTracks.Audio == nil || second.Plan.SelectedTracks.Audio.Index == nil || *second.Plan.SelectedTracks.Audio.Index != 1 {
			sel, _ := json.Marshal(second.Plan.SelectedTracks)
			t.Fatalf("%s replan selected %s, want audio index 1", name, sel)
		}
		return second
	}

	walk := run("walk", planPlaybackWalkV3)
	candidate := run("candidate", PlanPlaybackCandidateV3)
	if walk.Plan.Delivery != candidate.Plan.Delivery {
		t.Fatalf("replan delivery: walk=%s candidate=%s", walk.Plan.Delivery, candidate.Plan.Delivery)
	}
	walkSel, _ := json.Marshal(walk.Plan.SelectedTracks)
	candSel, _ := json.Marshal(candidate.Plan.SelectedTracks)
	if string(walkSel) != string(candSel) {
		t.Fatalf("replan selection: walk=%s candidate=%s", walkSel, candSel)
	}
	walkKey := PlanAttemptKeyV3(*walk.Plan, output(multiAudioReplanFixture()), nil)
	candKey := PlanAttemptKeyV3(*candidate.Plan, output(multiAudioReplanFixture()), nil)
	if walkKey != candKey {
		t.Fatalf("replan key: walk=%s candidate=%s", walkKey, candKey)
	}
}
