package abs

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

// Response keys the ABS user routes share with the rest of the surface.
const (
	absKeySuccess = "success"
	absKeyUser    = "user"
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
	// CreateAccount creates an account as actorID and returns it.
	CreateAccount(ctx context.Context, actorID string, in NewAccount) (AdminAccount, error)
	// UpdateAccount applies in to one account as actorID, applying the Owner
	// rules.
	UpdateAccount(ctx context.Context, actorID, userID string, in AccountUpdate) error
	// DeleteAccount deletes an account as actorID, applying the Owner rules.
	DeleteAccount(ctx context.Context, actorID, userID string) error
	// PrimaryProfileID returns the account's primary profile, or "" for an
	// account that has none.
	PrimaryProfileID(ctx context.Context, userID string) (string, error)
}

// AccountUpdate is the change Audiobookshelf's PATCH /api/users/{id} applies.
// A nil field is left alone.
type AccountUpdate struct {
	Username *string
	Email    *string
	Password *string
	// Admin sets the account role when non-nil.
	Admin *bool
	// Enabled sets the active state when non-nil.
	Enabled *bool
}

// NewAccount is an account Audiobookshelf's POST /api/users creates.
type NewAccount struct {
	Username string
	// Email is empty when the request named none.
	Email    string
	Password string
	Admin    bool
	// DownloadAllowed is the account's download policy; nil leaves it
	// inherited.
	DownloadAllowed *bool
	// LibraryIDs is the account's library allowance; nil leaves every
	// library open.
	LibraryIDs []int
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

// fullAccountUserJSON is the user object of one account: the list form plus
// the keys the detail and update routes report. This build has no
// per-account progress or bookmark rows, so both lists are empty.
func fullAccountUserJSON(acct AdminAccount) absUserAccountJSON {
	user := accountUserJSON(acct)
	progress := []map[string]any{}
	bookmarks := []map[string]any{}
	user.MediaProgress, user.Bookmarks = &progress, &bookmarks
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
		writeAccountError(w, r, "get user", err)
		return
	}
	writeJSON(w, http.StatusOK, fullAccountUserJSON(acct))
}

// writeAccountError answers a failed account operation: an AdminError with its
// status, anything else as a failed admin request.
func writeAccountError(w http.ResponseWriter, r *http.Request, action string, err error) {
	if status, message, ok := adminErrorStatus(err); ok {
		http.Error(w, message, status)
		return
	}
	adminFailed(w, r, action, err)
}

// handleCreateUser — POST /api/users (admin)
func (h *Handler) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	a, ok := h.requireAdmin(w, r, http.StatusForbidden)
	if !ok {
		return
	}
	if h.deps.AdminAccounts == nil {
		http.Error(w, "not available", http.StatusServiceUnavailable)
		return
	}
	body, err := readJSONObject(r)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	username, _ := body["username"].(string)
	password, _ := body["password"].(string)
	if username == "" || password == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	switch typ, _ := body["type"].(string); typ {
	case "", absTypeUser, absTypeAdmin:
	case "root":
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	default:
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if disabled, _ := body["isActive"].(bool); !disabled {
		// isActive is true by default; an explicit false would need a
		// disabled create, which Silo's account provisioner does not offer.
		if _, present := body["isActive"]; present {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
	}
	in := NewAccount{Username: username, Password: password}
	if email, _ := body["email"].(string); email != "" {
		in.Email = email
	}
	if typ, _ := body["type"].(string); typ == "admin" {
		in.Admin = true
	}
	acct, err := h.deps.AdminAccounts.CreateAccount(r.Context(), a.UserID, in)
	if err != nil {
		writeAccountError(w, r, "create user", err)
		return
	}
	writeJSON(w, http.StatusOK, fullAccountUserJSON(acct))
}

// handleDeleteUser — DELETE /api/users/{id} (admin)
func (h *Handler) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	a, ok := h.requireAdmin(w, r, http.StatusForbidden)
	if !ok {
		return
	}
	if h.deps.AdminAccounts == nil {
		http.Error(w, "not available", http.StatusServiceUnavailable)
		return
	}
	if err := h.deps.AdminAccounts.DeleteAccount(r.Context(), a.UserID, chi.URLParam(r, "id")); err != nil {
		writeAccountError(w, r, "delete user", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleUpdateUser — PATCH /api/users/{id} (admin)
// UserController.update under Silo's account rules: only the Owner changes
// another admin account or grants the admin role, and the Owner is never
// demoted, disabled or deleted. The root type cannot be granted, and the
// Owner's own type change is ignored, as in Audiobookshelf.
func (h *Handler) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	a, ok := h.requireAdmin(w, r, http.StatusForbidden)
	if !ok {
		return
	}
	if h.deps.AdminAccounts == nil {
		http.Error(w, "not available", http.StatusServiceUnavailable)
		return
	}
	target, err := h.deps.AdminAccounts.GetAccount(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeAccountError(w, r, "get user", err)
		return
	}
	body, err := readJSONObject(r)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	update := AccountUpdate{}
	if value, ok := body["username"].(string); ok && value != "" {
		update.Username = &value
	}
	if value, ok := body["email"].(string); ok && value != "" {
		update.Email = &value
	}
	if value, ok := body["password"].(string); ok && value != "" {
		update.Password = &value
	}
	if enabled, ok := body["isActive"].(bool); ok {
		update.Enabled = &enabled
	}
	if typ, ok := body["type"].(string); ok && !target.Owner {
		admin := typ == absTypeAdmin
		switch typ {
		case absTypeAdmin, absTypeUser:
			update.Admin = &admin
		default:
			// root is the server Owner, which a role change cannot grant.
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
	}
	if err := h.deps.AdminAccounts.UpdateAccount(r.Context(), a.UserID, target.ID, update); err != nil {
		writeAccountError(w, r, "update user", err)
		return
	}
	if target, err = h.deps.AdminAccounts.GetAccount(r.Context(), target.ID); err != nil {
		writeAccountError(w, r, "get user", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{absKeySuccess: true, absKeyUser: fullAccountUserJSON(target)})
}
