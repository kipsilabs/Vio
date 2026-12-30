package catalog

import (
	"reflect"
	"strings"
	"testing"
)

// The date-added sort already requires membership in the one accessible
// library. Repeating that test makes PostgreSQL underestimate the matching
// rows and sort the whole library. The separate count still needs the test.
func TestAddedCursorChecksLibraryOnce(t *testing.T) {
	executor := &QueryExecutor{}
	def := QueryDefinition{MediaScope: "series", LibraryIDs: []int{5, 6}, Sort: QuerySort{Field: "added_at", Order: "desc"}}
	access := AccessFilter{AllowedLibraryIDs: []int{5}}
	plan, err := executor.forCursorPage().buildPreviewPagePlan(def, access, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	page, _, err := plan.cursorSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	count, _, err := executor.buildCountQuery(def, access)
	if err != nil {
		t.Fatal(err)
	}
	// A filter few titles match must keep its own test on the page. Without
	// it PostgreSQL walks the library by date looking for them.
	filtered := def
	filtered.Groups = []QueryGroup{{Match: "all", Rules: []QueryRule{{Field: "year", Op: "is", Value: 1995}}}}
	if plan, err = executor.forCursorPage().buildPreviewPagePlan(filtered, access, 100, 0); err != nil {
		t.Fatal(err)
	}
	filteredPage, _, err := plan.cursorSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	if checks := strings.Count(filteredPage, "media_item_libraries"); checks != 2 {
		t.Errorf("a page filtered by year names library membership %d times, want the sort join and the test", checks)
	}
	// The filter can first list candidate IDs for each arm of an OR.
	// The title arm has no sort join, so its filter must keep the test too.
	def.Match = "any"
	def.Groups = []QueryGroup{{Match: "any", Rules: []QueryRule{
		{Field: "audio_language", Op: "is", Value: "ja"},
		{Field: "country", Op: "is", Value: "JP"},
	}}}
	list, _, err := executor.forCursorPage().listMatchesSQL(def, access, false)
	if err != nil {
		t.Fatal(err)
	}
	for name, sql := range map[string]string{"page": page, "count": count, "title candidates": list} {
		if checks := strings.Count(sql, "media_item_libraries"); checks != 1 {
			t.Errorf("%s checks library membership %d times, want once", name, checks)
		}
	}
}

func TestQueryCursorSeekIsIndexBounded(t *testing.T) {
	const key = "LOWER(COALESCE(NULLIF(BTRIM(mi.sort_title), ''), mi.title))"
	after := &QueryCursor{Keys: []QueryCursorValue{{Kind: cursorKindText, Value: new("m")}, {Kind: cursorKindText, Value: new("movie-1")}}}
	for _, tc := range []struct{ order, bound string }{{"asc", key + " >= $3::text AND "}, {"desc", key + " <= $3::text AND "}} {
		t.Run(tc.order, func(t *testing.T) {
			plan, err := (&QueryExecutor{}).buildPreviewPagePlan(QueryDefinition{Sort: QuerySort{Field: "title", Order: tc.order}}, AccessFilter{}, 60, 0)
			if err != nil {
				t.Fatal(err)
			}
			seek, args, err := cursorSeekSQL(plan.cursorTerms, after, 3)
			if err != nil {
				t.Fatal(err)
			}
			// The bound lets PostgreSQL start idx_media_items_sort_key at the
			// cursor; the arms keep the exact tuple order. Neither title nor
			// content_id can be NULL on media_items, so no NULL arms remain.
			if !strings.HasPrefix(seek, "("+tc.bound) || strings.Contains(seek, "IS NULL") {
				t.Fatalf("seek = %s", seek)
			}
			if !reflect.DeepEqual(args, []any{"m", "movie-1"}) {
				t.Fatalf("args = %#v", args)
			}
		})
	}

	// Episode titles may be NULL, so the derived relation keeps the NULL arms
	// and gets no bound.
	plan, err := (&QueryExecutor{Scope: "episode"}).buildPreviewPagePlan(QueryDefinition{MediaScope: "episode", Sort: QuerySort{Field: "title", Order: "asc"}}, AccessFilter{}, 60, 0)
	if err != nil {
		t.Fatal(err)
	}
	seek, _, err := cursorSeekSQL(plan.cursorTerms, after, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(seek, "(((mi.sort_key > $1::text OR mi.sort_key IS NULL))") {
		t.Fatalf("episode seek = %s", seek)
	}
}
