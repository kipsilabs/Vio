package apiv2

import (
	"context"
	"log/slog"

	"github.com/Silo-Server/silo-server/internal/api/handlers"
	catalogpkg "github.com/Silo-Server/silo-server/internal/catalog"
)

// attachCustomOverlays enriches a slice of CatalogItem pointers in one batched
// indexed query. Failures degrade cleanly rather than failing card listings.
func (reg *Registry) attachCustomOverlays(ctx context.Context, filter catalogpkg.AccessFilter, cards ...*CatalogItem) {
	if reg.deps.CustomOverlays == nil || len(cards) == 0 {
		return
	}
	ids := make([]string, 0, len(cards))
	for _, card := range cards {
		if card != nil && card.ContentID != "" && (card.Type == "movie" || card.Type == "series") {
			ids = append(ids, card.ContentID)
		}
	}
	if len(ids) == 0 {
		return
	}
	byItem, err := reg.deps.CustomOverlays.ListBadgesForItems(ctx, ids, catalogpkg.OverlayAccessScope(filter))
	if err != nil {
		slog.WarnContext(ctx, "loading card custom overlays failed", "component", "api", "error", err)
		return
	}
	for _, card := range cards {
		if card == nil {
			continue
		}
		badges := byItem[card.ContentID]
		if len(badges) == 0 {
			continue
		}
		wire := make([]CatalogItemCustomOverlay, len(badges))
		for i, b := range badges {
			wire[i] = CatalogItemCustomOverlay{ID: b.ID, Value: b.Value, Rank: b.Rank}
		}
		card.CustomOverlays = wire
	}
}

// attachCustomOverlaysFromContext resolves the viewer's catalog access filter
// when the caller did not already resolve one, then enriches cards in one batch.
func (reg *Registry) attachCustomOverlaysFromContext(ctx context.Context, cards ...*CatalogItem) {
	if reg.deps.CustomOverlays == nil || len(cards) == 0 {
		return
	}
	var filter catalogpkg.AccessFilter
	if reg.deps.CatalogAccess != nil {
		resolved, err := reg.deps.CatalogAccess.ContextAccessFilter(ctx, handlers.AccessFilterOptions{})
		if err != nil {
			slog.WarnContext(ctx, "resolving catalog access for custom overlays failed", "component", "api", "error", err)
			return
		}
		filter = resolved
	} else {
		filter = handlers.AccessFilterFromContext(ctx, "")
	}
	reg.attachCustomOverlays(ctx, filter, cards...)
}
