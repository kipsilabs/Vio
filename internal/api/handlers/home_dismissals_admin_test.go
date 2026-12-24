package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

type homeDismissalTestStore struct {
	userstore.UserStore
	cw, nextUp []userstore.HomeItemDismissal
	progress   map[string]userstore.WatchProgress
}

func (s *homeDismissalTestStore) ListHomeDismissals(_ context.Context, _ string, surface string) ([]userstore.HomeItemDismissal, error) {
	switch surface {
	case userstore.HomeSurfaceContinueWatching:
		return s.cw, nil
	case userstore.HomeSurfaceNextUp:
		return s.nextUp, nil
	}
	return nil, nil
}

func (s *homeDismissalTestStore) ListProgressByMediaItems(_ context.Context, _ string, ids []string) (map[string]userstore.WatchProgress, error) {
	out := map[string]userstore.WatchProgress{}
	for _, id := range ids {
		if p, ok := s.progress[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}

type homeDismissalTestProvider struct{ store userstore.UserStore }

func (p homeDismissalTestProvider) ForUser(context.Context, int) (userstore.UserStore, error) {
	return p.store, nil
}
func (homeDismissalTestProvider) Close() error { return nil }

type homeDismissalTestDrops struct {
	drops []catalog.DroppedSeries
}

func (d *homeDismissalTestDrops) ResolveDropSeries(context.Context, string) (string, bool, error) {
	return "", false, nil
}
func (d *homeDismissalTestDrops) Drop(context.Context, int, string, string) error   { return nil }
func (d *homeDismissalTestDrops) Undrop(context.Context, int, string, string) error { return nil }
func (d *homeDismissalTestDrops) ListDropped(context.Context, int, string, []string) ([]catalog.DroppedSeries, error) {
	return d.drops, nil
}

type homeDismissalTestAccess struct{}

func (homeDismissalTestAccess) EnsureAccessible(context.Context, string, catalog.AccessFilter) error {
	return nil
}

// A Continue Watching dismissal is listed only while the progress still
// carries the stamp it was dismissed at; next-up cards and active drops are
// listed, ended drops are not, and the result is newest first.
func TestListHomeDismissalsFiltersEndedRowsAndSortsNewestFirst(t *testing.T) {
	t.Parallel()

	stamp := "2026-01-02T03:04:05Z"
	oldStamp := "2025-01-01T00:00:00Z"
	series := "series:severance"
	store := &homeDismissalTestStore{
		cw: []userstore.HomeItemDismissal{
			{Surface: userstore.HomeSurfaceContinueWatching, MediaItemID: "movie:current", ProgressUpdatedAt: &stamp, DismissedAt: "2026-01-02T03:04:05Z"},
			{Surface: userstore.HomeSurfaceContinueWatching, MediaItemID: "movie:played-again", ProgressUpdatedAt: &oldStamp, DismissedAt: "2026-01-01T00:00:00Z"},
		},
		nextUp: []userstore.HomeItemDismissal{
			{Surface: userstore.HomeSurfaceNextUp, MediaItemID: "episode:one", SeriesID: &series, DismissedAt: "2026-01-03T00:00:00Z"},
		},
		progress: map[string]userstore.WatchProgress{
			"movie:current":      {MediaItemID: "movie:current", UpdatedAt: stamp},
			"movie:played-again": {MediaItemID: "movie:played-again", UpdatedAt: "2026-01-04T00:00:00Z"},
		},
	}
	drops := &homeDismissalTestDrops{drops: []catalog.DroppedSeries{
		{SeriesID: "series:active", DroppedAt: time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC), Active: true},
		{SeriesID: "series:ended", DroppedAt: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), Active: false},
	}}
	h := NewHomeDismissalHandler(homeDismissalTestProvider{store: store})
	h.SetSeriesDrops(drops, homeDismissalTestAccess{})

	views, err := h.ListHomeDismissals(context.Background(), 7, "p1")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]HomeDismissalView{}
	for _, v := range views {
		key := v.Surface + "/" + v.ItemID
		got[key] = v
	}
	if _, ok := got["continue_watching/movie:played-again"]; ok {
		t.Errorf("played-again dismissal is listed: %+v", views)
	}
	if v, ok := got["continue_watching/movie:current"]; !ok || v.ProgressUpdatedAt == nil || v.ProgressUpdatedAt.UTC().Format(time.RFC3339) != stamp {
		t.Errorf("current dismissal = %+v, want the stored stamp", v)
	}
	if v, ok := got["next_up/episode:one"]; !ok || v.SeriesID != series {
		t.Errorf("next-up dismissal = %+v", v)
	}
	if v, ok := got["next_up/series:active"]; !ok || !v.DroppedSeries {
		t.Errorf("active drop = %+v", v)
	}
	if _, ok := got["next_up/series:ended"]; ok {
		t.Errorf("ended drop is listed: %+v", views)
	}
	if len(views) != 3 {
		t.Fatalf("got %d views, want 3: %+v", len(views), views)
	}
	if views[0].ItemID != "series:active" || views[1].ItemID != "episode:one" {
		t.Errorf("order = %s, %s, %s; want newest first", views[0].ItemID, views[1].ItemID, views[2].ItemID)
	}
}
