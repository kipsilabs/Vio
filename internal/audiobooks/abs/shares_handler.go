package abs

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// shareCreateBody is the body of POST /api/share/mediaitem. Fields are
// untyped because Audiobookshelf checks their JavaScript types itself.
type shareCreateBody struct {
	Slug           any `json:"slug"`
	ExpiresAt      any `json:"expiresAt"`
	MediaItemType  any `json:"mediaItemType"`
	MediaItemID    any `json:"mediaItemId"`
	IsDownloadable any `json:"isDownloadable"`
}

// shareExpiry reads expiresAt as Audiobookshelf does: a non-negative number
// of milliseconds (0 means never), refusing null, a missing value, and
// anything that is not a number.
func shareExpiry(v any) (*time.Time, bool) {
	var ms float64
	switch x := v.(type) {
	case float64:
		ms = x
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return nil, false
		}
		ms = f
	default:
		return nil, false
	}
	if ms < 0 || math.IsNaN(ms) || math.IsInf(ms, 0) {
		return nil, false
	}
	if ms == 0 {
		return nil, true
	}
	t := time.UnixMilli(int64(ms))
	return &t, true
}

// handleCreateShare — POST /share/mediaitem (admin)
// Creates a public link to one book. A book has at most one live share and a
// slug is unique; both collisions are 409 with Audiobookshelf's message. Silo
// serves no podcasts, so an episode share is 404.
func (h *Handler) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	a, ok := h.requireAdmin(w, r, http.StatusForbidden)
	if !ok {
		return
	}
	if h.deps.ShareStore == nil {
		http.Error(w, "sharing unavailable", http.StatusServiceUnavailable)
		return
	}
	var body shareCreateBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, "Missing or invalid required fields", http.StatusBadRequest)
		return
	}
	slug, okSlug := body.Slug.(string)
	mediaType, okType := body.MediaItemType.(string)
	mediaID, okID := body.MediaItemID.(string)
	if !okSlug || strings.TrimSpace(slug) == "" || !okType || !okID {
		http.Error(w, "Missing or invalid required fields", http.StatusBadRequest)
		return
	}
	expiresAt, okExp := shareExpiry(body.ExpiresAt)
	if !okExp {
		http.Error(w, "Invalid expiration date", http.StatusBadRequest)
		return
	}
	if mediaType != LibraryMediaType && mediaType != "podcastEpisode" {
		http.Error(w, "Invalid media item type", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	existing, err := h.deps.ShareStore.SharesForItems(ctx, []string{mediaID})
	if err != nil {
		shareFailure(w, r, "share lookup", err)
		return
	}
	if _, ok := existing[mediaID]; ok {
		http.Error(w, "Item is already shared", http.StatusConflict)
		return
	}
	if _, err := h.deps.ShareStore.GetShareBySlug(ctx, slug); err == nil {
		http.Error(w, "Slug is already in use", http.StatusConflict)
		return
	} else if !errors.Is(err, ErrNotFound) {
		shareFailure(w, r, "share slug lookup", err)
		return
	}
	if mediaType != LibraryMediaType {
		http.Error(w, "Media item not found", http.StatusNotFound)
		return
	}
	access, ok := h.requireAccess(w, r, a)
	if !ok {
		return
	}
	item, err := h.deps.MediaStore.GetAudiobookByID(ctx, mediaID, access)
	if err != nil {
		shareFailure(w, r, "share item lookup", err)
		return
	}
	if item == nil {
		http.Error(w, "Media item not found", http.StatusNotFound)
		return
	}
	downloadable, _ := body.IsDownloadable.(bool)
	now := time.Now()
	share := MediaItemShare{
		ID:             uuid.NewString(),
		Slug:           slug,
		MediaItemID:    mediaID,
		MediaItemType:  mediaType,
		UserID:         a.UserID,
		ProfileID:      a.ProfileID,
		IsDownloadable: downloadable,
		ExpiresAt:      expiresAt,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	switch err := h.deps.ShareStore.CreateShare(ctx, share); {
	case errors.Is(err, ErrItemAlreadyShared):
		http.Error(w, "Item is already shared", http.StatusConflict)
	case errors.Is(err, ErrSlugInUse):
		http.Error(w, "Slug is already in use", http.StatusConflict)
	case err != nil:
		shareFailure(w, r, "share create", err)
	default:
		writeJSON(w, http.StatusCreated, mediaItemShareToJSON(share))
	}
}

// handleDeleteShare — DELETE /share/mediaitem/{id} (admin): 204 when removed,
// 404 when no share has the id.
func (h *Handler) handleDeleteShare(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r, http.StatusForbidden); !ok {
		return
	}
	if h.deps.ShareStore == nil {
		http.Error(w, "Media item share not found", http.StatusNotFound)
		return
	}
	removed, err := h.deps.ShareStore.DeleteShare(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		shareFailure(w, r, "share delete", err)
		return
	}
	if !removed {
		http.Error(w, "Media item share not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// shareFailure logs err and answers Audiobookshelf's 500.
func shareFailure(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.ErrorContext(r.Context(), "abs share request failed", "component", "audiobooks", "step", what, "err", err)
	http.Error(w, "Internal server error", http.StatusInternalServerError)
}

// handlePublicShareCover — GET /public/share/{slug}/cover
// Serves the shared book's cover to anyone holding the link, through the same
// unauthenticated redirect the item cover uses. An unknown or expired share is
// 404.
func (h *Handler) handlePublicShareCover(w http.ResponseWriter, r *http.Request) {
	if h.deps.ShareStore == nil {
		http.NotFound(w, r)
		return
	}
	share, err := h.deps.ShareStore.GetShareBySlug(r.Context(), chi.URLParam(r, "slug"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h.serveAudiobookCover(w, r, share.MediaItemID)
}
