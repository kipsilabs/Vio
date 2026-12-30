package catalog

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/access"
)

// boxSetFixture is a movie library with box sets on: a collection with three
// movies the viewer sees (Zulu Kappa One, Alpha Kappa Two, Mike Three in
// collection order), one more hidden by the viewer's rating limit and one
// whose lookup is stale, a collection with one local movie, and a standalone
// movie.
type boxSetFixture struct {
	pool      *pgxpool.Pool
	repo      *BoxSetRepository
	prefix    string
	lib       int
	franchise int64
	single    int64
	viewer    AccessFilter
}

func (f boxSetFixture) id(name string) string { return f.prefix + "-" + name }

func (f boxSetFixture) def(sort QuerySort) QueryDefinition {
	return QueryDefinition{MediaScope: playableTypeMovie, LibraryIDs: []int{f.lib}, Sort: sort}
}

// seedBoxSets seeds the fixture. Set SILO_TEST_DATABASE_URL to a migrated
// disposable database; every inserted row is removed on completion.
func seedBoxSets(t *testing.T) boxSetFixture {
	t.Helper()
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().UnixNano()
	f := boxSetFixture{pool: pool, repo: NewBoxSetRepository(pool), prefix: fmt.Sprintf("tmdb-franchise-%d", stamp)}
	f.franchise = stamp%1_000_000_000 + 1_000_000_000
	f.single = f.franchise + 1
	if err := pool.QueryRow(ctx, `INSERT INTO media_folders(type,name,enabled,box_sets_enabled) VALUES('movies',$1,true,true) RETURNING id`, f.prefix).Scan(&f.lib); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM media_items WHERE content_id LIKE $1`, f.prefix+"%")
		_, _ = pool.Exec(context.Background(), `DELETE FROM tmdb_movie_collections WHERE tmdb_collection_id = ANY($1)`, []int64{f.franchise, f.single})
		_, _ = pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id=$1`, f.lib)
	})
	// Titles sort against collection order, so an order assertion cannot pass
	// by accident: the collection lists 101, 102, 103, 104, 105.
	movies := []struct {
		id, title, rating string
		year              int
		tmdb, checked     int64
		collection        int64
	}{
		{"second", "Alpha Kappa Two", "PG", 2003, 102, 102, f.franchise},
		{"first", "Zulu Kappa One", "PG", 2001, 101, 101, f.franchise},
		{"third", "Mike Three", "PG", 2005, 103, 103, f.franchise},
		{"hidden", "Bravo Three Four", "R", 2007, 104, 104, f.franchise},
		{"stale", "Charlie Stale", "PG", 2009, 105, 999, f.franchise},
		{"lonely", "Lonely Kappa Sequel", "PG", 2010, 201, 201, f.single},
		{"solo", "Standalone", "PG", 2012, 301, 301, 0},
	}
	for _, m := range movies {
		exec(`INSERT INTO media_items(content_id,type,title,status,genres,content_rating,content_rating_age,tmdb_id,year,created_at) VALUES($1,'movie',$2,'matched','{}',$3,$4,$5,$6,'2025-01-01'::timestamptz)`,
			f.id(m.id), m.title, m.rating, map[string]int{"PG": 8, "R": 17}[m.rating], strconv.FormatInt(m.tmdb, 10), m.year)
		exec(`INSERT INTO media_item_libraries(content_id,media_folder_id) VALUES($1,$2)`, f.id(m.id), f.lib)
		var collection *int64
		if m.collection != 0 {
			collection = new(m.collection)
		}
		exec(`INSERT INTO media_item_tmdb_collections(content_id,checked_tmdb_id,tmdb_collection_id) VALUES($1,$2,$3)`, f.id(m.id), m.checked, collection)
	}
	for _, c := range []TMDBMovieCollection{
		{ID: f.franchise, Name: f.prefix + " Saga Collection", MemberTMDBIDs: []int64{101, 102, 103, 104, 105}, Language: "en"},
		{ID: f.single, Name: f.prefix + " Lonely Collection", MemberTMDBIDs: []int64{200, 201}, Language: "en"},
	} {
		if err := f.repo.UpsertCollection(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	f.viewer = AccessFilter{AllowedLibraryIDs: []int{f.lib}, MaturityLimits: access.MaturityLimits{MaxContentRating: "PG"}}
	return f
}

func TestBoxSetGroupsDB(t *testing.T) {
	f := seedBoxSets(t)
	executor := &QueryExecutor{Pool: f.pool}
	groups, err := executor.boxSetGroups(t.Context(), f.def(QuerySort{}), f.viewer, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].CollectionID != f.franchise {
		t.Fatalf("groups = %+v, want only the franchise", groups)
	}
	if want := []string{f.id("first"), f.id("second"), f.id("third")}; !slices.Equal(groups[0].MemberContentIDs, want) {
		t.Fatalf("members = %v, want visible current members in collection order %v", groups[0].MemberContentIDs, want)
	}
	if groups[0].FirstYear != 2001 || groups[0].LastYear != 2005 {
		t.Fatalf("years = %d-%d, want 2001-2005", groups[0].FirstYear, groups[0].LastYear)
	}
	groups, err = executor.boxSetGroups(t.Context(), f.def(QuerySort{}), f.viewer, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 0 {
		t.Fatalf("groups = %+v, want none above the visible member count", groups)
	}
}

func TestBoxSetSearchAndSyncDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	executor := &QueryExecutor{Pool: f.pool}
	search := func(query string, libraryIDs []int, viewer AccessFilter, limit, offset int) []int64 {
		t.Helper()
		ids, err := executor.searchBoxSetCollections(ctx, query, libraryIDs, viewer, limit, offset)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if byName := search(f.prefix+" saga", []int{f.lib}, f.viewer, 10, 0); !slices.Equal(byName, []int64{f.franchise}) {
		t.Fatalf("name search = %v, want [%d]", byName, f.franchise)
	}
	// The name is found as it is shown ("Saga Box Set") and as TMDB names it
	// ("Saga Collection"), but the suffix words alone match no name.
	for _, query := range []string{f.prefix + " saga box set", f.prefix + " saga collection"} {
		if got := search(query, []int{f.lib}, f.viewer, 10, 0); !slices.Equal(got, []int64{f.franchise}) {
			t.Fatalf("search %q = %v, want [%d]", query, got, f.franchise)
		}
	}
	for _, query := range []string{"box", "set", "box set", "collection"} {
		if got := search(query, []int{f.lib}, f.viewer, 10, 0); slices.Contains(got, f.franchise) {
			t.Fatalf("search %q = %v, want no franchise", query, got)
		}
	}
	if next := search(f.prefix+" saga", []int{f.lib}, f.viewer, 10, 1); len(next) != 0 {
		t.Fatalf("second page = %v, want empty", next)
	}
	// A library without the collection's movies finds nothing, so matches
	// elsewhere cannot use up a library's candidates.
	everywhere := AccessFilter{}
	if other := search(f.prefix+" saga", []int{f.lib + 1_000_000}, everywhere, 10, 0); len(other) != 0 {
		t.Fatalf("search in another library = %v, want empty", other)
	}
	// "kappa" is in two of the franchise's titles but one of the single
	// collection's, and in neither name.
	if byTitle := search("kappa", []int{f.lib}, f.viewer, 50, 0); !slices.Contains(byTitle, f.franchise) || slices.Contains(byTitle, f.single) {
		t.Fatalf("title search = %v, want the franchise and not the single", byTitle)
	}
	// Titles in another library do not make a match.
	if elsewhere := search("kappa", []int{f.lib + 1_000_000}, everywhere, 50, 0); slices.Contains(elsewhere, f.franchise) {
		t.Fatalf("title search in another library = %v, want no franchise", elsewhere)
	}
	// Only titles the viewer can see count: "bravo" is in a visible title and
	// in the R-rated one, so the PG viewer must not learn the hidden title
	// matches through the box set.
	if _, err := f.pool.Exec(ctx, `UPDATE media_items SET title = 'Mike Bravo Three' WHERE content_id = $1`, f.id("third")); err != nil {
		t.Fatal(err)
	}
	if all := search("bravo", []int{f.lib}, everywhere, 50, 0); !slices.Contains(all, f.franchise) {
		t.Fatalf("unrestricted title search = %v, want the franchise", all)
	}
	if restricted := search("bravo", []int{f.lib}, f.viewer, 50, 0); slices.Contains(restricted, f.franchise) {
		t.Fatalf("PG title search = %v, want no franchise from a hidden title", restricted)
	}
	// The single's name ranks first: it opens with the query word, or has a
	// word after a hyphen that does, while the franchise's shorter name only
	// contains it.
	for _, tc := range []struct{ query, franchise, single string }{
		{"harry", "Dirty Harry Collection", "Harry Potter Collection"},
		{"man", "Human Collection", "Ant-Man Collection"},
	} {
		for id, name := range map[int64]string{f.franchise: tc.franchise, f.single: tc.single} {
			if _, err := f.pool.Exec(ctx, `UPDATE tmdb_movie_collections SET name = $2 WHERE tmdb_collection_id = $1`, id, name); err != nil {
				t.Fatal(err)
			}
		}
		if ranked := search(tc.query, []int{f.lib}, f.viewer, 10, 0); !slices.Equal(ranked, []int64{f.single, f.franchise}) {
			t.Fatalf("search %q = %v, want %q %d before %q %d", tc.query, ranked, tc.single, f.single, tc.franchise, f.franchise)
		}
	}

	// A collection no movie belongs to any more is deleted; one with movies
	// is kept.
	if _, err := f.pool.Exec(ctx, `DELETE FROM media_item_tmdb_collections WHERE content_id = $1`, f.id("lonely")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.DeleteUnusedCollections(ctx); err != nil {
		t.Fatal(err)
	}
	if kept, err := f.repo.Collections(ctx, []int64{f.franchise, f.single}); err != nil || len(kept) != 1 || kept[f.franchise].ID != f.franchise {
		t.Fatalf("collections after deleting unused = %v, %v; want only the franchise", kept, err)
	}

	if _, err := f.pool.Exec(ctx, `DELETE FROM media_item_tmdb_collections WHERE content_id = $1`, f.id("solo")); err != nil {
		t.Fatal(err)
	}
	// An ID not in plain form could never be recorded as looked up, so it is
	// never due rather than due on every pass.
	if _, err := f.pool.Exec(ctx, `INSERT INTO media_items(content_id,type,title,status,genres,tmdb_id,created_at) VALUES($1,'movie','Zero Padded','matched','{}','0603',now())`, f.id("padded")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO media_item_libraries(content_id,media_folder_id) VALUES($1,$2)`, f.id("padded"), f.lib); err != nil {
		t.Fatal(err)
	}
	due, err := f.repo.MoviesNeedingCollectionLookup(ctx, time.Now().Add(-time.Hour), 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	var mine []string
	for _, m := range due {
		if strings.HasPrefix(m.ContentID, f.prefix) {
			mine = append(mine, m.ContentID)
		}
	}
	slices.Sort(mine)
	if want := []string{f.id("lonely"), f.id("solo"), f.id("stale")}; !slices.Equal(mine, want) {
		t.Fatalf("due = %v, want the never looked up and the rematched movies %v", mine, want)
	}
	// A movie this run already tried is skipped.
	due, err = f.repo.MoviesNeedingCollectionLookup(ctx, time.Now().Add(-time.Hour), 1000, []string{f.id("solo")})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range due {
		if m.ContentID == f.id("solo") {
			t.Fatalf("due = %v, want the skipped movie left out", due)
		}
	}
}

// TestBoxSetCollectionsOfDisabledLibraryDB checks that a library that turns
// box sets off leaves its lookup rows behind, but they no longer keep its
// collections refreshed or stored.
func TestBoxSetCollectionsOfDisabledLibraryDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	refetch := func() bool {
		t.Helper()
		fetches, err := f.repo.CollectionsNeedingFetch(ctx, time.Now().Add(-time.Hour), 10_000, nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(fetches, func(c CollectionFetch) bool { return c.ID == f.franchise })
	}
	if refetch() {
		t.Fatal("a fresh collection is due for a fetch")
	}
	if _, err := f.pool.Exec(ctx, `UPDATE tmdb_movie_collections SET fetched_at = now() - interval '30 days' WHERE tmdb_collection_id = $1`, f.franchise); err != nil {
		t.Fatal(err)
	}
	if !refetch() {
		t.Fatal("a stale collection of a box set library is not due for a fetch")
	}
	if _, err := f.pool.Exec(ctx, `UPDATE media_folders SET box_sets_enabled = false WHERE id = $1`, f.lib); err != nil {
		t.Fatal(err)
	}
	if refetch() {
		t.Fatal("a collection of a library with box sets off is still due for a fetch")
	}
	if _, err := f.repo.DeleteUnusedCollections(ctx); err != nil {
		t.Fatal(err)
	}
	if kept, err := f.repo.Collections(ctx, []int64{f.franchise}); err != nil || len(kept) != 0 {
		t.Fatalf("collections after box sets turned off = %v, %v; want none", kept, err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE media_folders SET box_sets_enabled = true WHERE id = $1`, f.lib); err != nil {
		t.Fatal(err)
	}
	if !refetch() {
		t.Fatal("a collection of a library that turned box sets back on is not fetched anew")
	}
}

// TestBoxSetCollectionLanguageDB checks that a collection is fetched in the
// metadata language of its box set library, and fetched again once that
// language changes, rather than only when the stored copy goes stale.
func TestBoxSetCollectionLanguageDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	due := func() (string, bool) {
		t.Helper()
		fetches, err := f.repo.CollectionsNeedingFetch(ctx, time.Now().Add(-time.Hour), 10_000, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range fetches {
			if c.ID == f.franchise {
				return c.Language, true
			}
		}
		return "", false
	}
	store := func(language string) {
		t.Helper()
		if err := f.repo.UpsertCollection(ctx, TMDBMovieCollection{ID: f.franchise, Name: "Saga", Language: language}); err != nil {
			t.Fatal(err)
		}
	}

	store("en")
	if language, ok := due(); ok {
		t.Fatalf("a fresh collection in its library's language is due for a fetch in %q", language)
	}
	exec(`UPDATE media_folders SET metadata_language = 'de' WHERE id = $1`, f.lib)
	if language, ok := due(); !ok || language != "de" {
		t.Fatalf("after the library switched to de, due = %q, %v; want a fetch in de", language, ok)
	}
	store("de")
	if language, ok := due(); ok {
		t.Fatalf("a collection stored in de is still due for a fetch in %q", language)
	}
	if stored, err := f.repo.Collections(ctx, []int64{f.franchise}); err != nil || stored[f.franchise].Language != "de" {
		t.Fatalf("stored collection = %+v, %v; want language de", stored[f.franchise], err)
	}

	// Another library ahead of it in the library order holds the
	// collection's movies: its language wins once it holds enough of them to
	// show the box set, and every run asks for the same.
	var first int
	if err := f.pool.QueryRow(ctx, `INSERT INTO media_folders(type,name,enabled,box_sets_enabled,metadata_language,sort_order) VALUES('movies',$1,true,true,'fr',-1) RETURNING id`, f.prefix+"-fr").Scan(&first); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id=$1`, first) })
	exec(`INSERT INTO media_item_libraries(content_id,media_folder_id) VALUES($1,$2)`, f.id("first"), first)
	if language, ok := due(); ok {
		t.Fatalf("a French library below its box set minimum made the collection due in %q", language)
	}
	exec(`INSERT INTO media_item_libraries(content_id,media_folder_id) VALUES($1,$2)`, f.id("second"), first)
	if language, ok := due(); !ok || language != "fr" {
		t.Fatalf("with a French library first, due = %q, %v; want a fetch in fr", language, ok)
	}
	// A collection TMDB no longer serves is not asked for again in the same
	// language on every run.
	if err := f.repo.TouchCollection(ctx, f.franchise, "fr"); err != nil {
		t.Fatal(err)
	}
	if language, ok := due(); ok {
		t.Fatalf("a touched collection is still due for a fetch in %q", language)
	}
}

func TestBoxSetCollectionArtworkDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	const source, replaced = "https://image.tmdb.org/t/p/original/a.jpg", "https://image.tmdb.org/t/p/original/b.jpg"
	cachedKey := "tmdb/collections/" + strconv.FormatInt(f.franchise, 10) + "/poster/original.rev1.webp"
	upsert := func(poster string) {
		t.Helper()
		if err := f.repo.UpsertCollection(ctx, TMDBMovieCollection{ID: f.franchise, Name: "Saga", PosterSourcePath: poster}); err != nil {
			t.Fatal(err)
		}
	}
	posterOf := func() (string, string) {
		t.Helper()
		c, err := f.repo.Collections(ctx, []int64{f.franchise})
		if err != nil {
			t.Fatal(err)
		}
		return c[f.franchise].PosterPath, c[f.franchise].PosterThumbhash
	}
	isDue := func() bool {
		t.Helper()
		due, err := f.repo.CollectionArtworkNeedingCache(ctx, 10_000, nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(due, func(d CollectionArtworkDue) bool {
			return d.CollectionID == f.franchise && d.Slot == BoxSetPosterSlot && d.SourcePath == source
		})
	}

	upsert(source)
	if path, _ := posterOf(); path != source || !isDue() {
		t.Fatalf("a new poster is served from TMDB and due for caching; path = %q", path)
	}
	if err := f.repo.SetCollectionArtwork(ctx, f.franchise, BoxSetPosterSlot, source, cachedKey, "hash"); err != nil {
		t.Fatal(err)
	}
	upsert(source)
	if path, hash := posterOf(); path != cachedKey || hash != "hash" || isDue() {
		t.Fatalf("a refetch with the same poster keeps the cached copy; path = %q hash = %q", path, hash)
	}
	upsert(replaced)
	if path, hash := posterOf(); path != replaced || hash != "" {
		t.Fatalf("a new poster replaces the cached copy until it is cached; path = %q hash = %q", path, hash)
	}
	// A cache of the old source finishing late must not overwrite the new one.
	if err := f.repo.SetCollectionArtwork(ctx, f.franchise, BoxSetPosterSlot, source, cachedKey, "hash"); err != nil {
		t.Fatal(err)
	}
	if path, _ := posterOf(); path != replaced {
		t.Fatalf("stale cache result applied: path = %q", path)
	}
	var queued bool
	if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM artwork_revision_gc_candidates WHERE original_path = $1)`, cachedKey).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if !queued {
		t.Fatal("the displaced cached poster was not queued for collection")
	}
	_, _ = f.pool.Exec(context.Background(), `DELETE FROM artwork_revision_gc_candidates WHERE original_path = $1`, cachedKey)
}

// TestMovieBoxSetDB checks which box set a movie's page shows: the box set
// the viewer sees in a library with box sets on, and none for a movie the
// viewer cannot see, a stale lookup, a collection below the minimum, a
// standalone movie, or a library with box sets off.
func TestMovieBoxSetDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	executor := &QueryExecutor{Pool: f.pool}
	lookup := func(name string, libraryID int) (MovieBoxSet, bool) {
		t.Helper()
		got, ok, err := executor.movieBoxSet(ctx, f.id(name), libraryID, f.viewer)
		if err != nil {
			t.Fatal(err)
		}
		return got, ok
	}
	got, ok := lookup("second", 0)
	if !ok || got.LibraryID != f.lib || got.CollectionID != f.franchise {
		t.Fatalf("box set of a member = %+v, %v; want the franchise in library %d", got, ok, f.lib)
	}
	if want := []string{f.id("first"), f.id("second"), f.id("third")}; !slices.Equal(got.MemberContentIDs, want) {
		t.Fatalf("members = %v, want visible current members in collection order %v", got.MemberContentIDs, want)
	}
	if _, ok := lookup("second", f.lib); !ok {
		t.Fatal("no box set when the movie's own library is named")
	}
	if _, ok := lookup("second", f.lib+1_000_000); ok {
		t.Fatal("a box set from a library that does not hold the movie")
	}
	for _, name := range []string{"hidden", "stale", "lonely", "solo"} {
		if got, ok := lookup(name, 0); ok {
			t.Fatalf("box set of %s = %+v, want none", name, got)
		}
	}
	if _, err := f.pool.Exec(ctx, `UPDATE media_folders SET box_sets_enabled = false WHERE id = $1`, f.lib); err != nil {
		t.Fatal(err)
	}
	if got, ok := lookup("second", 0); ok {
		t.Fatalf("box set with box sets off = %+v, want none", got)
	}
}

// TestBoxSetSearchDB checks a search that first narrows to matching
// collections: it finds a box set by its name or by two of its titles, and a
// title the viewer cannot see counts for neither.
func TestBoxSetSearchDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	minTitles := boxSetSearchMinTitles
	boxSetSearchMinTitles = 0
	t.Cleanup(func() { boxSetSearchMinTitles = minTitles })
	// A search narrows only when under a tenth of the collections match.
	if _, err := f.pool.Exec(ctx, `INSERT INTO tmdb_movie_collections (tmdb_collection_id, name) SELECT $1::bigint + n, 'Filler ' || n FROM generate_series(1, 40) n`, f.single); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM tmdb_movie_collections WHERE tmdb_collection_id > $1 AND tmdb_collection_id <= $1::bigint + 40`, f.single)
	})
	executor := &QueryExecutor{Pool: f.pool}
	kappa := []string{"%kappa%"}
	if ids, narrow, err := boxSetSearchMatches(ctx, executor.Pool, kappa, kappa, []string{}); err != nil || !narrow || !slices.Contains(ids, f.franchise) {
		t.Fatalf("matches = %v, narrow = %v, %v; want the franchise, narrowed", ids, narrow, err)
	}
	everything := AccessFilter{AllowedLibraryIDs: []int{f.lib}}
	for _, tc := range []struct {
		name, query string
		viewer      AccessFilter
		want        []int64
	}{
		{"name with a suffix word", f.prefix + " saga box set", f.viewer, []int64{f.franchise}},
		{"names of two sets, shorter first", f.prefix, f.viewer, []int64{f.franchise, f.single}},
		{"two visible titles", "kappa", f.viewer, []int64{f.franchise}},
		{"one of two matching titles hidden", "three", f.viewer, nil},
		{"both titles visible", "three", everything, []int64{f.franchise}},
	} {
		got, err := executor.searchBoxSetCollections(ctx, tc.query, []int{f.lib}, tc.viewer, 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: search = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// boxSetQueryTrace keeps the last query a search read box sets with.
type boxSetQueryTrace struct{ pgx.TraceQueryStartData }

func (c *boxSetQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "tmdb_collection_id") {
		c.TraceQueryStartData = data
	}
	return ctx
}

func (*boxSetQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestBoxSetShortSearchDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	minTitles := boxSetSearchMinTitles
	boxSetSearchMinTitles = 0
	t.Cleanup(func() { boxSetSearchMinTitles = minTitles })
	capture := new(boxSetQueryTrace)
	e := &QueryExecutor{Pool: searchOptimizationPool(t, capture)}
	search := func(query string, limit, offset int, want ...int64) {
		t.Helper()
		got, err := e.searchBoxSetCollections(ctx, query, []int{f.lib}, AccessFilter{}, limit, offset)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("search %q limit %d offset %d = %v (%v), want %v", query, limit, offset, got, err, want)
		}
	}
	// Put 512 larger sets ahead of the franchise in the title-only order.
	// One matching movie per set is insufficient. The two-card page must
	// keep looking past the initial batch to find both matches.
	if _, err := f.pool.Exec(ctx, `UPDATE tmdb_movie_collections SET name = 'Kappa Collection' WHERE tmdb_collection_id = $1`, f.single); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO tmdb_movie_collections (tmdb_collection_id, name)
		SELECT $1::bigint + n, 'Other ' || n FROM generate_series(1, 512) n`, f.single); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM tmdb_movie_collections WHERE tmdb_collection_id > $1 AND tmdb_collection_id <= $1::bigint + 512`, f.single)
	})
	if _, err := f.pool.Exec(ctx, `WITH movies AS (
			INSERT INTO media_items(content_id, type, title, tmdb_id)
			SELECT $1::text || '-extra-' || n, 'movie', CASE WHEN n % 6 = 0 THEN 'Kappa' ELSE 'Other' END, (9000 + n)::text
			FROM generate_series(0, 3071) n RETURNING content_id, tmdb_id::bigint AS id
		), membership AS (
			INSERT INTO media_item_libraries(content_id, media_folder_id) SELECT content_id, $2 FROM movies
		)
		INSERT INTO media_item_tmdb_collections(content_id, checked_tmdb_id, tmdb_collection_id)
		SELECT content_id, id, $3::bigint + 1 + (id - 9000) / 6 FROM movies`, f.prefix, f.lib, f.single); err != nil {
		t.Fatal(err)
	}
	// Without statistics the planner can estimate one membership for the
	// seeded library and read all of them to check even a single candidate.
	if _, err := f.pool.Exec(ctx, "ANALYZE media_items, media_item_libraries, media_item_tmdb_collections, tmdb_movie_collections"); err != nil {
		t.Fatal(err)
	}
	search("ka", 2, 0, f.single, f.franchise)
	search("ka", 1, 1, f.franchise)
	// Three sets share a name. The first two store six links but show one
	// movie each. The third stores five and shows all of them, so it wins
	// although a page of one checks only the first two.
	if _, err := f.pool.Exec(ctx, `UPDATE tmdb_movie_collections SET name = 'Zyla Collection' WHERE tmdb_collection_id BETWEEN $1::bigint + 1 AND $1::bigint + 3`, f.single); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE media_item_tmdb_collections SET checked_tmdb_id = 998
		WHERE tmdb_collection_id BETWEEN $1::bigint + 1 AND $1::bigint + 2 AND checked_tmdb_id % 6 <> 0`, f.single); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE media_item_tmdb_collections SET tmdb_collection_id = NULL
		WHERE tmdb_collection_id = $1::bigint + 3 AND checked_tmdb_id % 6 = 0`, f.single); err != nil {
		t.Fatal(err)
	}
	search("zy", 1, 0, f.single+3)
	// The larger set by stored links now has the same name but only
	// two current members. It must lose to the one with three.
	if _, err := f.pool.Exec(ctx, `UPDATE tmdb_movie_collections SET name = 'Kappa Collection' WHERE tmdb_collection_id = $1`, f.franchise); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE media_item_tmdb_collections SET tmdb_collection_id = $1 WHERE content_id = ANY($2)`, f.single, []string{f.id("third"), f.id("solo")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE media_item_tmdb_collections SET checked_tmdb_id = 998 WHERE content_id = $1`, f.id("hidden")); err != nil {
		t.Fatal(err)
	}
	search("ka", 1, 0, f.single)
	// The two name matches settle the page, so the other seeded movies
	// need no membership checks, even when the first lookup is stale.
	if n := membershipsRead(t, f.pool, capture); n >= 192 {
		t.Errorf("first short search match read %g memberships for two name matches", n)
	}
	// Too many sets match this one to list them all first.
	search("ot", 1, 0, f.single+4)
	if n := membershipsRead(t, f.pool, capture); n >= 192 {
		t.Errorf("first page of a broad search read %g memberships", n)
	}
	// Three matches cannot fill a page, and the search must not rank every
	// box set to find that out.
	search("zy", 50, 0, f.single+3, f.single+1, f.single+2)
	if n := membershipsRead(t, f.pool, capture); n >= 192 {
		t.Errorf("short search with three matches read %g memberships", n)
	}
}

// membershipsRead runs the traced query again and counts the library
// memberships it reads.
func membershipsRead(t *testing.T, pool *pgxpool.Pool, query *boxSetQueryTrace) (memberships float64) {
	t.Helper()
	type plan struct {
		Relation string  `json:"Relation Name"`
		Loops    int     `json:"Actual Loops"`
		Rows     float64 `json:"Actual Rows"`
		Plans    []plan  `json:"Plans"`
	}
	var result []struct{ Plan plan }
	if err := pool.QueryRow(t.Context(), "EXPLAIN (ANALYZE, TIMING OFF, FORMAT JSON) "+query.SQL, query.Args...).Scan(&result); err != nil {
		t.Fatal(err)
	}
	var check func(plan)
	check = func(p plan) {
		if p.Relation == "media_item_libraries" {
			memberships += p.Rows * float64(p.Loops)
		}
		for _, child := range p.Plans {
			check(child)
		}
	}
	check(result[0].Plan)
	return memberships
}

// afterMatchTracer calls change between a box set search's two reads.
type afterMatchTracer struct {
	matched, changed bool
	change           func()
}

func (t *afterMatchTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if t.matched && !t.changed {
		t.changed = true
		t.change()
	}
	if strings.Contains(data.SQL, "SELECT found.id") {
		t.matched = true
	}
	return ctx
}

func (*afterMatchTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Two collections swap names while a search runs. One of them has the searched
// name at any moment, so the search must never come back empty.
func TestBoxSetSearchReadsOneSnapshotDB(t *testing.T) {
	f := seedBoxSets(t)
	ctx := t.Context()
	minTitles := boxSetSearchMinTitles
	boxSetSearchMinTitles = 0
	t.Cleanup(func() { boxSetSearchMinTitles = minTitles })
	if _, err := f.pool.Exec(ctx, `INSERT INTO tmdb_movie_collections (tmdb_collection_id, name) SELECT $1::bigint + n, 'Filler ' || n FROM generate_series(1, 40) n`, f.single); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM tmdb_movie_collections WHERE tmdb_collection_id > $1 AND tmdb_collection_id <= $1::bigint + 40`, f.single)
	})
	tracer := &afterMatchTracer{change: func() {
		if _, err := f.pool.Exec(ctx, `UPDATE tmdb_movie_collections c SET name = other.name FROM tmdb_movie_collections other
			WHERE (c.tmdb_collection_id, other.tmdb_collection_id) IN (($1, $2), ($2, $1))`, f.franchise, f.single); err != nil {
			t.Error(err)
		}
	}}
	config := f.pool.Config()
	config.ConnConfig.Tracer = tracer
	racing, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(racing.Close)
	got, err := (&QueryExecutor{Pool: racing}).searchBoxSetCollections(ctx, f.prefix+" saga", []int{f.lib}, f.viewer, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !tracer.changed || !slices.Equal(got, []int64{f.franchise}) {
		t.Fatalf("search = %v (names swapped: %v), want the set that had the name when it started", got, tracer.changed)
	}
}
