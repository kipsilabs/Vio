package handlers

import (
	"context"

	"github.com/Silo-Server/silo-server/internal/auth"
)

// AccountsAtRisk lists the accounts change would leave with no way in, for
// the owner's settings page (auth.AccountsAtRisk).
func (h *AdminHandler) AccountsAtRisk(ctx context.Context, change auth.SignInChange) ([]auth.AccountAtRisk, error) {
	if h.pool == nil {
		return nil, ErrAdminSettingsUnavailable
	}
	return auth.AccountsAtRisk(ctx, h.pool, change)
}
