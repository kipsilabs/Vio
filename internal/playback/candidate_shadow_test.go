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

// A plan for an adapted route must not claim the subtitle inventory was never
// established. The walk sets that claim on its base plan and every adapted
// route overwrites the subtitle claims with the resolved policy's; repeating
// it after the route tells the client a transcode's menu is still unestablished.
// The client answers that by polling the inventory and replanning the same
// no-op selection on every poll, which the live matrix recorded as a
// track_change loop after a seek.
func TestAdaptedPlanDoesNotClaimUnestablishedSubtitleInventory(t *testing.T) {
	input := hevcTranscodePlannerInputV3(false, false, false)
	input.InventoryProvenance = "declared"
	walk := planPlaybackWalkV3(input)
	candidate := PlanPlaybackCandidateV3(input)
	for name, result := range map[string]PlannerResultV3{"walk": walk, "candidate": candidate} {
		if result.Plan == nil {
			t.Fatalf("%s: %s", name, ExplainPlannerResultV3(result))
		}
		if result.Plan.Delivery == DeliveryOriginalHTTPV3 {
			t.Fatalf("%s planned direct play; this test needs an adapted route", name)
		}
		if got := result.Plan.Claims.Subtitles.Reason; got == SubtitleReasonInventoryUnavailableV3 {
			t.Fatalf("%s adapted plan claims %q; the client would poll the inventory and replan", name, got)
		}
	}
	if walk.Plan.Claims.Subtitles.Reason != candidate.Plan.Claims.Subtitles.Reason {
		t.Fatalf("subtitle claim: walk=%q candidate=%q",
			walk.Plan.Claims.Subtitles.Reason, candidate.Plan.Claims.Subtitles.Reason)
	}
}
