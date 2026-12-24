package abs

import "github.com/go-chi/chi/v5"

// mountAdminRoutes registers the administrator-only reads and writes under
// prefix. Each handler applies its own acting-administrator check.
func (h *Handler) mountAdminRoutes(r chi.Router, prefix string) {
	// Every account's API keys.
	r.Get(prefix+"/api-keys", h.handleListAPIKeys)
	r.Post(prefix+"/api-keys", h.handleCreateAPIKey)
	r.Delete(prefix+"/api-keys/{id}", h.handleDeleteAPIKey)
	// Every login account.
	r.Get(prefix+"/users", h.handleListUsers)
	r.Get(prefix+"/users/{id}", h.handleGetUser)
	r.Post(prefix+"/users", h.handleCreateUser)
	r.Patch(prefix+"/users/{id}", h.handleUpdateUser)
	r.Delete(prefix+"/users/{id}", h.handleDeleteUser)
	r.Get(prefix+"/users/{id}/listening-sessions", h.handleUserListeningSessions)
	r.Get(prefix+"/users/{id}/listening-stats", h.handleUserListeningStats)
	// Every account's sessions, and the ones still open.
	r.Get(prefix+"/sessions", h.handleListSessions)
	r.Get(prefix+"/sessions/open", h.handleOpenSessions)
	r.Delete(prefix+"/sessions/{id}", h.handleDeleteSession)
	r.Post(prefix+"/sessions/batch/delete", h.handleBatchDeleteSessions)
	// Metadata providers (Silo's plugin providers, read-only here).
	r.Get(prefix+"/custom-metadata-providers", h.handleListCustomProviders)
	r.Post(prefix+"/custom-metadata-providers", h.handleCreateCustomProvider)
	r.Delete(prefix+"/custom-metadata-providers/{id}", h.handleDeleteCustomProvider)
	// Public media item share links.
	r.Post(prefix+"/share/mediaitem", h.handleCreateShare)
	r.Delete(prefix+"/share/mediaitem/{id}", h.handleDeleteShare)
	// Server-wide totals.
	r.Get(prefix+"/stats/server", h.handleServerStats)
	r.Get(prefix+"/stats/year/{year}", h.handleServerYearStats)
}
