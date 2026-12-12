package abs

import (
	"context"

	"github.com/Silo-Server/silo-server/internal/catalog"
)

// buildFilterData populates the filter sheet payload from the same store
// queries /libraries/{id}/authors and /libraries/{id}/series use, plus the
// narrator list. Caps at 5000 per kind to keep the response bounded;
// libraries larger than that will paginate via the dedicated /authors and
// /series endpoints.
//
// Genres, publishers, languages and tags stay empty arrays: the catalog has no
// aggregation for them yet, and iOS tolerates empty filter dropdowns.
//
// The fetch/convert blocks deliberately stay un-abstracted: they target
// different store methods (ListLibraryAuthors / ListLibrarySeries /
// ListLibraryNarrators) and produce different output types. A generic helper
// would need closures at each call site that are longer than the inlined
// code; the structural parallelism is the cheapest form here.
func (h *Handler) buildFilterData(ctx context.Context, lib AudiobookLibrary, access catalog.AccessFilter) map[string]any {
	const fetchCap = 5000

	authorObjs := []AuthorObj{}
	if rows, _, err := h.deps.MediaStore.ListLibraryAuthors(ctx, lib.ID, fetchCap, 0, "name", false, access); err == nil {
		for _, a := range rows {
			authorObjs = append(authorObjs, AuthorObj{ID: a.ID, Name: a.Name})
		}
	}

	seriesObjs := []SeriesObj{}
	if rows, _, err := h.deps.MediaStore.ListLibrarySeries(ctx, lib.ID, fetchCap, 0, access); err == nil {
		for _, s := range rows {
			seriesObjs = append(seriesObjs, SeriesObj{ID: s.ID, Name: s.Name})
		}
	}

	narrators := []string{}
	if rows, err := h.deps.MediaStore.ListLibraryNarrators(ctx, lib.ID, fetchCap, access); err == nil {
		for _, n := range rows {
			narrators = append(narrators, n.Name)
		}
	}

	return map[string]any{
		string(FilterAuthors):   authorObjs,
		string(FilterSeries):    seriesObjs,
		string(FilterNarrators): narrators,
		string(FilterGenres):    []string{},
		"publishers":            []string{},
		string(FilterLanguages): []string{},
		string(FilterTags):      []string{},
	}
}
