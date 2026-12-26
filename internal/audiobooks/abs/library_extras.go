package abs

import (
	"log/slog"
	"net/http"
)

// The library reads the ABS web client fetches separately from the library
// detail: the filter menu, the statistics page and the podcast download queue.

// handleLibraryFilterData — GET /libraries/{libraryId}/filterdata
// (LibraryController.getLibraryFilterData). It serves the same filter menu
// that the library detail embeds with ?include=filterdata.
func (h *Handler) handleLibraryFilterData(w http.ResponseWriter, r *http.Request) {
	lib, access, ok := h.resolveLibrary(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, h.buildFilterData(r.Context(), lib, access))
}

// handleLibraryStats — GET /libraries/{libraryId}/stats
// (LibraryController.stats). Silo counts items and authors from the catalog;
// the genre, size, duration and track aggregates have no catalog query yet
// and are reported empty, which is the shape ABS sends for a library without
// them.
func (h *Handler) handleLibraryStats(w http.ResponseWriter, r *http.Request) {
	lib, access, ok := h.resolveLibrary(w, r)
	if !ok {
		return
	}
	_, totalItems, err := h.deps.MediaStore.ListAudiobooks(r.Context(), lib.ID, 1, 0, access, ItemsQuery{})
	if err != nil {
		slog.ErrorContext(r.Context(), "abs library stats failed", "component", "audiobooks", "err", err, "library", lib.ID)
		http.Error(w, "library stats failed", http.StatusInternalServerError)
		return
	}
	_, totalAuthors, err := h.deps.MediaStore.ListLibraryAuthors(r.Context(), lib.ID, 1, 0, "name", false, access)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs library stats failed", "component", "audiobooks", "err", err, "library", lib.ID)
		http.Error(w, "library stats failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"largestItems":     []any{},
		"totalAuthors":     totalAuthors,
		"authorsWithCount": []any{},
		"totalGenres":      0,
		"genresWithCount":  []any{},
		"totalItems":       totalItems,
		"longestItems":     []any{},
		"totalSize":        0,
		"totalDuration":    0,
		"numAudioTracks":   0,
	})
}

// handleEpisodeDownloads — GET /libraries/{libraryId}/episode-downloads.
// Silo downloads no podcast episodes, so the queue is always empty.
func (h *Handler) handleEpisodeDownloads(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.resolveLibrary(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"queue": []any{}})
}
