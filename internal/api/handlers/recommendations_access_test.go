package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/recommendations"
	"github.com/Silo-Server/silo-server/internal/sections"
)

// fakeRecsEngine answers a fixed list and records what it was asked.
type fakeRecsEngine struct {
	items        []recommendations.ScoredItem
	similarCalls int
	becauseCalls int
	becauseLimit int
	becauseWith  catalog.AccessFilter
}

func (f *fakeRecsEngine) SimilarItems(context.Context, int, string, string, int, catalog.AccessFilter) ([]recommendations.ScoredItem, error) {
	f.similarCalls++
	return f.items, nil
}

func (f *fakeRecsEngine) SimilarItemsWithReasons(ctx context.Context, userID int, profileID, itemID string, limit int, filter catalog.AccessFilter) ([]recommendations.ScoredItem, error) {
	return f.SimilarItems(ctx, userID, profileID, itemID, limit, filter)
}

func (f *fakeRecsEngine) BecauseYouWatched(_ context.Context, _ int, _, _ string, limit int, filter catalog.AccessFilter) ([]recommendations.ScoredItem, error) {
	f.becauseCalls++
	f.becauseLimit = limit
	f.becauseWith = filter
	return f.items, nil
}

func (f *fakeRecsEngine) GetTasteProfileSummary(context.Context, int, string) (*recommendations.TasteProfileSummary, error) {
	return nil, nil
}

// fakeAccessibleIDs admits every item outside hidden.
type fakeAccessibleIDs struct {
	hidden map[string]struct{}
	err    error
}

func (f fakeAccessibleIDs) FilterAccessibleItemIDs(_ context.Context, ids []string, _ catalog.AccessFilter) (map[string]struct{}, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, hidden := f.hidden[id]; !hidden {
			out[id] = struct{}{}
		}
	}
	return out, nil
}

func scored(ids ...string) []recommendations.ScoredItem {
	items := make([]recommendations.ScoredItem, len(ids))
	for i, id := range ids {
		items[i] = recommendations.ScoredItem{MediaItemID: id, Score: float64(len(ids) - i)}
	}
	return items
}

func scoredIDs(items []recommendations.ScoredItem) []string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.MediaItemID
	}
	return ids
}

// restrictedRecsRequest is a v1 request for the anchored list, made by a
// profile whose scope allows library 4 only.
func restrictedRecsRequest(path, itemID string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("item_id", itemID)
	ctx := authenticatedRecsContext(req.Context(), rctx)
	ctx = access.SetScope(ctx, access.Scope{UserID: 7, ProfileID: "profile-1", AllowedLibraryIDs: []int{4}, LibrariesRestricted: true})
	return req.WithContext(ctx)
}

func decodeScoredItems(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var resp scoredItemsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Items == nil {
		t.Fatal("items must be an array, got null")
	}
	return scoredIDs(resp.Items)
}

// The v1 Similar and Because You Watched lists answer only identifiers the
// viewer can see, in the engine's order.
func TestV1AnchoredRecommendationsDropInaccessibleItems(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		handle func(*RecommendationsHandler, http.ResponseWriter, *http.Request)
	}{
		{"similar", "/recommendations/similar/anchor", (*RecommendationsHandler).HandleSimilar},
		{"because watched", "/recommendations/because-watched/anchor", (*RecommendationsHandler).HandleBecauseWatched},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &fakeRecsEngine{items: scored("a", "adult-1", "b", "adult-2", "c")}
			h := NewRecommendationsHandler(engine, nil, nil, nil, nil, true)
			h.accessibleIDs = fakeAccessibleIDs{hidden: map[string]struct{}{"adult-1": {}, "adult-2": {}}}

			rec := httptest.NewRecorder()
			tc.handle(h, rec, restrictedRecsRequest(tc.path, "anchor"))
			if got := decodeScoredItems(t, rec); !slices.Equal(got, []string{"a", "b", "c"}) {
				t.Fatalf("items = %v, want [a b c]", got)
			}
		})
	}
}

// Because You Watched ranks under the viewer's scope, not only filters after.
func TestBecauseWatchedRanksUnderTheViewerScope(t *testing.T) {
	engine := &fakeRecsEngine{items: scored("a")}
	h := NewRecommendationsHandler(engine, nil, nil, nil, nil, true)
	h.accessibleIDs = fakeAccessibleIDs{}

	rec := httptest.NewRecorder()
	h.HandleBecauseWatched(rec, restrictedRecsRequest("/recommendations/because-watched/anchor", "anchor"))
	decodeScoredItems(t, rec)
	if !slices.Equal(engine.becauseWith.AllowedLibraryIDs, []int{4}) || engine.becauseWith.UserID != 7 || engine.becauseWith.ProfileID != "profile-1" {
		t.Fatalf("engine filter = %+v, want the request scope", engine.becauseWith)
	}
}

// The shared service caps Because You Watched at the row maximum before the
// engine triples the limit into candidate queries; v1 forwards any positive
// limit.
func TestBecauseWatchedCapsTheEngineLimit(t *testing.T) {
	for _, tc := range []struct{ limit, want int }{{0, 20}, {50, 50}, {51, 50}, {math.MaxInt, 50}} {
		engine := &fakeRecsEngine{}
		h := NewRecommendationsHandler(engine, nil, nil, nil, nil, true)
		h.accessibleIDs = fakeAccessibleIDs{}
		if _, err := h.BecauseWatched(t.Context(), 7, "profile-1", "anchor", tc.limit, catalog.AccessFilter{}); err != nil {
			t.Fatal(err)
		}
		if engine.becauseCalls != 1 || engine.becauseLimit != tc.want {
			t.Fatalf("limit %d: engine calls %d with limit %d; want one with %d", tc.limit, engine.becauseCalls, engine.becauseLimit, tc.want)
		}
	}
}

// An anchor the viewer cannot see answers what an unknown anchor answers: an
// empty list, without running the engine, on v1 and on the v2 seams.
func TestInaccessibleAnchorAnswersLikeAnUnknownOne(t *testing.T) {
	engine := &fakeRecsEngine{items: scored("a", "b")}
	h := NewRecommendationsHandler(engine, nil, nil, nil, nil, true)
	h.accessibleIDs = fakeAccessibleIDs{hidden: map[string]struct{}{"hidden-anchor": {}}}

	for _, tc := range []struct {
		name   string
		path   string
		handle func(*RecommendationsHandler, http.ResponseWriter, *http.Request)
	}{
		{"v1 similar", "/recommendations/similar/hidden-anchor", (*RecommendationsHandler).HandleSimilar},
		{"v1 because watched", "/recommendations/because-watched/hidden-anchor", (*RecommendationsHandler).HandleBecauseWatched},
	} {
		rec := httptest.NewRecorder()
		tc.handle(h, rec, restrictedRecsRequest(tc.path, "hidden-anchor"))
		if got := decodeScoredItems(t, rec); len(got) != 0 {
			t.Fatalf("%s: items = %v, want none", tc.name, got)
		}
	}

	filter := catalog.AccessFilter{UserID: 7, ProfileID: "profile-1"}
	h.Fetcher = stubDiscoverFetcher{}
	similar, err := h.SimilarCards(t.Context(), 7, "profile-1", "hidden-anchor", 10, filter)
	if err != nil || len(similar) != 0 {
		t.Fatalf("v2 similar = %v, %v; want none", similar, err)
	}
	because, err := h.BecauseWatchedCards(t.Context(), 7, "profile-1", "hidden-anchor", 10, filter)
	if err != nil || len(because) != 0 {
		t.Fatalf("v2 because watched = %v, %v; want none", because, err)
	}
	if engine.similarCalls != 0 || engine.becauseCalls != 0 {
		t.Fatalf("engine ran %d similar and %d because-watched reads for a hidden anchor", engine.similarCalls, engine.becauseCalls)
	}
}

func TestKeepAccessible(t *testing.T) {
	h := &RecommendationsHandler{accessibleIDs: fakeAccessibleIDs{hidden: map[string]struct{}{"x": {}}}}
	got, err := h.keepAccessible(t.Context(), scored("c", "x", "a", "b"), catalog.AccessFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := scoredIDs(got); !slices.Equal(ids, []string{"c", "a", "b"}) {
		t.Fatalf("kept = %v, want [c a b] in the given order", ids)
	}

	// A failed check is an error, never the unfiltered list.
	h.accessibleIDs = fakeAccessibleIDs{err: errors.New("db down")}
	if _, err := h.keepAccessible(t.Context(), scored("a"), catalog.AccessFilter{}); err == nil {
		t.Fatal("keepAccessible answered without its access check")
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError {
			t.Fatalf("err = %v, want a 500 API error", err)
		}
	}

	// With no access check wired, nothing is shown.
	h.accessibleIDs = nil
	if got, err := h.keepAccessible(t.Context(), scored("a"), catalog.AccessFilter{}); err != nil || len(got) != 0 {
		t.Fatalf("unwired keepAccessible = %v, %v; want none", got, err)
	}
}

// The v1 Recently Added list, which reads the server-wide query, answers only
// the titles the viewer's libraries hold, newest first.
func TestV1RecentlyAddedDropsInaccessibleItemsPostgres(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	prefix := fmt.Sprintf("v1-recent-access-%d-", time.Now().UnixNano())
	library := func(name string) int {
		var id int
		if err := pool.QueryRow(t.Context(), `INSERT INTO media_folders (type,name) VALUES ('movies',$1) RETURNING id`, prefix+name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	kids, adults := library("kids"), library("adults")
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id LIKE $1`, prefix+"%")
		_, _ = pool.Exec(ctx, `DELETE FROM media_folders WHERE id = ANY($1)`, []int{kids, adults})
	})
	// Created in the future so they lead the server-wide list; newest first
	// is kids-2, adult-1, kids-1, adult-0, kids-0.
	var want []string
	for i, id := range []string{"kids-0", "adult-0", "kids-1", "adult-1", "kids-2"} {
		lib := kids
		if strings.HasPrefix(id, "adult") {
			lib = adults
		} else {
			want = append([]string{prefix + id}, want...)
		}
		exec(`INSERT INTO media_items (content_id,type,title,status,genres,created_at) VALUES ($1,'movie',$1,'matched','{}',NOW() + make_interval(hours => 1000 + $2))`, prefix+id, i)
		exec(`INSERT INTO media_item_libraries (content_id,media_folder_id) VALUES ($1,$2)`, prefix+id, lib)
	}

	h := NewRecommendationsHandler(nil, nil, nil, nil, recommendations.NewRepo(pool), true)
	req := httptest.NewRequest(http.MethodGet, "/recommendations/recently-added?limit=50", nil)
	ctx := authenticatedRecsContext(req.Context(), nil)
	ctx = access.SetScope(ctx, access.Scope{UserID: 7, ProfileID: "profile-1", AllowedLibraryIDs: []int{kids}, LibrariesRestricted: true})
	rec := httptest.NewRecorder()
	h.HandleRecentlyAdded(rec, req.WithContext(ctx))

	var got []string
	for _, id := range decodeScoredItems(t, rec) {
		if strings.HasPrefix(id, prefix) {
			got = append(got, id)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("recently added = %v, want the kids titles newest first %v", got, want)
	}

	// Hidden titles newer than every visible one do not take the list's
	// places: it reads past them to fill the limit.
	for i := range 10 {
		id := fmt.Sprintf("%snewer-adult-%d", prefix, i)
		exec(`INSERT INTO media_items (content_id,type,title,status,genres,created_at) VALUES ($1,'movie',$1,'matched','{}',NOW() + make_interval(hours => 2000 + $2))`, id, i)
		exec(`INSERT INTO media_item_libraries (content_id,media_folder_id) VALUES ($1,$2)`, id, adults)
	}
	req = httptest.NewRequest(http.MethodGet, "/recommendations/recently-added?limit=2", nil)
	rec = httptest.NewRecorder()
	h.HandleRecentlyAdded(rec, req.WithContext(ctx))
	if got := decodeScoredItems(t, rec); !slices.Equal(got, want[:2]) {
		t.Fatalf("recently added with limit 2 = %v, want %v", got, want[:2])
	}

	// Removing the newer titles' last library leaves their metadata for
	// history. They must not take a place for an unrestricted viewer either.
	exec(`DELETE FROM media_item_libraries WHERE media_folder_id = $1`, adults)
	cached, err := recommendations.NewRepo(pool).GetRecentlyAddedItems(t.Context(), 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := scoredIDs(cached); !slices.Equal(got, want[:2]) {
		t.Errorf("global recently added = %v, want %v", got, want[:2])
	}
	filter.AllowedLibraryIDs = nil
	if got := read(2); !slices.Equal(got, want[:2]) {
		t.Fatalf("recently added after removal = %v, want %v", got, want[:2])
	}
}

// insertTestLibrary adds a library and removes it when the test ends.
func insertTestLibrary(t *testing.T, pool *pgxpool.Pool, name string) int {
	t.Helper()
	var id int
	if err := pool.QueryRow(t.Context(), `INSERT INTO media_folders (type, name) VALUES ('movies', $1) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatalf("insert library: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id = $1`, id) })
	return id
}

func TestTasteSeedRechecksCachedTitlesDB(t *testing.T) {
	pool := matchTestPool(t)
	ctx := t.Context()
	prefix := fmt.Sprintf("picker-%d-", time.Now().UnixNano())
	library := insertTestLibrary(t, pool, prefix)
	ids := []string{prefix + "visible", prefix + "restricted", prefix + "unmatched", prefix + "no-poster"}
	if _, err := pool.Exec(ctx, `
		WITH titles AS (
			INSERT INTO media_items (content_id, type, title, status, poster_path, content_rating_age)
			SELECT id, 'movie', id, 'matched', '/poster', 0 FROM unnest($1::text[]) AS id
			RETURNING content_id
		)
		INSERT INTO media_item_libraries (content_id, media_folder_id)
		SELECT content_id, $2 FROM titles`, ids, library); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM media_items WHERE content_id = ANY($1)", ids)
	})
	h := NewRecommendationsHandler(nil, nil, nil, nil, recommendations.NewRepo(pool), true)
	h.Fetcher = sections.NewFetcher(pool)
	filter := catalog.AccessFilter{AllowedLibraryIDs: []int{library}, MaturityLimits: access.MaturityLimits{MaxContentRating: "PG"}}
	if cards, _, err := h.TasteSeedItems(ctx, 7, "viewer", filter, 4, 0); err != nil || len(cards) != 4 {
		t.Fatalf("initial page has %d cards, %v", len(cards), err)
	}

	// A metadata refresh can change eligibility while the ranking is cached.
	if _, err := pool.Exec(ctx, `
		UPDATE media_items SET
			content_rating_age = CASE WHEN content_id = $1 THEN 18 ELSE 0 END,
			status = CASE WHEN content_id = $2 THEN 'unmatched' ELSE 'matched' END,
			poster_path = CASE WHEN content_id = $3 THEN '' ELSE '/poster' END
		WHERE content_id = ANY($4)`, ids[1], ids[2], ids[3], ids); err != nil {
		t.Fatal(err)
	}
	cards, candidates, err := h.TasteSeedItems(ctx, 7, "viewer", filter, 4, 0)
	if err != nil || len(cards) != 1 || cards[0].ContentID != ids[0] || candidates != 4 {
		t.Fatalf("got %d cards and %d candidates, %v, want only the visible card and a cursor past all four", len(cards), candidates, err)
	}
}

func TestAnchoredRecommendationsHonorTheViewerScope(t *testing.T) {
	filter := catalog.AccessFilter{UserID: 7, ProfileID: "profile-1", AllowedLibraryIDs: []int{4}}
	engine := &fakeRecsEngine{items: scored("a", "b")}
	h := NewRecommendationsHandler(engine, nil, nil, nil, nil, true)
	h.accessibleIDs = fakeAccessibleIDs{hidden: map[string]struct{}{"hidden-anchor": {}}}
	h.Fetcher = stubDiscoverFetcher{}

	similar, err := h.SimilarCards(t.Context(), 7, "profile-1", "hidden-anchor", 10, filter)
	if err != nil || len(similar) != 0 {
		t.Fatalf("similar = %v, %v; want none", similar, err)
	}
	because, err := h.BecauseWatchedCards(t.Context(), 7, "profile-1", "hidden-anchor", 10, filter)
	if err != nil || len(because) != 0 {
		t.Fatalf("because watched = %v, %v; want none", because, err)
	}
	if engine.similarCalls != 0 || engine.becauseCalls != 0 {
		t.Fatalf("engine ran %d similar and %d because-watched reads for a hidden anchor", engine.similarCalls, engine.becauseCalls)
	}

	if _, err := h.BecauseWatched(t.Context(), 7, "profile-1", "anchor", 10, filter); err != nil {
		t.Fatal(err)
	}
	if got := engine.becauseWith; !slices.Equal(got.AllowedLibraryIDs, []int{4}) || got.UserID != 7 || got.ProfileID != "profile-1" {
		t.Fatalf("engine filter = %+v, want the viewer's scope", got)
	}
}

type stubDiscoverFetcher struct {
	items, episodes []*models.MediaItem
}

func (s stubDiscoverFetcher) FetchItemsByContentIDs(
	context.Context,
	[]string,
	catalog.AccessFilter,
) ([]*models.MediaItem, error) {
	return s.items, nil
}

func (s stubDiscoverFetcher) FetchPresentEpisodesByContentIDs(
	_ context.Context,
	ids []string,
	_ catalog.AccessFilter,
) ([]*models.MediaItem, map[string]sections.SectionItemMeta, error) {
	var episodes []*models.MediaItem
	for _, episode := range s.episodes {
		if slices.Contains(ids, episode.ContentID) {
			episodes = append(episodes, episode)
		}
	}
	return episodes, map[string]sections.SectionItemMeta{}, nil
}

func (s stubDiscoverFetcher) ListOverlaySummaries(
	context.Context,
	[]string,
	catalog.AccessFilter,
) (map[string]*models.OverlaySummary, error) {
	return map[string]*models.OverlaySummary{}, nil
}
