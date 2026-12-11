package playback

import (
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// The candidate planner is staged beside the walk while its fork deltas are
// re-derived. This test keeps it callable and well formed: every input returns
// exactly one of a plan or a classified terminal, never both and never neither.
func TestPlanPlaybackCandidateV3ProducesWellFormedResult(t *testing.T) {
	transcode := bitratePolicyFixtureV3()
	transcode.ServerBitrateCapKbps = 4_000

	for _, tc := range []struct {
		name  string
		input PlannerInputV3
	}{
		{name: "direct", input: bitratePolicyFixtureV3()},
		{name: "transcode", input: transcode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := PlanPlaybackCandidateV3(tc.input)
			if result.Plan == nil && result.Terminal == nil {
				t.Fatal("candidate returned neither a plan nor a terminal")
			}
			if result.Plan != nil && result.Terminal != nil {
				t.Fatal("candidate returned both a plan and a terminal")
			}
			if result.Terminal != nil && result.Terminal.Reason == "" {
				t.Fatal("candidate returned a terminal with no reason")
			}
		})
	}
}

// FFmpeg's MP4 muxer refuses a TrueHD stream copy, so a progressive remux
// converts it to AAC even when the client decodes TrueHD. Only the container
// forces the conversion, so the 7.1 track keeps 5.1 surround.
func TestCandidatePlannerConvertsTrueHDOnProgressiveRemux(t *testing.T) {
	input := bitratePolicyFixtureV3()
	input.DeliveryAllowList = []string{DeliveryClassProgressiveV3}
	// The source is Matroska and the client takes only MP4, so a remux is
	// required; the allow list keeps it on the progressive route.
	input.Request.Capabilities.Containers = []string{"mp4"}
	input.EffectiveFile.CodecAudio = "truehd"
	input.EffectiveFile.AudioChannels = 8
	input.EffectiveFile.AudioTracks = []models.AudioTrack{{Codec: "truehd", Channels: 8, Layout: "7.1", Default: true}}
	input.Request.Capabilities.CodecsAudio = append(input.Request.Capabilities.CodecsAudio, "truehd")

	result := PlanPlaybackCandidateV3(input)
	if result.Plan == nil {
		t.Fatalf("expected a progressive remux: %s", ExplainPlannerResultV3(result))
	}
	plan := result.Plan
	if plan.Delivery != DeliveryRemuxProgressiveV3 || plan.EffectiveRecipe.AudioCodec != audioCodecAACV3 {
		t.Fatalf("plan = %s/%s, want progressive remux converting to AAC", plan.Delivery, plan.EffectiveRecipe.AudioCodec)
	}
	if plan.EffectiveRecipe.AudioChannels == nil || *plan.EffectiveRecipe.AudioChannels != 6 {
		t.Fatalf("audio channels = %v, want 5.1", plan.EffectiveRecipe.AudioChannels)
	}
}
