package playback

import "testing"

// TestCopyKeyframeAtOrBefore pins the index-to-anchor mapping: the greatest
// keyframe strictly before the request, refusing an exact hit so the caller
// probes the pre-roll packet.
func TestCopyKeyframeAtOrBefore(t *testing.T) {
	keyframes := []float64{0, 2, 4, 6}
	for _, tc := range []struct {
		name      string
		requested float64
		want      float64
		ok        bool
	}{
		{name: "mid GOP", requested: 3, want: 2, ok: true},
		{name: "exact keyframe", requested: 4},
		{name: "after a keyframe", requested: 4.5, want: 4, ok: true},
		{name: "before the first", requested: 0},
		{name: "past the last", requested: 9, want: 6, ok: true},
		{name: "negative", requested: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := copyKeyframeAtOrBefore(keyframes, tc.requested)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("anchor = %v ok = %t, want %v %t", got, ok, tc.want, tc.ok)
			}
		})
	}
}
