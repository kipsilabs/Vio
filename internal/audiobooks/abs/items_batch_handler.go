package abs

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
)

// absKeyLibraryItems is the response member holding an item list.
const absKeyLibraryItems = "libraryItems"

// mountItemRoutes registers the single-item reads and the batch item read
// under prefix.
func (h *Handler) mountItemRoutes(r chi.Router, prefix string) {
	r.Get(prefix+"/items/{id}", h.handleItem)
	r.Post(prefix+"/items/batch/get", h.handleBatchGet)
	r.Get(prefix+"/items/{id}/similar", h.handleSimilarItems)
}

// handleBatchGet — POST /items/batch/get
//
// LibraryItemController.batchGet: {libraryItemIds: [...]} answers
// {libraryItems: [...]} with each item expanded as GET /items/{id} answers.
// An empty list is 403 "Invalid payload"; ids that name no book, or a book
// outside the caller's libraries, are left out.
func (h *Handler) handleBatchGet(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var body struct {
		LibraryItemIDs []string `json:"libraryItemIds"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	if len(body.LibraryItemIDs) == 0 {
		http.Error(w, "Invalid payload", http.StatusForbidden)
		return
	}
	access, ok := h.requireAccess(w, r, a)
	if !ok {
		return
	}
	byID, err := h.deps.MediaStore.GetAudiobooksByIDs(r.Context(), body.LibraryItemIDs, access)
	if err != nil {
		http.Error(w, "load items: "+err.Error(), http.StatusInternalServerError)
		return
	}
	orderedIDs := make([]string, 0, len(byID))
	seen := make(map[string]bool, len(byID))
	for _, id := range body.LibraryItemIDs {
		if byID[id] == nil || seen[id] {
			continue
		}
		seen[id] = true
		orderedIDs = append(orderedIDs, id)
	}
	filesByID, err := h.deps.MediaStore.GetMediaFilesForAudiobooks(r.Context(), orderedIDs, access)
	if err != nil {
		http.Error(w, "load items: "+err.Error(), http.StatusInternalServerError)
		return
	}
	lib := h.resolveDefaultLibrary(r.Context(), access)
	baseURL := h.absBaseURL(r)
	items := make([]LibraryItem, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		items = append(items, siloItemToLibraryItemDetail(byID[id], filesByID[id], lib, baseURL))
	}
	writeJSON(w, http.StatusOK, map[string]any{absKeyLibraryItems: items})
}
