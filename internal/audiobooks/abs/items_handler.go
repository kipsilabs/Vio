package abs

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// resolveDefaultLibrary returns the first audiobook library the caller's
// access filter allows (the canonical "default" for response embedding) or a
// virtual fallback when the store is empty or errors. The filter is required:
// an empty filter would pick the server's first library even when the
// caller's profile cannot see it.
func (h *Handler) resolveDefaultLibrary(ctx context.Context, access catalog.AccessFilter) AudiobookLibrary {
	if libs, err := h.deps.MediaStore.ListAudiobookLibraries(ctx, access); err == nil && len(libs) > 0 {
		return libs[0]
	}
	return virtualAudiobookLibrary()
}

// libraryForFiles returns the library, among those access allows, that holds
// a book's files, so the item names its own library and folder; the default
// library when none matches.
func (h *Handler) libraryForFiles(ctx context.Context, access catalog.AccessFilter, files []*models.MediaFile) AudiobookLibrary {
	libs, err := h.deps.MediaStore.ListAudiobookLibraries(ctx, access)
	if err != nil {
		return virtualAudiobookLibrary()
	}
	return pickLibrary(libs, files)
}

// pickLibrary is the library in libs that holds files, else one that shares
// them, else the first, else the virtual library.
func pickLibrary(libs []AudiobookLibrary, files []*models.MediaFile) AudiobookLibrary {
	if len(libs) == 0 {
		return virtualAudiobookLibrary()
	}
	for _, f := range files {
		if f == nil {
			continue
		}
		for _, lib := range libs {
			if lib.ID == int64(f.MediaFolderID) {
				return lib
			}
		}
	}
	for _, f := range files {
		for _, lib := range libs {
			if catalog.FileInLibraries(f, []int{int(lib.ID)}) {
				return lib
			}
		}
	}
	return libs[0]
}

// virtualAudiobookLibrary is the stand-in library for responses when the
// caller can see no audiobook library, so clients still get a well-formed
// (empty) library.
func virtualAudiobookLibrary() AudiobookLibrary {
	return AudiobookLibrary{ID: 0, Name: VirtualLibraryName, Type: "audiobooks"}
}

// handleItem — GET /abs/api/items/{id} (and /api/items/{id})
//
// Returns the full ABS LibraryItem with audio track details for the given
// audiobook. The ABS mobile app fetches this when the user opens the
// item-detail page; it reads media.tracks.length to decide whether to render
// the play button and uses the track metadata for offline-download decisions.
func (h *Handler) handleItem(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	contentID := chi.URLParam(r, "id")
	if contentID == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}

	access, err := h.accessFilterForAuth(r.Context(), a)
	if err != nil {
		http.Error(w, "resolve access: "+err.Error(), http.StatusForbidden)
		return
	}
	item, err := h.deps.MediaStore.GetAudiobookByID(r.Context(), contentID, access)
	if err != nil || item == nil {
		http.Error(w, "item not found", http.StatusNotFound)
		return
	}

	files, err := h.deps.MediaStore.GetMediaFiles(r.Context(), contentID, access)
	if err != nil {
		http.Error(w, "load files: "+err.Error(), http.StatusInternalServerError)
		return
	}

	lib := h.libraryForFiles(r.Context(), access, files)
	baseURL := h.absBaseURL(r)
	result := siloItemToLibraryItemDetail(item, files, lib, baseURL)
	if !includeHas(r.URL.Query().Get("include"), "progress") {
		writeJSONTagged(w, r, result)
		return
	}
	// Real ABS LibraryItemController.findOne sets userMediaProgress to the
	// caller's row for the item, or null when there is none. A failed read
	// also yields null so the book page still opens.
	var progress map[string]any
	if h.deps.ProgressStore != nil {
		p, err := h.deps.ProgressStore.GetProgress(r.Context(), a.UserID, a.ProfileID, contentID)
		if err != nil {
			slog.WarnContext(r.Context(), "abs item detail: media progress unavailable", "component", "audiobooks",
				"user_id", a.UserID, "profile_id", a.ProfileID, "item_id", contentID, "err", err)
		} else if p != nil {
			progress = progressRowToABS(*p)
		}
	}
	writeJSONTagged(w, r, libraryItemWithProgress{LibraryItem: result, UserMediaProgress: progress})
}

// libraryItemWithProgress is the item detail with include=progress.
type libraryItemWithProgress struct {
	LibraryItem
	UserMediaProgress map[string]any `json:"userMediaProgress"`
}

// handleSimilarItems — GET /abs/api/items/{id}/similar
//
// Returns similar audiobooks in the canonical ABS paged envelope so
// mobile clients can render the "Similar" rail. Sort metadata is
// "relevance" desc to match continuum-plugin-audiobooks; the envelope
// is emitted even when empty so clients that iterate
// `results`/`total` don't crash.
func (h *Handler) handleSimilarItems(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	contentID := chi.URLParam(r, "id")
	if contentID == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}

	const limit = 10
	emptyEnvelope := pagedEnvelope([]any{}, 0, limit, 0, "relevance", true, "", false, "")

	if h.deps.Recommender == nil {
		writeJSON(w, http.StatusOK, emptyEnvelope)
		return
	}

	ids, err := h.deps.Recommender.Similar(r.Context(), contentID, limit)
	if err != nil || len(ids) == 0 {
		writeJSON(w, http.StatusOK, emptyEnvelope)
		return
	}

	access, err := h.accessFilterForAuth(r.Context(), a)
	if err != nil {
		http.Error(w, "resolve access: "+err.Error(), http.StatusForbidden)
		return
	}
	lib := h.resolveDefaultLibrary(r.Context(), access)
	baseURL := h.absBaseURL(r)
	byID, err := h.deps.MediaStore.GetAudiobooksByIDs(r.Context(), ids, access)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]LibraryItem, 0, len(ids))
	for _, id := range ids { // preserve recommender order
		si := byID[id]
		if si == nil {
			continue
		}
		out = append(out, siloItemToLibraryItem(si, lib, baseURL))
	}
	writeJSON(w, http.StatusOK, pagedEnvelope(out, len(out), limit, 0, "relevance", true, "", false, ""))
}

const (
	// itemsInProgressLimit is real ABS's default number of listed items.
	itemsInProgressLimit = 25
	// itemsInProgressReadLimit bounds the progress rows read to fill the list.
	// The rows include finished and inaccessible books, which aren't listed.
	itemsInProgressReadLimit = 10000
)

// handleItemsInProgress — GET /abs/api/me/items-in-progress
//
// Matches server/controllers/MeController.js `getAllLibraryItemsInProgress`:
// the envelope is `{ libraryItems: [...] }` and each entry is the item's
// `toOldJSONMinified()` shape spread with a flat `progressLastUpdate` (ms)
// field — real ABS does NOT wrap progress in a nested `userMediaProgress`
// object for this endpoint (that shape belongs to other responses, e.g.
// item-detail). Queries the ProgressStore for in-progress rows, then
// hydrates each with a minified LibraryItem from the catalog. Items
// without a matching catalog entry are skipped silently. The limit applies
// to the items left after that, newest first.
func (h *Handler) handleItemsInProgress(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if h.deps.ProgressStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"libraryItems": []any{}})
		return
	}

	rows, err := h.deps.ProgressStore.ListProgressForAudiobooks(r.Context(), a.UserID, a.ProfileID, itemsInProgressReadLimit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	access, err := h.accessFilterForAuth(r.Context(), a)
	if err != nil {
		http.Error(w, "resolve access: "+err.Error(), http.StatusForbidden)
		return
	}
	lib := h.resolveDefaultLibrary(r.Context(), access)
	baseURL := h.absBaseURL(r)
	unfinished := make([]ProgressRow, 0, len(rows))
	for _, p := range rows {
		if !p.IsFinished && p.CurrentSeconds > 0 {
			unfinished = append(unfinished, p)
		}
	}
	items := make([]any, 0, itemsInProgressLimit)
	// Load books in groups and stop once the list is full, so that a long
	// history doesn't load every unfinished book.
	for page := range slices.Chunk(unfinished, itemsInProgressLimit) {
		ids := make([]string, len(page))
		for i, p := range page {
			ids[i] = p.ContentID
		}
		byID, err := h.deps.MediaStore.GetAudiobooksByIDs(r.Context(), ids, access)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for _, p := range page {
			si := byID[p.ContentID]
			if si == nil || len(items) == itemsInProgressLimit {
				continue
			}
			mli := Minify(siloItemToLibraryItem(si, lib, baseURL))
			wire := minifiedItemToWireMap(mli)
			wire["progressLastUpdate"] = p.UpdatedAt.UnixMilli()
			items = append(items, wire)
		}
		if len(items) == itemsInProgressLimit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"libraryItems": items})
}

// minifiedItemToWireMap reuses the json tags on MinifiedLibraryItem so a
// caller can merge extra keys (e.g. progressLastUpdate) into it inside a
// heterogeneous map[string]any envelope, mirroring the spread-operator
// pattern real ABS uses (`{ ...libraryItem.toOldJSONMinified(), ... }`).
func minifiedItemToWireMap(mli MinifiedLibraryItem) map[string]any {
	b, _ := json.Marshal(mli)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}
