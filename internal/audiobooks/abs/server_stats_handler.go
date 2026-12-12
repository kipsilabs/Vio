package abs

import (
	"log/slog"
	"net/http"
)

// ServerStatsTotals is the whole server's audiobook totals: live audio bytes,
// distinct books and audio files.
type ServerStatsTotals struct {
	TotalSize     int64
	NumItems      int64
	NumAudioFiles int64
}

// absKeyTotal is the response member holding the combined totals.
const absKeyTotal = "total"

// serverStatsSize is the per-media-type block of GET /stats/server.
type serverStatsSize struct {
	TotalSize     int64 `json:"totalSize"`
	NumItems      int64 `json:"numItems"`
	NumAudioFiles int64 `json:"numAudioFiles"`
}

// handleServerStats — GET /stats/server (admin)
// StatsController.getServerStats: the books, podcasts and combined totals. A
// book library has no podcasts, so that block and the total cover books alone.
func (h *Handler) handleServerStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	totals, err := h.deps.MediaStore.ServerStats(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "abs server stats failed", "component", "audiobooks", "err", err)
		http.Error(w, "stats unavailable", http.StatusInternalServerError)
		return
	}
	books := serverStatsSize(totals)
	writeJSON(w, http.StatusOK, map[string]any{
		"books":     books,
		"podcasts":  serverStatsSize{},
		absKeyTotal: books,
	})
}
