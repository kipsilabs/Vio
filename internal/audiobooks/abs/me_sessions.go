package abs

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

// signInJSON is one of the caller's sign-ins on the wire.
type signInJSON struct {
	ID        int64 `json:"id"`
	CreatedAt int64 `json:"createdAt"`
	UpdatedAt int64 `json:"updatedAt"`
	Current   bool  `json:"current"`
}

// signInsBody is the page GET /me/sessions answers.
type signInsBody struct {
	Total        int          `json:"total"`
	NumPages     int          `json:"numPages"`
	Page         int          `json:"page"`
	ItemsPerPage int          `json:"itemsPerPage"`
	Sessions     []signInJSON `json:"sessions"`
}

// handleMySessions — GET /me/sessions
// MeController.getSessions: the caller's device sign-ins, newest first, with
// the one this token belongs to marked current. A token store without the
// sign-in read answers an empty page, as a server with no sessions would.
func (h *Handler) handleMySessions(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	itemsPerPage, page := readPagedQuery(r, 10)
	store, ok := h.deps.TokenStore.(SignInStore)
	if !ok {
		writeJSON(w, http.StatusOK, signInsBody{Sessions: []signInJSON{}, ItemsPerPage: itemsPerPage, Page: page})
		return
	}
	all, err := store.ListSignIns(r.Context(), a.UserID, a.ProfileID, a.JTI)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs list sessions failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "sessions unavailable", http.StatusInternalServerError)
		return
	}
	start, end := pageBounds(len(all), itemsPerPage, page)
	sessions := make([]signInJSON, 0, end-start)
	for _, s := range all[start:end] {
		sessions = append(sessions, signInJSON{
			ID:        s.ID,
			CreatedAt: s.CreatedAt.UnixMilli(),
			UpdatedAt: s.UpdatedAt.UnixMilli(),
			Current:   s.Current,
		})
	}
	numPages := 0
	if itemsPerPage > 0 {
		numPages = (len(all) + itemsPerPage - 1) / itemsPerPage
	}
	writeJSON(w, http.StatusOK, signInsBody{
		Total:        len(all),
		NumPages:     numPages,
		Page:         page,
		ItemsPerPage: itemsPerPage,
		Sessions:     sessions,
	})
}

// pageBounds clamps one page's slice of total rows.
func pageBounds(total, perPage, page int) (int, int) {
	if perPage <= 0 {
		return 0, total
	}
	start := page * perPage
	if start > total {
		start = total
	}
	end := start + perPage
	if end > total {
		end = total
	}
	return start, end
}

// handleDeleteMySession — DELETE /me/sessions/{id}
// MeController.deleteSession: ends one of the caller's sign-ins, its tokens
// included. 400 for an id that is not one of Silo's, 404 for one the caller
// does not have.
func (h *Handler) handleDeleteMySession(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	store, ok := h.deps.TokenStore.(SignInStore)
	if !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	ended, err := store.EndSignIn(r.Context(), a.UserID, a.ProfileID, id)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs end session failed", "component", "audiobooks", "err", err, "user", a.UserID, "session", id)
		http.Error(w, "session end failed", http.StatusInternalServerError)
		return
	}
	if !ended {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{absKeySuccess: true})
}
