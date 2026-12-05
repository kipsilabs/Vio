package handlers

import "testing"

// TestSameVirtualPinnedCandidate pins the identity rule used to reuse a
// session's live transport: the concrete result id is what matters, and the
// neutral path form may differ between a catalog row and the plan's URI.
func TestSameVirtualPinnedCandidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{name: "same path", a: "virtual://movie/x?result=abc", b: "virtual://movie/x?result=abc", want: true},
		{name: "external vs content id form", a: "virtual://series/tt32766897/1/7?profile=1080p&result=abc", b: "virtual://series/tmdb/259140/1/7?result=abc", want: true},
		{name: "different result", a: "virtual://series/tt32766897/1/7?result=abc", b: "virtual://series/tt32766897/1/7?result=def"},
		{name: "missing result", a: "virtual://series/tt32766897/1/7", b: "virtual://series/tt32766897/1/7?result=abc"},
		{name: "identical empty", a: "", b: "", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameVirtualPinnedCandidate(tc.a, tc.b); got != tc.want {
				t.Fatalf("same = %t, want %t", got, tc.want)
			}
		})
	}
}
