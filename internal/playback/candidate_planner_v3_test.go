package playback

import "testing"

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
