package abs

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
)

// handleRemoveSeriesFromContinueListening — GET
// /me/series/{id}/remove-from-continue-listening.
func (h *Handler) handleRemoveSeriesFromContinueListening(w http.ResponseWriter, r *http.Request) {
	h.setSeriesHiddenFromContinue(w, r, true)
}

// handleReaddSeriesToContinueListening — GET
// /me/series/{id}/readd-to-continue-listening.
func (h *Handler) handleReaddSeriesToContinueListening(w http.ResponseWriter, r *http.Request) {
	h.setSeriesHiddenFromContinue(w, r, false)
}

// setSeriesHiddenFromContinue hides or shows one series on the caller's
// Continue Series shelf. The series id is the URL-encoded lowercased name the
// client links with; an unknown or inaccessible series is 404.
func (h *Handler) setSeriesHiddenFromContinue(w http.ResponseWriter, r *http.Request, hide bool) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	idRaw := chi.URLParam(r, "id")
	if idRaw == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	seriesID, err := url.PathUnescape(idRaw)
	if err != nil {
		seriesID = idRaw
	}
	access, err := h.accessFilterForAuth(r.Context(), a)
	if err != nil {
		http.Error(w, "resolve access: "+err.Error(), http.StatusForbidden)
		return
	}
	series, err := h.deps.MediaStore.GetSeriesByName(r.Context(), seriesID, access)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "series not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs continue series lookup failed", "component", "audiobooks", "err", err, "id", seriesID)
		http.Error(w, "series lookup failed", http.StatusInternalServerError)
		return
	}
	if h.deps.ProgressStore != nil {
		if _, err := h.deps.ProgressStore.SetSeriesHiddenFromContinue(r.Context(), a.UserID, a.ProfileID, series.ID, hide); err != nil {
			slog.ErrorContext(r.Context(), "abs continue series toggle failed", "component", "audiobooks", "err", err, "user", a.UserID, "series", series.ID, "hide", hide)
			http.Error(w, "continue toggle failed", http.StatusInternalServerError)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// hiddenContinueSeries returns the series ids the caller removed from the
// Continue Series shelf: the user object's seriesHideFromContinueListening.
// A failed read is logged and yields none.
func (h *Handler) hiddenContinueSeries(ctx context.Context, a ctxAuth) []string {
	if h.deps.ProgressStore == nil {
		return []string{}
	}
	ids, err := h.deps.ProgressStore.ListHiddenSeries(ctx, a.UserID, a.ProfileID)
	if err != nil {
		slog.WarnContext(ctx, "abs hidden continue series read failed", "component", "audiobooks", "user", a.UserID, "err", err)
		return []string{}
	}
	return ids
}

func (h *Handler) handleRemoveFromContinueListening(w http.ResponseWriter, r *http.Request) {
	h.setHideFromContinue(w, r, true)
}

func (h *Handler) handleReaddToContinueListening(w http.ResponseWriter, r *http.Request) {
	h.setHideFromContinue(w, r, false)
}

func (h *Handler) setHideFromContinue(w http.ResponseWriter, r *http.Request, hide bool) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	itemID := chi.URLParam(r, "itemId")
	if itemID == "" {
		http.Error(w, "itemId required", http.StatusBadRequest)
		return
	}
	access, err := h.accessFilterForAuth(r.Context(), a)
	if err != nil {
		http.Error(w, "resolve access: "+err.Error(), http.StatusForbidden)
		return
	}
	item, err := h.deps.MediaStore.GetAudiobookByID(r.Context(), itemID, access)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs continue item lookup failed", "component", "audiobooks", "err", err, "user", a.UserID, "item", itemID)
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	}
	if item == nil {
		http.Error(w, "item not found", http.StatusNotFound)
		return
	}
	if h.deps.ProgressStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if err := h.deps.ProgressStore.SetHideFromContinue(r.Context(), a.UserID, a.ProfileID, itemID, hide); err != nil {
		slog.ErrorContext(r.Context(), "abs continue toggle failed", "component", "audiobooks", "err", err, "user", a.UserID, "item", itemID, "hide", hide)
		http.Error(w, "continue toggle failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
