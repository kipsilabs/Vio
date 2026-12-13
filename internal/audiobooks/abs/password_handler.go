package abs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
)

// Password-change refusals the changer reports: a wrong current password or a
// new one the policy rejects, and an account whose local password login is off.
var (
	ErrPasswordRefused       = errors.New("password refused")
	ErrPasswordLoginDisabled = errors.New("password login disabled")
)

// PasswordChanger replaces a login account's password after checking the
// current one under Silo's password policy. The auth service implements the
// rule; this package only carries the route.
type PasswordChanger interface {
	// ChangePassword replaces userID's password. It reports
	// auth.ErrCurrentPasswordInvalid when the current password is wrong and
	// the policy's error when the new one is refused.
	ChangePassword(ctx context.Context, userID int, sessionID, currentPassword, newPassword string) error
}

// passwordBody is the body of PATCH /me/password: the current password and its
// replacement.
type passwordBody struct {
	Password    *string `json:"password"`
	NewPassword *string `json:"newPassword"`
}

// handleChangePassword — PATCH /me/password
// MeController.updatePassword: replaces the account's password after checking
// the current one, under Silo's password policy. Only the account itself may
// change it — its primary profile, signed in with a session token rather than
// an API key — and a household member is refused as Audiobookshelf refuses a
// guest. The route shares the sign-in rate limit so the current password
// cannot be guessed. Existing sessions and ABS tokens stay valid, as Silo's
// own password change keeps them.
func (h *Handler) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !h.deps.LoginLimiter.allow(clientIP(r)) {
		http.Error(w, "too many attempts", http.StatusTooManyRequests)
		return
	}
	if a.JTI == "" || a.APIKeyID != 0 || h.deps.PasswordChanger == nil || h.deps.AdminAccounts == nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	primary, err := h.deps.AdminAccounts.PrimaryProfileID(r.Context(), a.UserID)
	if err != nil {
		writeAccountError(w, r, "get profile", err)
		return
	}
	if primary == "" || a.ProfileID != primary {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var body passwordBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || body.Password == nil || body.NewPassword == nil {
		http.Error(w, "Missing or invalid password or new password", http.StatusBadRequest)
		return
	}
	userID, err := strconv.Atoi(a.UserID)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	err = h.deps.PasswordChanger.ChangePassword(r.Context(), userID, "", *body.Password, *body.NewPassword)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{absKeySuccess: true})
	case errors.Is(err, ErrPasswordRefused), errors.Is(err, ErrPasswordLoginDisabled):
		http.Error(w, "Invalid password", http.StatusBadRequest)
	default:
		slog.ErrorContext(r.Context(), "abs change password failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "password change failed", http.StatusInternalServerError)
	}
}
