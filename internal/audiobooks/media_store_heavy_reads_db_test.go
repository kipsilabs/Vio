package audiobooks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// TestABSCollapsedPagesAndNarrowLookupsDB covers the collapsed library page,
// built and paged in SQL: a series is one entry, standing at its first book in
// the requested order and listing every matching book, and the total counts
// entries. It also covers the single-column cover and author photo lookups,
// and the author view refresh running once per interval.
func TestABSCollapsedPagesAndNarrowLookupsDB(t *testing.T) {
	f := seedABSItemsFixture(t)
	ctx := t.Context()
	store, folderID := f.store, int64(f.folderID)
	all := catalog.AccessFilter{}

	type entry struct {
		id      string
		members []string
	}
	collapsed := func(limit, offset int, q abs.ItemsQuery) ([]entry, int) {
		t.Helper()
		got, total, err := store.ListAudiobooksCollapsed(ctx, folderID, limit, offset, all, q)
		if err != nil {
			t.Fatalf("ListAudiobooksCollapsed: %v", err)
		}
		out := make([]entry, len(got))
		for i, e := range got {
			out[i] = entry{e.Item.ContentID, e.SeriesBookIDs}
		}
		return out, total
	}
	equal := func(a, b []entry) bool {
		return slices.EqualFunc(a, b, func(x, y entry) bool { return x.id == y.id && slices.Equal(x.members, y.members) })
	}
	series := []string{f.bravo, f.alpha} // series order
	if got, total := collapsed(0, 0, abs.ItemsQuery{}); total != 3 || !equal(got, []entry{{f.alpha, series}, {f.charlie, nil}, {f.delta, nil}}) {
		t.Errorf("collapsed by title = %v (total %d), want the series at alpha, then charlie and delta", got, total)
	}
	if got, total := collapsed(2, 1, abs.ItemsQuery{Sort: absSortTitle, Desc: true}); total != 3 || !equal(got, []entry{{f.charlie, nil}, {f.bravo, series}}) {
		t.Errorf("second collapsed page by title desc = %v (total %d), want charlie then the series at bravo", got, total)
	}
	genre := abs.ItemsQuery{Filter: abs.Filter{Kind: abs.FilterGenres, Value: "Fantasy"}}
	if got, total := collapsed(0, 0, genre); total != 2 || !equal(got, []entry{{f.alpha, []string{f.alpha}}, {f.charlie, nil}}) {
		t.Errorf("collapsed Fantasy = %v (total %d), want the series with only its Fantasy book", got, total)
	}

	if _, err := f.store.Pool.Exec(ctx, `UPDATE media_items SET poster_path = 'covers/alpha.webp' WHERE content_id = $1`, f.alpha); err != nil {
		t.Fatal(err)
	}
	if poster, err := store.AudiobookPosterPath(ctx, f.alpha); err != nil || poster != "covers/alpha.webp" {
		t.Errorf("poster = %q (err %v), want the stored path", poster, err)
	}
	if _, err := store.AudiobookPosterPath(ctx, "no-such-book"); !errors.Is(err, abs.ErrNotFound) {
		t.Errorf("poster of a missing book: err = %v, want ErrNotFound", err)
	}
	if _, err := f.store.Pool.Exec(ctx, `UPDATE people SET photo_path = 'people/author.webp' WHERE id = $1`, f.authorID); err != nil {
		t.Fatal(err)
	}
	if photo, err := store.AuthorPhotoPath(ctx, strconv.FormatInt(f.authorID, 10)); err != nil || photo != "people/author.webp" {
		t.Errorf("author photo = %q (err %v), want the stored path", photo, err)
	}
	if _, err := f.store.Pool.Exec(ctx, `UPDATE item_people SET kind = 1 WHERE person_id = $1`, f.authorID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthorPhotoPath(ctx, strconv.FormatInt(f.authorID, 10)); !errors.Is(err, abs.ErrNotFound) {
		t.Errorf("photo of a person who wrote no audiobook: err = %v, want ErrNotFound", err)
	}

	// A refresh within the interval of the last one is skipped.
	if _, err := f.store.Pool.Exec(ctx, `DELETE FROM abs_author_counts_refresh`); err != nil {
		t.Fatal(err)
	}
	refreshedAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := f.store.Pool.QueryRow(context.Background(), `SELECT refreshed_at FROM abs_author_counts_refresh`).Scan(&at); err != nil {
			t.Fatalf("read refresh time: %v", err)
		}
		return at
	}
	if err := store.RefreshAuthorCounts(ctx, time.Hour); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := refreshedAt()
	if err := store.RefreshAuthorCounts(ctx, time.Hour); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if again := refreshedAt(); !again.Equal(first) {
		t.Errorf("refresh within the interval ran again: %v then %v", first, again)
	}
}

// TestABSAuthorCountsRefreshOnOneConnectionPoolDB covers a server whose
// database pool allows one connection (database.max_connections accepts 1):
// the refresh holds that connection for its advisory lock, so its own
// statements must run on it rather than wait for a second.
func TestABSAuthorCountsRefreshOnOneConnectionPoolDB(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// A zero interval always refreshes, so the run reaches every statement.
	if err := (&ABSMediaStore{Pool: pool}).RefreshAuthorCounts(ctx, 0); err != nil {
		t.Fatalf("refresh on a one-connection pool: %v", err)
	}
}

// TestABSAuthorsLeaveOutABookJustAddedToADisabledLibraryDB covers the authors
// list for a profile that disabled a library: once a book in this library
// also joins the disabled one, the very next request must stop counting its
// author, although the precomputed author view still does.
func TestABSAuthorsLeaveOutABookJustAddedToADisabledLibraryDB(t *testing.T) {
	f := seedABSItemsFixture(t)
	ctx := t.Context()
	store := f.store
	var hidden int
	if err := store.Pool.QueryRow(ctx, `INSERT INTO media_folders (type, name, enabled) VALUES ('audiobooks', $1, true) RETURNING id`, f.delta+"-hidden").Scan(&hidden); err != nil {
		t.Fatalf("seed disabled library: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.Pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id = $1`, hidden)
	})
	if err := store.RefreshAuthorCounts(ctx, 0); err != nil {
		t.Fatalf("refresh author view: %v", err)
	}
	access := catalog.AccessFilter{DisabledLibraryIDs: []int{hidden}}
	author := strconv.FormatInt(f.authorID, 10)
	listed := func() bool {
		t.Helper()
		authors, _, err := store.ListLibraryAuthors(ctx, int64(f.folderID), 0, 0, "name", false, access)
		if err != nil {
			t.Fatalf("ListLibraryAuthors: %v", err)
		}
		return slices.ContainsFunc(authors, func(a abs.AuthorSummary) bool { return a.ID == author })
	}
	if !listed() {
		t.Fatal("author missing before the book joined the disabled library")
	}
	if _, err := store.Pool.Exec(ctx, `INSERT INTO media_item_libraries (content_id, media_folder_id) VALUES ($1, $2)`, f.delta, hidden); err != nil {
		t.Fatalf("add book to disabled library: %v", err)
	}
	if listed() {
		t.Error("author of a book in a disabled library still listed on the next request")
	}
}

// TestABSLibraryNarratorsDB covers the narrator list: each narrator with the
// number of books they read, in name order, bounded by the requested limit and
// scoped to the caller's libraries.
func TestABSLibraryNarratorsDB(t *testing.T) {
	f := seedABSItemsFixture(t)
	ctx := t.Context()
	store := f.store

	rows, err := store.ListLibraryNarrators(ctx, int64(f.folderID), 0, catalog.AccessFilter{})
	if err != nil {
		t.Fatalf("ListLibraryNarrators: %v", err)
	}
	if len(rows) != 1 || rows[0].NumBooks != 2 || rows[0].Name != fmt.Sprintf("Ottoline Quill %d", f.suffix) {
		t.Fatalf("narrators = %+v", rows)
	}

	limited, err := store.ListLibraryNarrators(ctx, int64(f.folderID), 1, catalog.AccessFilter{})
	if err != nil || len(limited) != 1 {
		t.Fatalf("limited narrators = %+v err = %v", limited, err)
	}

	var hidden int
	if err := store.Pool.QueryRow(ctx, `INSERT INTO media_folders (type, name, enabled) VALUES ('audiobooks', $1, true) RETURNING id`, f.delta+"-hidden").Scan(&hidden); err != nil {
		t.Fatalf("seed hidden library: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.Pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id = $1`, hidden)
	})
	if _, err := store.Pool.Exec(ctx, `INSERT INTO media_item_libraries (content_id, media_folder_id) VALUES ($1, $2)`, f.alpha, hidden); err != nil {
		t.Fatalf("add book to hidden library: %v", err)
	}
	scoped, err := store.ListLibraryNarrators(ctx, int64(f.folderID), 0, catalog.AccessFilter{DisabledLibraryIDs: []int{hidden}})
	if err != nil {
		t.Fatalf("ListLibraryNarrators with disabled library: %v", err)
	}
	// Bravo still carries the narrator; the hidden library's alpha must not
	// count towards their books.
	if len(scoped) != 1 || scoped[0].NumBooks != 1 {
		t.Errorf("narrators with a disabled library = %+v", scoped)
	}
}

// TestABSAuthorsEnforceAdvisoryAgeLimitDB covers the authors list when the
// unfiltered abs_audiobook_author_counts materialized view is populated: an
// advisory-age limit (especially RequireAdvisoryAge, which hides unadvised
// books) and library restrictions must bypass the view and report only authors
// and book counts for books the profile can see.
func TestABSAuthorsEnforceAdvisoryAgeLimitDB(t *testing.T) {
	f := seedABSItemsFixture(t)
	ctx := t.Context()
	store := f.store
	author2ID := f.authorID + 2
	t.Cleanup(func() {
		_, _ = store.Pool.Exec(context.Background(), `DELETE FROM people WHERE id = $1`, author2ID)
	})
	// f.delta stays unadvised (advisory_age IS NULL) under f.authorID;
	// f.alpha (10) and f.bravo (16) sit under author2ID.
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE media_items SET advisory_age = 10 WHERE content_id = $1`, []any{f.alpha}},
		{`UPDATE media_items SET advisory_age = 16 WHERE content_id = $1`, []any{f.bravo}},
		{`INSERT INTO people (id, name) VALUES ($1, $2)`, []any{author2ID, fmt.Sprintf("Advised Author %d", f.suffix)}},
		{`INSERT INTO item_people (id, content_id, person_id, kind) VALUES ($1, $2, $1, $4), ($1::bigint + 1, $3, $1, $4)`,
			[]any{author2ID, f.alpha, f.bravo, models.PersonKindAuthor}},
	} {
		if _, err := store.Pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed advisory authors: %v", err)
		}
	}
	if err := store.RefreshAuthorCounts(ctx, 0); err != nil {
		t.Fatalf("refresh author view: %v", err)
	}

	unadvisedAuthor := strconv.FormatInt(f.authorID, 10)
	advisedAuthor := strconv.FormatInt(author2ID, 10)
	allAuthors := map[string]int{unadvisedAuthor: 1, advisedAuthor: 2}
	strict := catalog.AccessFilter{MaturityLimits: access.MaturityLimits{MaxAdvisoryAge: 12, RequireAdvisoryAge: true}}
	for _, tc := range []struct {
		name   string
		filter catalog.AccessFilter
		want   map[string]int
	}{
		{"unrestricted", catalog.AccessFilter{}, allAuthors},
		{"allowed library", catalog.AccessFilter{AllowedLibraryIDs: []int{f.folderID}}, allAuthors},
		{"require flag without advisory limit", catalog.AccessFilter{MaturityLimits: access.MaturityLimits{RequireAdvisoryAge: true}}, allAuthors},
		{"require advisory age hides unadvised and over-limit", strict, map[string]int{advisedAuthor: 1}},
		{"require advisory age below all books", catalog.AccessFilter{MaturityLimits: access.MaturityLimits{MaxAdvisoryAge: 8, RequireAdvisoryAge: true}}, map[string]int{}},
		{"allowed title restores unadvised author", catalog.AccessFilter{MaturityLimits: access.MaturityLimits{MaxAdvisoryAge: 12, RequireAdvisoryAge: true, AllowedTitleIDs: []string{f.delta}}}, map[string]int{unadvisedAuthor: 1, advisedAuthor: 1}},
		{"lenient advisory limit hides over-limit book", catalog.AccessFilter{MaturityLimits: access.MaturityLimits{MaxAdvisoryAge: 12}}, map[string]int{unadvisedAuthor: 1, advisedAuthor: 1}},
		{"whitespace rating ceiling fails closed", catalog.AccessFilter{MaturityLimits: access.MaturityLimits{MaxContentRating: " "}}, map[string]int{}},
		{"excluded media type", catalog.AccessFilter{ExcludedMediaTypes: []string{"audiobook"}}, map[string]int{}},
		{"disallowed library", catalog.AccessFilter{AllowedLibraryIDs: []int{-1}}, map[string]int{}},
		{"empty allowed library list", catalog.AccessFilter{AllowedLibraryIDs: []int{}}, map[string]int{}},
		{"disabled requested library", catalog.AccessFilter{DisabledLibraryIDs: []int{f.folderID}}, map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authors, total, err := store.ListLibraryAuthors(ctx, int64(f.folderID), 0, 0, "name", false, tc.filter)
			if err != nil {
				t.Fatalf("ListLibraryAuthors: %v", err)
			}
			got := make(map[string]int, len(authors))
			for _, a := range authors {
				got[a.ID] = a.NumBooks
			}
			if total != len(tc.want) || !maps.Equal(got, tc.want) {
				t.Errorf("ListLibraryAuthors = %v (total %d), want %v (total %d)", got, total, tc.want, len(tc.want))
			}
		})
	}

	// Cross-check ListAudiobooks under the strict advisory limit: only f.alpha
	// is visible, matching the single book counted under advisedAuthor above.
	items, itemTotal, err := store.ListAudiobooks(ctx, int64(f.folderID), 0, 0, strict, abs.ItemsQuery{})
	if err != nil || itemTotal != 1 || !slices.Equal(contentIDsOf(items), []string{f.alpha}) {
		t.Errorf("ListAudiobooks(strict advisory) = %v (total %d, err %v), want [%s]", contentIDsOf(items), itemTotal, err, f.alpha)
	}
}
