package abs

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/models"
)

// openSessionMaxIdle is how long an open play session may go without a sync
// before the admin listing stops showing it: a client that went away leaves
// its row open, and Audiobookshelf's own listing drops an idle play.
const openSessionMaxIdle = 36 * time.Hour

// AdminOpenSession is an open play session with the account it belongs to.
type AdminOpenSession struct {
	ABSPlaybackSession
	Username string
}

// absKeyPage is the response member holding the page number.
const absKeyPage = "page"

// sessionUser is the {id, username} a session listing names its user by.
type sessionUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// handleOpenSessions — GET /sessions/open (admin)
// SessionController.getOpenSessions: every account's play that is still open
// and recently synced, each with its user. A non-administrator gets 404 so the
// admin route is not advertised. Silo has no shared media item sessions, so
// shareSessions is always empty.
func (h *Handler) handleOpenSessions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusNotFound); !ok {
		return
	}
	if h.deps.PlaybackSessionStore == nil {
		http.Error(w, "sessions unavailable", http.StatusServiceUnavailable)
		return
	}
	sessions, err := h.deps.PlaybackSessionStore.ListOpenSessions(r.Context(), time.Now().Add(-openSessionMaxIdle))
	if err != nil {
		slog.ErrorContext(r.Context(), "abs open sessions failed", "component", "audiobooks", "err", err)
		http.Error(w, "sessions unavailable", http.StatusInternalServerError)
		return
	}
	ids := make([]string, 0, len(sessions))
	for _, s := range sessions {
		ids = append(ids, s.ContentID)
	}
	items := map[string]*models.MediaItem{}
	if len(ids) > 0 {
		if hydrated, err := h.deps.MediaStore.GetAudiobooksByIDs(r.Context(), ids, emptyAccessFilter()); err == nil {
			items = hydrated
		} else {
			slog.WarnContext(r.Context(), "abs open sessions: hydrate items failed", "component", "audiobooks", "err", err)
		}
	}
	baseURL := h.absBaseURL(r)
	out := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		entry := sessionToABS(s.ABSPlaybackSession, items[s.ContentID], baseURL)
		entry["audioTracks"] = []any{}
		entry["user"] = sessionUser{ID: s.UserID, Username: s.Username}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out, "shareSessions": []any{}})
}

// handleListSessions — GET /sessions (admin)
// SessionController.getAll: every account's sessions with listening time,
// open or closed, paged newest first, each with its user. A non-administrator
// gets 404 so the admin route is not advertised.
func (h *Handler) handleListSessions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusNotFound); !ok {
		return
	}
	if h.deps.PlaybackSessionStore == nil {
		http.Error(w, "sessions unavailable", http.StatusServiceUnavailable)
		return
	}
	itemsPerPage, page := readPagedQuery(r, 10)
	sessions, total, err := h.deps.PlaybackSessionStore.ListAllListeningSessions(r.Context(), itemsPerPage, page*itemsPerPage)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs sessions list failed", "component", "audiobooks", "err", err)
		http.Error(w, "sessions unavailable", http.StatusInternalServerError)
		return
	}
	ids := make([]string, 0, len(sessions))
	for _, s := range sessions {
		ids = append(ids, s.ContentID)
	}
	items := map[string]*models.MediaItem{}
	if len(ids) > 0 {
		if hydrated, err := h.deps.MediaStore.GetAudiobooksByIDs(r.Context(), ids, emptyAccessFilter()); err == nil {
			items = hydrated
		} else {
			slog.WarnContext(r.Context(), "abs sessions list: hydrate items failed", "component", "audiobooks", "err", err)
		}
	}
	baseURL := h.absBaseURL(r)
	out := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		entry := sessionToABS(s.ABSPlaybackSession, items[s.ContentID], baseURL)
		entry["audioTracks"] = []any{}
		entry["user"] = sessionUser{ID: s.UserID, Username: s.Username}
		out = append(out, entry)
	}
	numPages := 0
	if itemsPerPage > 0 {
		numPages = (total + itemsPerPage - 1) / itemsPerPage
	}
	writeJSON(w, http.StatusOK, map[string]any{
		absKeyTotal:    total,
		"numPages":     numPages,
		absKeyPage:     page,
		"itemsPerPage": itemsPerPage,
		"sessions":     out,
	})
}

// handleDeleteSession — DELETE /sessions/{id} (admin)
// SessionController.deleteSession: removes the session record. An open play's
// native session is finished too, as Audiobookshelf stops it before removing
// the row. An unknown id is 404.
func (h *Handler) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusNotFound); !ok {
		return
	}
	if h.deps.PlaybackSessionStore == nil {
		http.Error(w, "sessions unavailable", http.StatusServiceUnavailable)
		return
	}
	id := chi.URLParam(r, "id")
	sess, err := h.deps.PlaybackSessionStore.GetPlaybackSession(r.Context(), id)
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	if err := h.deletePlaybackSessions(r.Context(), []string{id}); err != nil {
		slog.ErrorContext(r.Context(), "abs delete session failed", "component", "audiobooks", "err", err, "session", id)
		http.Error(w, "delete failed", http.StatusInternalServerError)
		return
	}
	h.stopNativePlaybackSession(r.Context(), &sess)
	writeJSON(w, http.StatusOK, map[string]any{absKeySuccess: true})
}

// handleBatchDeleteSessions — POST /sessions/batch/delete (admin)
// SessionController.batchDelete: body {"sessions": [ids]}, a non-empty array
// of session id strings. Open plays' native sessions are finished too.
func (h *Handler) handleBatchDeleteSessions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusNotFound); !ok {
		return
	}
	if h.deps.PlaybackSessionStore == nil {
		http.Error(w, "sessions unavailable", http.StatusServiceUnavailable)
		return
	}
	body, err := readJSONObject(r)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	raw, _ := body["sessions"].([]any)
	ids := make([]string, 0, len(raw))
	for _, value := range raw {
		if id, ok := value.(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		http.Error(w, `Invalid request body. "sessions" array of session id strings is required.`, http.StatusBadRequest)
		return
	}
	if err := h.deletePlaybackSessions(r.Context(), ids); err != nil {
		slog.ErrorContext(r.Context(), "abs batch delete sessions failed", "component", "audiobooks", "err", err)
		http.Error(w, "Failed to remove sessions", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{absKeySuccess: true})
}

// deletePlaybackSessions removes the session rows and finishes the native
// session of each play that was still open.
func (h *Handler) deletePlaybackSessions(ctx context.Context, ids []string) error {
	deleted, err := h.deps.PlaybackSessionStore.DeletePlaybackSessions(ctx, ids)
	if err != nil {
		return err
	}
	for i := range deleted {
		if deleted[i].ClosedAt == nil {
			h.stopNativePlaybackSession(ctx, &deleted[i])
		}
	}
	return nil
}
