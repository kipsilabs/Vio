package abs

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

// AdminAccount is a Silo login account as the ABS user routes report it. An
// Audiobookshelf user is a Silo account acting as its primary profile; the
// fields this list needs are the account's own.
type AdminAccount struct {
	ID        string
	Username  string
	Email     string
	Admin     bool
	Owner     bool
	Enabled   bool
	CreatedAt time.Time
}

func (a AdminAccount) absType() string {
	return absUserType(Account{ActingAdmin: a.Admin, Owner: a.Owner})
}

// AdminAccounts lists the accounts the user routes report.
type AdminAccounts interface {
	// ListAccounts returns every login account, oldest first.
	ListAccounts(ctx context.Context) ([]AdminAccount, error)
	// GetAccount returns one account, or an AdminError with status 404.
	GetAccount(ctx context.Context, userID string) (AdminAccount, error)
}

// absUserPermissions is the user object's permissions block, in
// Audiobookshelf's key order.
type absUserPermissions struct {
	Download                  bool `json:"download"`
	Update                    bool `json:"update"`
	Delete                    bool `json:"delete"`
	Upload                    bool `json:"upload"`
	CreateEreader             bool `json:"createEreader"`
	AccessAllLibraries        bool `json:"accessAllLibraries"`
	AccessAllTags             bool `json:"accessAllTags"`
	AccessExplicitContent     bool `json:"accessExplicitContent"`
	SelectedTagsNotAccessible bool `json:"selectedTagsNotAccessible"`
}

// absUserAccountJSON is Audiobookshelf's User.toOldJSONForBrowser for an
// account in the minimal list form. Values Silo does not track are emitted
// with their ABS defaults.
type absUserAccountJSON struct {
	ID                              string             `json:"id"`
	Username                        string             `json:"username"`
	Email                           *string            `json:"email"`
	Type                            string             `json:"type"`
	Token                           string             `json:"token"`
	MediaProgress                   *[]map[string]any  `json:"mediaProgress,omitempty"`
	SeriesHideFromContinueListening []string           `json:"seriesHideFromContinueListening"`
	Bookmarks                       *[]map[string]any  `json:"bookmarks,omitempty"`
	IsActive                        bool               `json:"isActive"`
	IsLocked                        bool               `json:"isLocked"`
	LastSeen                        *int64             `json:"lastSeen"`
	CreatedAt                       int64              `json:"createdAt"`
	Permissions                     absUserPermissions `json:"permissions"`
	LibrariesAccessible             []string           `json:"librariesAccessible"`
	ItemTagsSelected                []string           `json:"itemTagsSelected"`
	HasOpenIDLink                   bool               `json:"hasOpenIDLink"`
	LatestSession                   any                `json:"latestSession,omitempty"`
}

// accountUserJSON is the minimal user object of an account. Administrators
// report the full default permission set; a regular account's effective
// permissions depend on its policy and are not resolved in this list.
func accountUserJSON(acct AdminAccount) absUserAccountJSON {
	admin := acct.Admin || acct.Owner
	user := absUserAccountJSON{
		ID:                              acct.ID,
		Username:                        acct.Username,
		Type:                            acct.absType(),
		SeriesHideFromContinueListening: []string{},
		IsActive:                        acct.Enabled,
		CreatedAt:                       acct.CreatedAt.UnixMilli(),
		Permissions: absUserPermissions{
			Download:              admin,
			Update:                admin,
			Delete:                admin,
			Upload:                admin,
			CreateEreader:         admin,
			AccessAllLibraries:    admin,
			AccessAllTags:         admin,
			AccessExplicitContent: admin,
		},
		LibrariesAccessible: []string{},
		ItemTagsSelected:    []string{},
	}
	if acct.Email != "" {
		user.Email = &acct.Email
	}
	return user
}

// handleListUsers — GET /api/users (admin)
func (h *Handler) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	if h.deps.AdminAccounts == nil {
		http.Error(w, "not available", http.StatusServiceUnavailable)
		return
	}
	accounts, err := h.deps.AdminAccounts.ListAccounts(r.Context())
	if err != nil {
		adminFailed(w, r, "list users", err)
		return
	}
	users := make([]absUserAccountJSON, 0, len(accounts))
	for _, acct := range accounts {
		users = append(users, accountUserJSON(acct))
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

// handleGetUser — GET /api/users/{id} (admin)
func (h *Handler) handleGetUser(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	if h.deps.AdminAccounts == nil {
		http.Error(w, "not available", http.StatusServiceUnavailable)
		return
	}
	acct, err := h.deps.AdminAccounts.GetAccount(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		status, message, ok := adminErrorStatus(err)
		if !ok {
			adminFailed(w, r, "get user", err)
			return
		}
		http.Error(w, message, status)
		return
	}
	user := accountUserJSON(acct)
	// The full object carries these keys; this build has no per-account
	// progress or bookmark rows for them yet.
	progress := []map[string]any{}
	bookmarks := []map[string]any{}
	user.MediaProgress, user.Bookmarks = &progress, &bookmarks
	writeJSON(w, http.StatusOK, user)
}
