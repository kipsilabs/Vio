package handlers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/sections"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

type pagedProgressStore struct {
	userstore.UserStore
	entries            []userstore.WatchProgress
	reads              int
	failAfterFirstPage bool
}

func (s *pagedProgressStore) ListProgress(_ context.Context, _, _ string, limit, offset int) ([]userstore.WatchProgress, error) {
	s.reads++
	if s.failAfterFirstPage && offset > 0 {
		return nil, errors.New("progress page unavailable")
	}
	if offset >= len(s.entries) {
		return nil, nil
	}
	return s.entries[offset:min(offset+limit, len(s.entries))], nil
}

func (s *pagedProgressStore) ItemUserFlags(context.Context, string, []string, []string) (map[string]userstore.ItemUserFlags, bool, error) {
	return nil, true, nil
}

func (s *pagedProgressStore) ForUser(context.Context, int) (userstore.UserStore, error) {
	return s, nil
}

func (s *pagedProgressStore) Close() error { return nil }

// droppedPrefixFetcher serves nextUp as the Next Up row and treats every
// entry whose ID starts with "dropped" as a dropped series' episode.
type droppedPrefixFetcher struct {
	nextUp []sections.SectionItemMeta
}

func (f droppedPrefixFetcher) FetchNextUpItems(context.Context, int, string, *int, []int, catalog.AccessFilter, int) ([]*models.MediaItem, map[string]sections.SectionItemMeta, error) {
	items := make([]*models.MediaItem, 0, len(f.nextUp))
	meta := make(map[string]sections.SectionItemMeta, len(f.nextUp))
	for _, m := range f.nextUp {
		id := *m.SeriesID
		items = append(items, &models.MediaItem{ContentID: id})
		meta[id] = m
	}
	return items, meta, nil
}

func (droppedPrefixFetcher) FilterDroppedProgress(_ context.Context, _ int, _ string, entries []userstore.WatchProgress) ([]userstore.WatchProgress, error) {
	var kept []userstore.WatchProgress
	for _, entry := range entries {
		if !strings.HasPrefix(entry.MediaItemID, "dropped") {
			kept = append(kept, entry)
		}
	}
	return kept, nil
}

func progressIDs(entries []userstore.WatchProgress) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.MediaItemID)
	}
	return ids
}

func TestLiveContinueWatchingProgressFillsPastDroppedSeries(t *testing.T) {
	store := &pagedProgressStore{}
	for i := range 4 {
		store.entries = append(store.entries, userstore.WatchProgress{MediaItemID: fmt.Sprintf("dropped-%d", i)})
	}
	store.entries = append(store.entries,
		userstore.WatchProgress{MediaItemID: "keep-1"},
		userstore.WatchProgress{MediaItemID: "keep-2"},
		userstore.WatchProgress{MediaItemID: "keep-3"},
	)
	h := &RecommendationsHandler{WatchTonightFetcher: droppedPrefixFetcher{}}

	got, err := h.liveContinueWatchingProgress(t.Context(), store, 1, "p", catalog.AccessFilter{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if ids := progressIDs(got); !slices.Equal(ids, []string{"keep-1", "keep-2"}) {
		t.Fatalf("entries = %v, want the first two not dropped", ids)
	}
}

func TestLiveContinueWatchingProgressStopsWhenSourceRunsOut(t *testing.T) {
	store := &pagedProgressStore{entries: []userstore.WatchProgress{{MediaItemID: "dropped-1"}, {MediaItemID: "keep-1"}, {MediaItemID: "dropped-2"}}}
	h := &RecommendationsHandler{WatchTonightFetcher: droppedPrefixFetcher{}}

	got, err := h.liveContinueWatchingProgress(t.Context(), store, 1, "p", catalog.AccessFilter{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if ids := progressIDs(got); !slices.Equal(ids, []string{"keep-1"}) || store.reads != 2 {
		t.Fatalf("entries = %v after %d reads, want [keep-1] after 2", ids, store.reads)
	}
}

func TestWatchTonightFillsPagePastMissingEpisode(t *testing.T) {
	for _, tc := range []struct {
		name                string
		progress, available []string
	}{
		{"missing first page", []string{"missing1", "missing2", "a"}, []string{"a"}},
		{"short last page", []string{"a", "b", "missing1", "missing2", "c"}, []string{"a", "b", "c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &pagedProgressStore{}
			for _, id := range tc.progress {
				store.entries = append(store.entries, userstore.WatchProgress{MediaItemID: id})
			}
			var fetcher stubDiscoverFetcher
			for _, id := range tc.available {
				fetcher.episodes = append(fetcher.episodes, &models.MediaItem{ContentID: id, Type: "episode"})
			}
			h := &RecommendationsHandler{storeProvider: store, Fetcher: fetcher, WatchTonightFetcher: droppedPrefixFetcher{}}
			view, err := h.WatchTonightCards(t.Context(), 7, "p1", catalog.AccessFilter{}, "continue", nil, nil, len(tc.available))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, card := range view.Cards {
				got = append(got, card.ContentID)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.available) {
				t.Fatalf("got %v, want %v", got, tc.available)
			}
		})
	}
}

func TestWatchTonightMissingProgressLeavesRoomForNextUp(t *testing.T) {
	a, b := "a", "b"
	h := &RecommendationsHandler{
		storeProvider:       &pagedProgressStore{entries: []userstore.WatchProgress{{MediaItemID: "missing"}}},
		Fetcher:             stubDiscoverFetcher{episodes: []*models.MediaItem{{ContentID: a, Type: "episode"}, {ContentID: b, Type: "episode"}}},
		WatchTonightFetcher: droppedPrefixFetcher{nextUp: []sections.SectionItemMeta{{SeriesID: &a}, {SeriesID: &b}}},
	}
	view, err := h.WatchTonight(t.Context(), 7, "p1", catalog.AccessFilter{}, 2)
	if err != nil || len(view.Items) != 2 {
		t.Fatalf("want both Next Up cards, got %v, %v", view.Items, err)
	}
}

func TestWatchTonightContinueHasMorePastExcludedProgress(t *testing.T) {
	store := &pagedProgressStore{}
	var fetcher stubDiscoverFetcher
	for _, id := range []string{"missing", "a", "b", "x", "c"} {
		store.entries = append(store.entries, userstore.WatchProgress{MediaItemID: id})
		if id != "missing" {
			fetcher.items = append(fetcher.items, &models.MediaItem{ContentID: id, Type: "movie"})
		}
	}
	h := &RecommendationsHandler{storeProvider: store, Fetcher: fetcher, WatchTonightFetcher: droppedPrefixFetcher{}}
	view, err := h.WatchTonightCards(t.Context(), 7, "p1", catalog.AccessFilter{}, "continue", nil, map[string]struct{}{"x": {}}, 2)
	if err != nil || !view.HasMore || len(view.Cards) != 2 || view.Cards[0].ContentID != "a" || view.Cards[1].ContentID != "b" {
		t.Fatalf("want a and b with a further card available, got %v, hasMore=%v, err=%v", view.Cards, view.HasMore, err)
	}
}

func TestWatchTonightKeepsPlayableCardsWhenRefillFails(t *testing.T) {
	store := &pagedProgressStore{
		entries:            []userstore.WatchProgress{{MediaItemID: "paused"}, {MediaItemID: "missing"}, {MediaItemID: "missing2"}, {MediaItemID: "later"}},
		failAfterFirstPage: true,
	}
	next := "next"
	h := &RecommendationsHandler{
		storeProvider: store,
		Fetcher: stubDiscoverFetcher{
			items:    []*models.MediaItem{{ContentID: "paused", Type: "movie"}, {ContentID: "later", Type: "movie"}},
			episodes: []*models.MediaItem{{ContentID: next, Type: "episode"}},
		},
		WatchTonightFetcher: droppedPrefixFetcher{nextUp: []sections.SectionItemMeta{{SeriesID: &next}}},
	}
	view, err := h.WatchTonight(t.Context(), 7, "p1", catalog.AccessFilter{}, 2)
	if err != nil || len(view.Items) != 2 || view.Items[0].ContentID != "paused" || view.Items[1].ContentID != next {
		t.Fatalf("want paused and next after refill failed, got %v, %v", view.Items, err)
	}
	// A swipe page must not claim there are no more cards when the store
	// could not read the page containing "later".
	if _, err := h.WatchTonightCards(t.Context(), 7, "p1", catalog.AccessFilter{}, "continue", nil, nil, 2); err == nil {
		t.Fatal("expected a refill error instead of a final page")
	}
}

type unavailableProgressFetcher struct {
	stubDiscoverFetcher
}

func (f unavailableProgressFetcher) FetchPresentEpisodesByContentIDs(ctx context.Context, ids []string, filter catalog.AccessFilter) ([]*models.MediaItem, map[string]sections.SectionItemMeta, error) {
	if slices.Contains(ids, "unavailable") {
		return nil, nil, errors.New("episode lookup unavailable")
	}
	return f.stubDiscoverFetcher.FetchPresentEpisodesByContentIDs(ctx, ids, filter)
}

func TestWatchTonightLookupFailureLeavesRoomForNextUp(t *testing.T) {
	next := "next"
	h := &RecommendationsHandler{
		storeProvider:       &pagedProgressStore{entries: []userstore.WatchProgress{{MediaItemID: "unavailable"}}},
		Fetcher:             unavailableProgressFetcher{stubDiscoverFetcher{episodes: []*models.MediaItem{{ContentID: next, Type: "episode"}}}},
		WatchTonightFetcher: droppedPrefixFetcher{nextUp: []sections.SectionItemMeta{{SeriesID: &next}}},
	}
	view, err := h.WatchTonight(t.Context(), 7, "p1", catalog.AccessFilter{}, 1)
	if err != nil || len(view.Items) != 1 || view.Items[0].ContentID != next {
		t.Fatalf("want next when progress lookup fails, got %v, %v", view.Items, err)
	}
	h.WatchTonightFetcher = droppedPrefixFetcher{}
	if _, err := h.WatchTonight(t.Context(), 7, "p1", catalog.AccessFilter{}, 1); err == nil {
		t.Fatal("expected a lookup error when no other suggestions survived")
	}
}
