package playback

import (
	"testing"
	"time"
)

// A stale produced head is only a stall when the encoder is idle: a partial
// segment touched within the active wait means a slow encode still on the
// request, and a restart would begin the same segment again.
func TestSlowEncoderStillWriting(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		temp time.Time
		want bool
	}{
		{"touched now", now, true},
		{"touched within the wait", now.Add(-activeSegmentWait / 2), true},
		{"idle past the wait", now.Add(-activeSegmentWait - time.Second), false},
		{"no partial segment", time.Time{}, false},
		{"timestamp ahead of now", now.Add(time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			progress := SegmentProgress{ActiveTempAt: tc.temp}
			if got := slowEncoderStillWriting(progress, now); got != tc.want {
				t.Fatalf("slowEncoderStillWriting(%v) = %v, want %v", tc.temp, got, tc.want)
			}
		})
	}
}
