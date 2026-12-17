package playback

import "testing"

// A stored attribution value is trusted only when it is current through the
// row's replan request, and it reports just the entries of the plan asked for.
func TestReportedPlanAttribution(t *testing.T) {
	value := &PlanAttributionV3{Rev: "replan-2", Plans: []PlanAttributionEntryV3{
		{PlanID: "plan-a", MediaTransport: MediaTransportDirectV3, PathGeneration: 2},
		{PlanID: "plan-b", MediaTransport: "regular"},
		{PlanID: "plan-a", MediaTransport: "regular"},
	}}
	entries, trusted := ReportedPlanAttribution(value, "replan-2", "plan-a")
	if !trusted || len(entries) != 2 || entries[0].PathGeneration != 2 || entries[1].MediaTransport != "regular" {
		t.Fatalf("entries = %+v (trusted %v), want plan-a's two entries", entries, trusted)
	}
	if entries, trusted := ReportedPlanAttribution(value, "replan-1", "plan-a"); trusted || entries != nil {
		t.Fatalf("stale value = %+v (trusted %v), want untrusted with no entries", entries, trusted)
	}
	if entries, trusted := ReportedPlanAttribution(nil, "", "plan-a"); trusted || entries != nil {
		t.Fatalf("missing value = %+v (trusted %v), want untrusted", entries, trusted)
	}
	if entries, trusted := ReportedPlanAttribution(value, "replan-2", "plan-c"); !trusted || len(entries) != 0 {
		t.Fatalf("unknown plan = %+v (trusted %v), want trusted with no entries", entries, trusted)
	}
}

func TestStartPlanAttribution(t *testing.T) {
	if StartPlanAttribution(nil) != nil {
		t.Fatal("terminal start stored an attribution value")
	}
	got := StartPlanAttribution(&PlanAttributionEntryV3{PlanID: "p", MediaTransport: MediaTransportDirectV3})
	if got == nil || got.Rev != "" || len(got.Plans) != 1 || got.Plans[0].PlanID != "p" {
		t.Fatalf("start attribution = %+v, want one entry with an empty rev", got)
	}
}
