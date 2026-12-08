package playback

import (
	"testing"
)

// Shadow parity between the fork's walk and the staged candidate planner.
// This is the cutover gate: the candidate may become planPlaybackOnceV3 only
// where it reproduces the walk on the same input.
func TestCandidatePlannerMatchesWalkOnFixtures(t *testing.T) {
	inputs := map[string]PlannerInputV3{
		"direct":                 bitratePolicyFixtureV3(),
		"audio-shape":            audioShapePlannerInputV3(),
		"hevc-disabled":          hevcTranscodePlannerInputV3(false, false, false),
		"hevc-enabled-available": hevcTranscodePlannerInputV3(true, true, true),
	}
	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			want := planPlaybackWalkV3(input)
			got := PlanPlaybackCandidateV3(input)

			if (want.Plan == nil) != (got.Plan == nil) {
				t.Fatalf("plan presence differs: walk=%s candidate=%s",
					ExplainPlannerResultV3(want), ExplainPlannerResultV3(got))
			}
			if want.Plan != nil {
				if want.PlayMethod != got.PlayMethod {
					t.Fatalf("play method: walk=%q candidate=%q", want.PlayMethod, got.PlayMethod)
				}
				if want.Plan.Delivery != got.Plan.Delivery {
					t.Fatalf("delivery: walk=%q candidate=%q", want.Plan.Delivery, got.Plan.Delivery)
				}
				return
			}
			if want.Terminal == nil || got.Terminal == nil {
				t.Fatalf("terminal presence: walk=%s candidate=%s",
					ExplainPlannerResultV3(want), ExplainPlannerResultV3(got))
			}
			if want.Terminal.Reason != got.Terminal.Reason {
				t.Fatalf("terminal reason: walk=%q candidate=%q", want.Terminal.Reason, got.Terminal.Reason)
			}
		})
	}
}
