package abs

import (
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/url"
)

// NarratorSummary is one narrator of a book library and how many books they
// read; the /libraries/{id}/narrators list carries it.
type NarratorSummary struct {
	Name     string
	NumBooks int
}

// handleLibraryNarrators — GET /libraries/{libraryId}/narrators
// (LibraryController.getNarrators): each narrator with the number of books
// they read. The id is the URL-escaped base64 of the name, the form the
// narrators filter takes.
func (h *Handler) handleLibraryNarrators(w http.ResponseWriter, r *http.Request) {
	lib, access, ok := h.resolveLibrary(w, r)
	if !ok {
		return
	}
	rows, err := h.deps.MediaStore.ListLibraryNarrators(r.Context(), lib.ID, 0, access)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs list narrators failed", "component", "audiobooks", "err", err, "library", lib.ID)
		http.Error(w, "list narrators failed", http.StatusInternalServerError)
		return
	}
	type narrator struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		NumBooks int    `json:"numBooks"`
	}
	out := make([]narrator, 0, len(rows))
	for _, n := range rows {
		out = append(out, narrator{
			ID:       narratorFilterID(n.Name),
			Name:     n.Name,
			NumBooks: n.NumBooks,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{string(FilterNarrators): out})
}

// narratorFilterID is the filter value a narrator name takes: the URL-escaped
// base64 of the name, as Audiobookshelf encodes it.
func narratorFilterID(name string) string {
	return url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(name)))
}
