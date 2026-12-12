package abs

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/models"
)

// adminActivityTarget resolves the account a user-activity route names,
// answering 404 for an unknown account and 500 when its profile cannot be
// read. The activity is the account's primary profile, the household parent.
func (h *Handler) adminActivityTarget(w http.ResponseWriter, r *http.Request) (AdminAccount, string, bool) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return AdminAccount{}, "", false
	}
	if h.deps.AdminAccounts == nil {
		http.Error(w, "not available", http.StatusServiceUnavailable)
		return AdminAccount{}, "", false
	}
	acct, err := h.deps.AdminAccounts.GetAccount(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeAccountError(w, r, "get user", err)
		return AdminAccount{}, "", false
	}
	profileID, err := h.deps.AdminAccounts.PrimaryProfileID(r.Context(), acct.ID)
	if err != nil {
		writeAccountError(w, r, "get profile", err)
		return AdminAccount{}, "", false
	}
	return acct, profileID, true
}

// handleUserListeningSessions — GET /users/{id}/listening-sessions (admin)
// UserController.getListeningSessions: the account's primary profile's
// sessions, paged like /me/listening-sessions, with the account id on the
// page.
func (h *Handler) handleUserListeningSessions(w http.ResponseWriter, r *http.Request) {
	acct, profileID, ok := h.adminActivityTarget(w, r)
	if !ok {
		return
	}
	itemsPerPage, page := readPagedQuery(r, 10)
	if h.deps.PlaybackSessionStore == nil {
		body := listeningSessionsEnvelope([]map[string]any{}, 0, itemsPerPage, page)
		body["userId"] = acct.ID
		writeJSON(w, http.StatusOK, body)
		return
	}
	sessions, total, err := h.deps.PlaybackSessionStore.ListClosedSessions(r.Context(), acct.ID, profileID, itemsPerPage, page*itemsPerPage)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs user listening sessions failed", "component", "audiobooks", "err", err, "user", acct.ID)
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
			slog.WarnContext(r.Context(), "abs user listening sessions: hydrate items failed", "component", "audiobooks", "err", err)
		}
	}
	baseURL := h.absBaseURL(r)
	out := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, sessionToABS(s, items[s.ContentID], baseURL))
	}
	body := listeningSessionsEnvelope(out, total, itemsPerPage, page)
	body["userId"] = acct.ID
	writeJSON(w, http.StatusOK, body)
}

// handleUserListeningStats — GET /users/{id}/listening-stats (admin)
// UserController.getListeningStats: /me/listening-stats for the account's
// primary profile.
func (h *Handler) handleUserListeningStats(w http.ResponseWriter, r *http.Request) {
	acct, profileID, ok := h.adminActivityTarget(w, r)
	if !ok {
		return
	}
	if h.deps.PlaybackSessionStore == nil {
		writeJSON(w, http.StatusOK, statsToABS(Stats{}))
		return
	}
	stats, err := h.deps.PlaybackSessionStore.AggregateStats(r.Context(), acct.ID, profileID)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs user listening stats failed", "component", "audiobooks", "err", err, "user", acct.ID)
		http.Error(w, "stats unavailable", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, statsToABS(stats))
}
