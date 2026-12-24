package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

func TestResolveItemUserStatesIncludesCompletedEbookReaderProgress(t *testing.T) {
	ctx := context.Background()
	store := newProfileTestStore(t)
	items := []*models.MediaItem{
		{ContentID: "ebook-complete", Type: "ebook", Title: "Complete Ebook"},
		{ContentID: "ebook-progress", Type: "ebook", Title: "Partial Ebook"},
		{ContentID: "ebook-unseen", Type: "ebook", Title: "Unread Ebook"},
	}

	states, err := resolveItemUserStatesWithOptions(ctx, store, "profile-1", nil, items, itemUserStateOptions{
		UserID: 42,
		EbookProgressStore: &fakeEbookReaderProgressLister{
			progress: map[string]EbookReaderProgress{
				"ebook-complete": {
					UserID:    42,
					ProfileID: "profile-1",
					ContentID: "ebook-complete",
					Progress:  0.95,
					UpdatedAt: time.Date(2026, 6, 4, 10, 0, 0, 0, time.UTC),
				},
				"ebook-progress": {
					UserID:    42,
					ProfileID: "profile-1",
					ContentID: "ebook-progress",
					Progress:  0.45,
					UpdatedAt: time.Date(2026, 6, 4, 9, 0, 0, 0, time.UTC),
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("resolveItemUserStatesWithOptions: %v", err)
	}

	if states["ebook-complete"] == nil || !states["ebook-complete"].Played {
		t.Fatalf("completed ebook state = %+v, want played", states["ebook-complete"])
	}
	if states["ebook-progress"] == nil || states["ebook-progress"].Played {
		t.Fatalf("partial ebook state = %+v, want not played", states["ebook-progress"])
	}
	if states["ebook-unseen"] == nil || states["ebook-unseen"].Played {
		t.Fatalf("missing reader progress = %+v, want not played", states["ebook-unseen"])
	}
}

func TestResolveItemUserStatesIncludesCompletedHistory(t *testing.T) {
	ctx := context.Background()
	store := newProfileTestStore(t)
	addCompletedHistoryForUserDataTest(t, store, "movie-history-only")
	items := []*models.MediaItem{
		{ContentID: "movie-history-only", Type: "movie", Title: "Imported Movie"},
	}

	states, err := resolveItemUserStates(ctx, store, "profile-1", nil, items)
	if err != nil {
		t.Fatalf("resolveItemUserStates: %v", err)
	}
	if states["movie-history-only"] == nil || !states["movie-history-only"].Played {
		t.Fatalf("history-only movie state = %+v, want played", states["movie-history-only"])
	}
}

// rollupStateStore answers the episode-count rollup while every other read
// goes to the test store.
type rollupStateStore struct {
	userstore.UserStore
	series, seasons map[string]userstore.SeriesWatchCounts
}

func (s rollupStateStore) SeriesEpisodeWatchCounts(context.Context, string, []string) (map[string]userstore.SeriesWatchCounts, error) {
	return s.series, nil
}

func (s rollupStateStore) SeasonEpisodeWatchCounts(context.Context, string, []string) (map[string]userstore.SeriesWatchCounts, error) {
	return s.seasons, nil
}

func (rollupStateStore) SeriesSeasonWatchCounts(context.Context, string, string) (map[int]userstore.SeriesWatchCounts, error) {
	return map[int]userstore.SeriesWatchCounts{}, nil
}

func (rollupStateStore) SeriesLatestViewedAt(context.Context, string, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (rollupStateStore) SeriesPlayCounts(context.Context, string, []string) (map[string]int, error) {
	return map[string]int{}, nil
}

// TestResolveItemUserStatesDerivesPlayedFromEpisodeCounts: with a rollup, a
// series or season is played when it has available episodes and every one of
// them is watched, and an unfinished parent carries its counts.
func TestResolveItemUserStatesDerivesPlayedFromEpisodeCounts(t *testing.T) {
	ctx := context.Background()
	store := rollupStateStore{
		UserStore: newProfileTestStore(t),
		series: map[string]userstore.SeriesWatchCounts{
			"series-all":   {TotalEpisodes: 5, WatchedCount: 5},
			"series-part":  {TotalEpisodes: 3, WatchedCount: 2},
			"series-empty": {},
		},
		seasons: map[string]userstore.SeriesWatchCounts{
			"season-all": {TotalEpisodes: 2, WatchedCount: 2},
		},
	}
	items := []*models.MediaItem{
		{ContentID: "series-all", Type: "series"},
		{ContentID: "series-part", Type: "series"},
		{ContentID: "series-empty", Type: "series"},
		{ContentID: "season-all", Type: "season"},
	}

	states, err := resolveItemUserStatesWithOptions(ctx, store, "profile-1", nil, items, itemUserStateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !states["series-all"].Played {
		t.Fatalf("fully watched series = %+v, want played", states["series-all"])
	}
	part := states["series-part"]
	if part.Played || part.WatchedCount == nil || *part.WatchedCount != 2 || part.UnplayedCount == nil || *part.UnplayedCount != 1 {
		t.Fatalf("partly watched series = %+v, want not played with 2 watched and 1 unplayed", part)
	}
	if states["series-empty"].Played || states["series-empty"].WatchedCount != nil {
		t.Fatalf("series without episodes = %+v, want not played and no counts", states["series-empty"])
	}
	if !states["season-all"].Played {
		t.Fatalf("fully watched season = %+v, want played", states["season-all"])
	}
}
