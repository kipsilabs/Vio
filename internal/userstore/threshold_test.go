package userstore

import (
	"testing"
)

// The watched threshold finishes an item; the min-resume floor discards
// progress below it.
func TestResolveProgressStateThresholds(t *testing.T) {
	percent := ProgressThresholds{WatchedPct: 90, MinResumePct: 5}
	for _, tc := range []struct {
		name          string
		position      float64
		duration      float64
		wantCompleted bool
		wantSkip      bool
	}{
		{name: "inside credits", thresholds: ProgressThresholds{CreditsStartSeconds: 850}, position: 860, wantCompleted: true},
		{name: "before credits", thresholds: ProgressThresholds{CreditsStartSeconds: 850}, position: 840, wantPosition: 840},
		{name: "credits under a raised floor", thresholds: ProgressThresholds{WatchedPct: 90, MinResumePct: 88, CreditsStartSeconds: 850}, position: 860, wantCompleted: true},
		{name: "below the floor before credits", thresholds: ProgressThresholds{WatchedPct: 90, MinResumePct: 88, CreditsStartSeconds: 850}, position: 840, wantPosition: 840, wantSkip: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, completed, skip := ResolveProgressState(tc.position, tc.duration, percent)
			if completed != tc.wantCompleted || skip != tc.wantSkip {
				t.Fatalf("= (completed %v, skip %v), want (%v, %v)", completed, skip, tc.wantCompleted, tc.wantSkip)
			}
		})
	}
}

// A fixed time into playback replaces the percentage floor: a minute into a
// two-hour film is kept although it is under 5% of the runtime, and progress
// before that minute is dropped even on a short episode where it is well past
// 5%. Finishing still wins over the floor.
func TestResolveProgressStateMinResumeTime(t *testing.T) {
	minute := ProgressThresholds{WatchedPct: 90, MinResumePct: 5, MinResumeSeconds: 60}
	for _, tc := range []struct {
		name          string
		position      float64
		duration      float64
		wantCompleted bool
		wantSkip      bool
	}{
		{name: "past a minute into a long film", position: 61, duration: 7200},
		{name: "at a minute", position: 60, duration: 7200},
		{name: "under a minute into a short episode", position: 50, duration: 600, wantSkip: true},
		{name: "a clip shorter than the floor finishes", position: 50, duration: 55, wantCompleted: true},
		{name: "under a minute with an unknown runtime", position: 10, duration: 0, wantSkip: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, completed, skip := ResolveProgressState(tc.position, tc.duration, minute)
			if completed != tc.wantCompleted || skip != tc.wantSkip {
				t.Fatalf("= (completed %v, skip %v), want (%v, %v)", completed, skip, tc.wantCompleted, tc.wantSkip)
			}
		})
	}
}
