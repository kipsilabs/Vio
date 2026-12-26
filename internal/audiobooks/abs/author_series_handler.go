package abs

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
)

func (h *Handler) handleAuthorDetail(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := chi.URLParam(r, "id")
	access, err := h.accessFilterForAuth(r.Context(), a)
	if err != nil {
		slog.WarnContext(r.Context(), "abs author access resolution failed", "component", "audiobooks", "err", err, "id", id)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	author, err := h.deps.MediaStore.GetAuthorByID(r.Context(), id, access)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "author not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs author detail failed", "component", "audiobooks", "err", err, "id", id)
		http.Error(w, "author get failed", http.StatusInternalServerError)
		return
	}
	lib := h.resolveDefaultLibrary(r.Context(), access)
	obj := authorJSON(author.ID, author.Name, author.Description, author.PosterPath != "", audiobookLibraryID(lib), author.AddedAt, author.UpdatedAt)
	// Audiobookshelf splits include on commas without trimming.
	include := strings.Split(r.URL.Query().Get("include"), ",")
	if slices.Contains(include, "items") {
		items, series := authorBooks(author.Books, lib, h.absBaseURL(r))
		obj.LibraryItems = &items
		if slices.Contains(include, "series") {
			obj.Series = &series
		}
	}
	writeJSONTagged(w, r, obj)
}

func (h *Handler) handleSeriesDetail(w http.ResponseWriter, r *http.Request) {
	h.writeSeriesDetail(w, r, chi.URLParam(r, "id"))
}

// handleLibrarySeriesDetail — GET /libraries/{libraryId}/series/{seriesId}.
// The series itself is global; the library segment only scopes the link the
// client followed, so the answer is the same series page.
func (h *Handler) handleLibrarySeriesDetail(w http.ResponseWriter, r *http.Request) {
	h.writeSeriesDetail(w, r, chi.URLParam(r, "seriesId"))
}

func (h *Handler) writeSeriesDetail(w http.ResponseWriter, r *http.Request, idRaw string) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id, err := url.PathUnescape(idRaw)
	if err != nil {
		id = idRaw
	}
	access, err := h.accessFilterForAuth(r.Context(), a)
	if err != nil {
		slog.WarnContext(r.Context(), "abs series access resolution failed", "component", "audiobooks", "err", err, "id", id)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	series, err := h.deps.MediaStore.GetSeriesByName(r.Context(), id, access)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "series not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs series detail failed", "component", "audiobooks", "err", err, "id", id)
		http.Error(w, "series get failed", http.StatusInternalServerError)
		return
	}
	lib := h.resolveDefaultLibrary(r.Context(), access)
	writeJSONTagged(w, r, seriesToABS(series, lib, h.absBaseURL(r)))
}

// authorObjectABS builds the real ABS Author.toOldJSON(+numBooks) shape
// (server/models/Author.js). silo does not track asin/description/timestamps,
// so those are emitted as null/0 — nullable in real ABS, and a present key
// (not its value) is what keeps strict clients from crashing. imagePath is
// a server-local filesystem path in real ABS; clients treat any non-null
// value as "this author has a photo" and fetch it via
// GET /api/authors/{id}/image rather than dereferencing the path, so a
// synthetic ABS-shaped path is emitted when silo has a photo for the person.
func authorObjectABS(id, name, libraryID string, numBooks int, hasPhoto bool) map[string]any {
	var imagePath any
	if hasPhoto {
		imagePath = "/metadata/authors/" + id + ".jpg"
	}
	return map[string]any{
		"id":          id,
		"asin":        nil,
		"name":        name,
		"description": nil,
		"imagePath":   imagePath,
		"libraryId":   libraryID,
		"addedAt":     0,
		"updatedAt":   0,
		"numBooks":    numBooks,
	}
	writeJSONTagged(w, r, obj)
}

// handleLibraryAuthors — GET /libraries/{libraryId}/authors. Like
// Audiobookshelf's getAuthors: a request with a limit and a page gets the
// paged envelope, any other the whole list as {authors: [...]}. Entries are
// Author.toOldJSONExpanded plus lastFirst.
func (h *Handler) handleLibraryAuthors(w http.ResponseWriter, r *http.Request) {
	lib, access, ok := h.resolveLibrary(w, r)
	if !ok {
		return
	}
	limit, page, ok := libraryPagingChecked(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	paginated := limit > 0 && q.Has(paramPage)
	sortBy := q.Get("sort")
	sortDesc := q.Get("desc") == "1"
	storeLimit, offset := maxUnpaginatedAuthors, 0
	okOffset := true
	if paginated {
		offset, okOffset = pageOffset(page, limit)
		storeLimit = limit
		if !okOffset {
			storeLimit, offset = 1, math.MaxInt32
		}
	}
	authors, total, err := h.deps.MediaStore.ListLibraryAuthors(r.Context(), lib.ID, storeLimit, offset, sortBy, sortDesc, access)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs list authors failed", "component", "audiobooks", "library", lib.ID, "err", err)
		writeABSStatus(w, http.StatusInternalServerError)
		return
	}
	if !okOffset {
		authors = nil
	}
	if !paginated && total > len(authors) {
		slog.WarnContext(r.Context(), "abs authors truncated for non-paginated request", "component", "audiobooks",
			"library", lib.ID, "total", total, "returned", len(authors))
	}
	libID := audiobookLibraryID(lib)
	results := make([]*absAuthor, 0, len(authors))
	for _, a := range authors {
		obj := authorSummaryJSON(a, libID)
		lf := lastFirst(a.Name)
		obj.LastFirst = &lf
		results = append(results, obj)
	}
	if !paginated {
		writeJSONTagged(w, r, struct {
			Authors []*absAuthor `json:"authors"`
		}{results})
		return
	}
	writeJSONTagged(w, r, absListEnvelope{
		absPage:  absPage{Results: results, Total: total, Limit: limit, Page: page},
		SortBy:   sentParam(q, "sort"),
		SortDesc: sortDesc,
		FilterBy: sentParam(q, "filter"),
		Minified: q.Get("minified") == "1",
		Include:  sentParam(q, "include"),
	})
}

// handleLibrarySeries — GET /libraries/{libraryId}/series. Audiobookshelf's
// series list: every series with a visible book, single-book series
// included, filtered and sorted per the query, each with all its books as
// minified items in series order. Like Audiobookshelf, a request without a
// limit (or limit=0) lists no series but still reports the total.
func (h *Handler) handleLibrarySeries(w http.ResponseWriter, r *http.Request) {
	lib, access, ok := h.resolveLibrary(w, r)
	if !ok {
		return
	}
	limit, page, ok := libraryPagingChecked(w, r)
	if !ok {
		return
	}
	a, _ := absAuthFrom(r)
	q := r.URL.Query()
	include := splitInclude(q.Get("include"))
	offset, okOffset := pageOffset(page, limit)
	queryLimit := limit
	if !okOffset {
		queryLimit, offset = 0, 0
	}
	query := SeriesQuery{
		Sort:      q.Get("sort"),
		Desc:      q.Get("desc") == "1",
		UserID:    a.UserID,
		ProfileID: a.ProfileID,
		Limit:     queryLimit,
		Offset:    offset,
	}
	if f := ParseFilter(q.Get("filter")); f.Kind != "" {
		query.Filter = f
	}
	series, total, err := h.deps.MediaStore.ListLibrarySeriesPage(r.Context(), lib.ID, query, access)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs list series failed", "component", "audiobooks", "library", lib.ID, "err", err)
		writeABSStatus(w, http.StatusInternalServerError)
		return
	}
	if !okOffset {
		series = nil
	}
	var ids []string
	for _, s := range series {
		ids = append(ids, s.BookIDs...)
	}
	byID, err := h.deps.MediaStore.GetAudiobooksByIDs(r.Context(), ids, access)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs list series books failed", "component", "audiobooks", "library", lib.ID, "err", err)
		writeABSStatus(w, http.StatusInternalServerError)
		return
	}
	libID := audiobookLibraryID(lib)
	baseURL := h.absBaseURL(r)
	seriesIDs := make([]string, len(series))
	for i, s := range series {
		seriesIDs[i] = s.ID
	}
	feeds := h.seriesFeeds(r.Context(), a, access, include, seriesIDs)
	results := make([]*absSeries, 0, len(series))
	for _, s := range series {
		obj := seriesJSON(s.ID, s.Name, libID, s.AddedAt, s.UpdatedAt)
		obj.RSSFeed = feeds[s.ID]
		if query.Sort == "totalDuration" {
			obj.TotalDuration = s.TotalDuration
		}
		books := make([]MinifiedLibraryItem, 0, len(s.BookIDs))
		for _, id := range s.BookIDs {
			if b := byID[id]; b != nil {
				books = append(books, Minify(siloItemToLibraryItem(b, lib, baseURL)))
			}
		}
		obj.Books = &books
		results = append(results, obj)
	}
	writeSortedJSON(w, r, query.Sort, libraryListEnvelope(results, total, limit, page, q, include))
}

// handleAuthorImage — GET /authors/{id}/image. Public unauthenticated
// route (mounted outside bearerAuth in handler.go). Like Audiobookshelf it
// answers 400 for an image format it cannot render and 404 when the author
// has no image; otherwise CoverResolver mints a URL for the photo and the
// request is redirected there.
func (h *Handler) handleAuthorImage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("raw") == "" {
		switch q.Get("format") {
		case "", "webp", "jpeg", "png":
		default:
			writeABSStatus(w, http.StatusBadRequest)
			return
		}
	}
	photo, err := h.deps.MediaStore.AuthorPhotoPath(r.Context(), chi.URLParam(r, "id"))
	if err != nil || photo == "" || h.deps.CoverResolver == nil {
		writeABSStatus(w, http.StatusNotFound)
		return
	}
	target := h.deps.CoverResolver(r.Context(), photo, "")
	if target == "" {
		writeABSStatus(w, http.StatusNotFound)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}
