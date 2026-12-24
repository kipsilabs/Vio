package audiobooks

import (
	"context"
	"errors"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/auth"
)

// ABSPasswordChanger implements abs.PasswordChanger over Silo's auth service:
// the self-service change checks the current password and applies the server's
// password policy. Signing in and this change share the service, so the policy
// the client meets at sign-in is the policy it meets here.
type ABSPasswordChanger struct {
	Auth *auth.Service
}

// NewABSPasswordChanger wraps svc for the ABS self-service password route.
func NewABSPasswordChanger(svc *auth.Service) *ABSPasswordChanger {
	return &ABSPasswordChanger{Auth: svc}
}

// ChangePassword replaces the account's password. Silo keeps its other
// sessions after a password change, so the ABS tokens of the caller and its
// other devices do too, matching Silo's own route.
func (c *ABSPasswordChanger) ChangePassword(ctx context.Context, userID int, sessionID, currentPassword, newPassword string) error {
	err := c.Auth.ChangePassword(ctx, userID, sessionID, currentPassword, newPassword, false)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, auth.ErrCurrentPasswordInvalid),
		errors.Is(err, auth.ErrPasswordTooShort),
		errors.Is(err, auth.ErrPasswordTooLong),
		errors.Is(err, auth.ErrPasswordNeedsUppercase),
		errors.Is(err, auth.ErrPasswordNeedsSpecial),
		errors.Is(err, auth.ErrPasswordUnchanged):
		return abs.ErrPasswordRefused
	case errors.Is(err, auth.ErrPasswordLoginDisabled):
		return abs.ErrPasswordLoginDisabled
	}
	return err
}
