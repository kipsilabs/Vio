package catalog

import (
	"context"
	"testing"
	"time"
)

type fixedDigitalReleaseChecker bool

func (f fixedDigitalReleaseChecker) HasDigitalRelease(context.Context, int) (bool, error) {
	return bool(f), nil
}

// TestCatalogReleasePastGate pins the age window that skips the
// digital/physical release lookup for long-released catalog movies.
func TestCatalogReleasePastGate(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		year int
		want bool
	}{
		{"unknown year", 0, false},
		{"this year", 2026, false},
		{"last year", 2025, true},
		{"two years back", 2024, true},
		{"catalog title", 2002, true},
		{"future year", 2027, false},
	} {
		if got := catalogReleasePastGate(tc.year, now); got != tc.want {
			t.Fatalf("%s: catalogReleasePastGate(%d) = %t, want %t", tc.name, tc.year, got, tc.want)
		}
	}
}

// TestSkipTheatricalMovieDoesNotGateOldCatalogTitles pins the fix: a movie that
// came out years ago is not refused when TMDB has no digital/physical release
// entry, while a current release with no home-release evidence still is.
func TestSkipTheatricalMovieDoesNotGateOldCatalogTitles(t *testing.T) {
	gate := newTheatricalReleaseGate(fixedDigitalReleaseChecker(false))
	nowYear := time.Now().UTC().Year()

	oldYear := nowYear - 1
	if gate.skipTheatricalMovie(context.Background(), 175614, "tt0328998", "Dil Hai Tumhaara", oldYear, "") {
		t.Fatalf("a %d catalog title with no digital release entry was skipped", oldYear)
	}
	if !gate.skipTheatricalMovie(context.Background(), 1, "tt0000001", "Current Release", nowYear, "") {
		t.Fatal("a current release without home-release evidence was not skipped")
	}
}
