package handlers

import (
	"context"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/tv"
)

// TVLineupSource reads what a connection keeps of its profile's lineup.
// *tv.Projector is one.
type TVLineupSource interface {
	LineupMark(ctx context.Context, scope access.Scope) (tv.LineupMark, error)
}

// SetTVLineups installs the projection the tv channel answers from. Without
// one the channel can be subscribed to and carries nothing.
func (h *EventsHandler) SetTVLineups(source TVLineupSource) {
	if h != nil {
		h.tvLineups = source
	}
}
