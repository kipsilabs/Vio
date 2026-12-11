package abs

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// absISOTime is Audiobookshelf's browser time format.
const absISOTime = "2006-01-02T15:04:05.000Z"

// Account is the authority an ABS user object describes.
type Account struct {
	ActingAdmin bool
	Owner       bool
}

// Audiobookshelf's user types.
const (
	absTypeRoot  = "root"
	absTypeAdmin = "admin"
	absTypeUser  = "user"
)

// absUserType is Audiobookshelf's user type for an account.
func absUserType(acct Account) string {
	switch {
	case acct.Owner:
		return absTypeRoot
	case acct.ActingAdmin:
		return absTypeAdmin
	default:
		return absTypeUser
	}
}

// AdminAPIKey is a Silo API key as Audiobookshelf's API key routes report it.
type AdminAPIKey struct {
	ID   string
	Name string
	// UserID is the account the key acts as.
	UserID    string
	Username  string
	UserAdmin bool
	UserOwner bool
	// Usable reports whether this listener accepts the key: an unscoped
	// account key. Scoped and profile keys are refused here.
	Usable     bool
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// userType is the Audiobookshelf type of the account the key acts as.
func (k AdminAPIKey) UserType() string {
	return absUserType(Account{ActingAdmin: k.UserAdmin, Owner: k.UserOwner})
}

// AdminAPIKeys lists the API keys an administrator may see.
type AdminAPIKeys interface {
	// ListAPIKeys returns every Silo API key, newest first.
	ListAPIKeys(ctx context.Context) ([]AdminAPIKey, error)
}

// keyUser is the {id, username, type} a key names its user by.
type keyUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Type     string `json:"type"`
}

// absAPIKeyJSON is Audiobookshelf's ApiKey.toJSON. createdByUser is null in
// the list (Silo does not record who minted a key).
type absAPIKeyJSON struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Description     *string  `json:"description"`
	ExpiresAt       *string  `json:"expiresAt"`
	LastUsedAt      *string  `json:"lastUsedAt"`
	IsActive        bool     `json:"isActive"`
	Permissions     any      `json:"permissions"`
	CreatedAt       string   `json:"createdAt"`
	UpdatedAt       string   `json:"updatedAt"`
	UserID          string   `json:"userId"`
	CreatedByUserID *string  `json:"createdByUserId"`
	User            *keyUser `json:"user"`
	CreatedByUser   any      `json:"createdByUser,omitempty"`
}

func apiKeyJSON(k AdminAPIKey) absAPIKeyJSON {
	created := k.CreatedAt.UTC().Format(absISOTime)
	return absAPIKeyJSON{
		ID:         k.ID,
		Name:       k.Name,
		IsActive:   k.Usable,
		CreatedAt:  created,
		UpdatedAt:  created,
		UserID:     k.UserID,
		User:       &keyUser{ID: k.UserID, Username: k.Username, Type: k.UserType()},
		LastUsedAt: keyTime(k.LastUsedAt),
	}
}

// keyTime renders an optional time as an ABS ISO string, nil when unset.
func keyTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(absISOTime)
	return &s
}

// requireAdmin authenticates the caller and refuses a non-administrator with
// status. It returns the caller's auth and true when the request may go on.
func (h *Handler) requireAdmin(w http.ResponseWriter, r *http.Request, status int) (ctxAuth, bool) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return ctxAuth{}, false
	}
	if h.deps.AccountIsAdmin == nil {
		http.Error(w, "admin required", status)
		return ctxAuth{}, false
	}
	admin, err := h.deps.AccountIsAdmin(r.Context(), a.UserID)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs admin: account check failed", "component", "audiobooks", "user", a.UserID, "err", err)
		http.Error(w, "admin check unavailable", http.StatusServiceUnavailable)
		return ctxAuth{}, false
	}
	if !admin {
		http.Error(w, "admin required", status)
		return ctxAuth{}, false
	}
	return a, true
}

// adminFailed logs an admin service failure and answers 500.
func adminFailed(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.ErrorContext(r.Context(), "abs admin request failed", "component", "audiobooks", "request", what, "path", r.URL.Path, "err", err)
	http.Error(w, "admin request failed", http.StatusInternalServerError)
}

// handleListAPIKeys — GET /api/api-keys (admin)
func (h *Handler) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	if h.deps.AdminAPIKeys == nil {
		http.Error(w, "not available", http.StatusServiceUnavailable)
		return
	}
	keys, err := h.deps.AdminAPIKeys.ListAPIKeys(r.Context())
	if err != nil {
		adminFailed(w, r, "list api keys", err)
		return
	}
	out := make([]absAPIKeyJSON, 0, len(keys))
	for _, k := range keys {
		out = append(out, apiKeyJSON(k))
	}
	writeJSON(w, http.StatusOK, map[string]any{"apiKeys": out})
}
