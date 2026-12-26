package abs

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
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

// shareSessionCookie names a listener's session on one share.
const shareSessionCookie = "share_session_id"

// shareRoutePrefix is the public share path the request arrived on, so the
// cookie and the track URLs stay on the same prefix.
func shareRoutePrefix(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/abs/") {
		return "/abs/public/share/"
	}
	return "/public/share/"
}

// shareOwnerAccess resolves what the share's owner may read, so the link
// serves the same books the owner sees. It reports false when the owner is
// gone.
func (h *Handler) shareOwnerAccess(ctx context.Context, share MediaItemShare) (catalog.AccessFilter, bool, error) {
	if h.deps.AccessResolver == nil {
		return emptyAccessFilter(), true, nil
	}
	access, _, err := h.deps.AccessResolver.ResolveABSOwnerAccess(ctx, share.UserID, share.ProfileID)
	if errors.Is(err, ErrOwnerUnavailable) {
		return catalog.AccessFilter{}, false, nil
	}
	if err != nil {
		return catalog.AccessFilter{}, false, err
	}
	return access, true, nil
}

// handlePublicShareTrack — GET /public/share/{slug}/track/{index}.
func (h *Handler) handlePublicShareTrack(w http.ResponseWriter, r *http.Request) {
	setABSMediaNoStore(w.Header(), absMediaCacheControl, "Cookie")
	req, ok := h.shareSessionRequest(w, r)
	if !ok || !requireShareSession(w, req) {
		return
	}
	slug := chi.URLParam(r, "slug")
	share, err := h.deps.ShareStore.GetShareBySlug(r.Context(), slug)
	if err != nil {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	access, ok, err := h.shareOwnerAccess(r.Context(), share)
	if err != nil {
		shareFailure(w, r, "share owner access", err)
		return
	}
	if !ok {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	item, err := h.deps.MediaStore.GetAudiobookByID(r.Context(), share.MediaItemID, access)
	if err != nil {
		shareFailure(w, r, "share item lookup", err)
		return
	}
	if item == nil {
		http.Error(w, "Media item not found", http.StatusNotFound)
		return
	}

	sess, found := h.shareSession(r.Context(), r, share)
	if !found {
		now := time.Now()
		sess = ShareSession{
			ID:        uuid.NewString(),
			ShareID:   share.ID,
			Duration:  float64(item.AudiobookDurationSeconds),
			IPAddress: clientIP(r),
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := h.deps.ShareStore.PutShareSession(r.Context(), sess); err != nil {
			shareFailure(w, r, "share session create", err)
			return
		}
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure follows the request scheme
			Name:     shareSessionCookie,
			Value:    sess.ID,
			Path:     shareRoutePrefix(r) + url.PathEscape(share.Slug),
			Expires:  now.Add(30 * 24 * time.Hour),
			HttpOnly: true,
			Secure:   refreshCookieSecure(r),
			SameSite: http.SameSiteLaxMode,
		})
	}

	writeJSON(w, http.StatusOK, h.publicShareJSON(r, share, sess, item, access))
}

// shareSession returns the cookie's live session when it belongs to this
// share.
func (h *Handler) shareSession(ctx context.Context, r *http.Request, share MediaItemShare) (ShareSession, bool) {
	c, err := r.Cookie(shareSessionCookie)
	if err != nil || c.Value == "" {
		return ShareSession{}, false
	}
	sess, err := h.deps.ShareStore.GetShareSession(ctx, c.Value)
	if err != nil || sess.ShareID != share.ID {
		return ShareSession{}, false
	}
	return sess, true
}

// shareTrack is one track of a share's playback session: the file streamed
// from the share's track route.
type shareTrack struct {
	Index       int                `json:"index"`
	StartOffset float64            `json:"startOffset"`
	Duration    float64            `json:"duration"`
	Title       string             `json:"title"`
	ContentURL  string             `json:"contentUrl"`
	MimeType    string             `json:"mimeType"`
	Codec       *string            `json:"codec"`
	Metadata    shareTrackMetadata `json:"metadata"`
}

// shareTrackMetadata is one track's file metadata block.
type shareTrackMetadata struct {
	Filename string `json:"filename"`
	Ext      string `json:"ext"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
}

// sharePlaybackSession is a listener's PlaybackSession.toJSONForClient: no
// user, the share's tracks, and no library item.
type sharePlaybackSession struct {
	ID               string         `json:"id"`
	UserID           any            `json:"userId"`
	LibraryID        string         `json:"libraryId"`
	LibraryItemID    string         `json:"libraryItemId"`
	BookID           string         `json:"bookId"`
	EpisodeID        any            `json:"episodeId"`
	MediaType        string         `json:"mediaType"`
	MediaMetadata    map[string]any `json:"mediaMetadata"`
	Chapters         []any          `json:"chapters"`
	DisplayTitle     string         `json:"displayTitle"`
	DisplayAuthor    string         `json:"displayAuthor"`
	CoverPath        string         `json:"coverPath"`
	Duration         float64        `json:"duration"`
	PlayMethod       int            `json:"playMethod"`
	MediaPlayer      string         `json:"mediaPlayer"`
	DeviceInfo       any            `json:"deviceInfo"`
	AudioTracks      []shareTrack   `json:"audioTracks"`
	StartTime        float64        `json:"startTime"`
	CurrentTime      float64        `json:"currentTime"`
	StartedAt        int64          `json:"startedAt"`
	UpdatedAt        int64          `json:"updatedAt"`
	LibraryItem      any            `json:"libraryItem"`
	CoverAspectRatio int            `json:"coverAspectRatio"`
}

// publicSharePage is the share as ShareManager.findBySlug lists it, with the
// listener's playback session.
type publicSharePage struct {
	ID              string               `json:"id"`
	MediaItemID     string               `json:"mediaItemId"`
	MediaItemType   string               `json:"mediaItemType"`
	Slug            string               `json:"slug"`
	IsDownloadable  bool                 `json:"isDownloadable"`
	CreatedAt       string               `json:"createdAt"`
	UpdatedAt       string               `json:"updatedAt"`
	ExpiresAt       *string              `json:"expiresAt"`
	PlaybackSession sharePlaybackSession `json:"playbackSession"`
}

// publicShareJSON builds the share page payload: the share and the listener's
// playback session with the book's tracks, whose URLs point at the share's
// track route.
func (h *Handler) publicShareJSON(r *http.Request, share MediaItemShare, sess ShareSession, item *models.MediaItem, access catalog.AccessFilter) publicSharePage {
	baseURL := h.absBaseURL(r)
	metadata := buildSiloPlayMediaMetadata(item)
	authorName, _ := metadata["authorName"].(string)

	files, err := h.deps.MediaStore.GetMediaFiles(r.Context(), item.ContentID, access)
	if err != nil {
		slog.WarnContext(r.Context(), "abs share page: file lookup failed", "component", "audiobooks", "err", err, "item", item.ContentID)
		files = nil
	}
	trackBase := shareRoutePrefix(r) + url.PathEscape(share.Slug) + "/track/"
	tracks := make([]shareTrack, 0, len(files))
	offset := 0.0
	for i, f := range files {
		if f == nil {
			continue
		}
		duration := fileDuration(f)
		ext := filepath.Ext(f.FilePath)
		tracks = append(tracks, shareTrack{
			Index:       i + 1,
			StartOffset: offset,
			Duration:    duration,
			Title:       filepath.Base(f.FilePath),
			ContentURL:  trackBase + strconv.Itoa(i+1),
			MimeType:    absAudioMimeType(ext),
			Codec:       optString(f.CodecAudio),
			Metadata: shareTrackMetadata{
				Filename: filepath.Base(f.FilePath),
				Ext:      strings.TrimPrefix(ext, "."),
				Path:     f.FilePath,
				Size:     f.FileSize,
			},
		})
		offset += duration
	}

	updatedAt := sess.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = sess.CreatedAt
	}
	page := publicSharePage{
		ID:             share.ID,
		MediaItemID:    share.MediaItemID,
		MediaItemType:  share.MediaItemType,
		Slug:           share.Slug,
		IsDownloadable: share.IsDownloadable,
		CreatedAt:      absDate(share.CreatedAt),
		UpdatedAt:      absDate(share.UpdatedAt),
		PlaybackSession: sharePlaybackSession{
			ID:               sess.ID,
			LibraryID:        VirtualLibraryID,
			LibraryItemID:    item.ContentID,
			BookID:           item.ContentID,
			MediaType:        LibraryMediaType,
			MediaMetadata:    metadata,
			Chapters:         []any{},
			DisplayTitle:     item.Title,
			DisplayAuthor:    authorName,
			CoverPath:        baseURL + "/api/items/" + item.ContentID + "/cover",
			Duration:         sess.Duration,
			MediaPlayer:      "web-share",
			AudioTracks:      tracks,
			StartTime:        sess.StartTime,
			CurrentTime:      sess.CurrentTime,
			StartedAt:        sess.CreatedAt.UnixMilli(),
			UpdatedAt:        updatedAt.UnixMilli(),
			CoverAspectRatio: 1,
		},
	}
	if share.ExpiresAt != nil {
		expires := absDate(*share.ExpiresAt)
		page.ExpiresAt = &expires
	}
	return page
}

// handlePublicShareTrack — GET/HEAD /public/share/{slug}/track/{index}
// Streams one file of the shared book to a listener whose share session
// cookie names this share. The cookie is the capability: without it, or with
// a session of another share, the route is 404. Indexes follow the page's
// track list.
func (h *Handler) handlePublicShareTrack(w http.ResponseWriter, r *http.Request) {
	if h.deps.ShareStore == nil {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	c, err := r.Cookie(shareSessionCookie)
	if err != nil || c.Value == "" {
		http.Error(w, "Share session not set", http.StatusNotFound)
		return
	}
	share, err := h.deps.ShareStore.GetShareBySlug(r.Context(), chi.URLParam(r, "slug"))
	if err != nil {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	sess, err := h.deps.ShareStore.GetShareSession(r.Context(), c.Value)
	if err != nil || sess.ShareID != share.ID {
		http.Error(w, "Share session not found", http.StatusNotFound)
		return
	}
	index, err := strconv.Atoi(chi.URLParam(r, "index"))
	if err != nil || index < 1 {
		http.Error(w, "Track not found", http.StatusNotFound)
		return
	}
	access, ok, err := h.shareOwnerAccess(r.Context(), share)
	if err != nil {
		shareFailure(w, r, "share owner access", err)
		return
	}
	if !ok {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	files, err := h.deps.MediaStore.GetMediaFiles(r.Context(), share.MediaItemID, access)
	if err != nil {
		shareFailure(w, r, "share track files", err)
		return
	}
	if index > len(files) || files[index-1] == nil {
		http.Error(w, "Track not found", http.StatusNotFound)
		return
	}
	mediaFile := files[index-1]
	ext := strings.ToLower(filepath.Ext(mediaFile.FilePath))
	if ct := audioContentType(ext); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	setABSMediaNoStore(w.Header(), absMediaCacheControl, "Cookie")
	_ = playback.ServeDirectPlay(w, r, mediaFile.FilePath)
}

// handlePublicShareCover — GET /public/share/{slug}/cover.
func (h *Handler) handlePublicShareCover(w http.ResponseWriter, r *http.Request) {
	req, ok := h.shareSessionRequest(w, r)
	if !ok || !requireShareSession(w, req) {
		return
	}
	book, found, err := h.shareBook(r.Context(), req)
	if err != nil {
		h.shareFailure(w, r, "share book", err)
		return
	}
	if !found || book.item.PosterPath == "" {
		writeABSText(w, http.StatusNotFound, "Cover image not found")
		return
	}
	h.redirectToCover(w, r, book.item.PosterPath)
}

// handlePublicShareDownload — GET /public/share/{slug}/download: the book as
// its file or a zip of its folder, when the share allows downloads and its
// owner may download under Silo's rules.
func (h *Handler) handlePublicShareDownload(w http.ResponseWriter, r *http.Request) {
	setABSMediaNoStore(w.Header(), absMediaCacheControl, "Cookie")
	req, ok := h.shareSessionRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if !req.share.IsDownloadable {
		writeABSText(w, http.StatusForbidden, "Download is not allowed for this item")
		return
	}
	if err := h.checkDownload(ctx, req.share.UserID); err != nil {
		if !downloadRefused(err) {
			slog.WarnContext(ctx, "abs share download: permission check failed", "component", "audiobooks", "err", err)
		}
		writeABSText(w, http.StatusForbidden, "Download is not allowed for this item")
		return
	}
	if !requireShareSession(w, req) {
		return
	}
	book, found, err := h.shareBook(ctx, req)
	if err != nil {
		h.shareFailure(w, r, "share book", err)
		return
	}
	if !found || len(book.files) == 0 {
		writeABSText(w, http.StatusNotFound, "Library item not found")
		return
	}
	owner := ctxAuth{UserID: req.share.UserID, ProfileID: req.share.ProfileID}
	root := itemRootPath(book.files)
	if len(book.files) == 1 && book.files[0].FilePath == root {
		h.serveFileDownload(w, r, owner, book.files[0].ID, req.access)
		return
	}
	listing, err := listBookFolder(root, book.files)
	if errors.Is(err, errItemFolderTooLarge) {
		writeABSStatus(w, http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil || len(listing) == 0 {
		writeABSText(w, http.StatusNotFound, "Library item not found")
		return
	}
	attachABSTransfer(ctx, owner.UserID, owner.ProfileID, book.files[0].ID)
	title := strings.TrimSpace(book.item.Title)
	if title == "" {
		title = fspath.Display(filepath.Base(root))
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{dispositionFilename: title + ".zip"}))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if err := writeItemZip(httpstream.NewRollingDeadlineWriter(w), root, listing); err != nil {
		slog.WarnContext(ctx, "abs share download cut short", "component", "audiobooks", "share", req.share.ID, "err", err)
	}
}

// handlePublicShareProgress — PATCH /public/share/{slug}/progress: records
// the listener's position, 204.
func (h *Handler) handlePublicShareProgress(w http.ResponseWriter, r *http.Request) {
	if h.deps.ShareStore == nil {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	c, err := r.Cookie(shareSessionCookie)
	if err != nil || c.Value == "" {
		http.Error(w, "Share session not set", http.StatusNotFound)
		return
	}
	var body struct {
		CurrentTime any `json:"currentTime"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	current, ok := body.CurrentTime.(float64)
	if !ok || math.IsNaN(current) || math.IsInf(current, 0) || current < 0 {
		http.Error(w, "Invalid current time", http.StatusBadRequest)
		return
	}
	share, err := h.deps.ShareStore.GetShareBySlug(r.Context(), chi.URLParam(r, "slug"))
	if err != nil {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	sess, err := h.deps.ShareStore.GetShareSession(r.Context(), c.Value)
	if err != nil || sess.ShareID != share.ID {
		http.Error(w, "Share session not found", http.StatusNotFound)
		return
	}
	if err := h.deps.ShareStore.UpdateShareSessionTime(r.Context(), sess.ID, min(current, sess.Duration)); err != nil {
		shareFailure(w, r, "share session update", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePublicShareDownload — GET /public/share/{slug}/download
// The shared book, when the share allows downloads and its owner may download
// under Silo's rules: a single-file book streams that file through the
// download service, and a multi-file book streams a zip of its files. Refusals
// are 403 with Audiobookshelf's message, and a request without the share's
// session cookie is 404.
func (h *Handler) handlePublicShareDownload(w http.ResponseWriter, r *http.Request) {
	if h.deps.ShareStore == nil {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	c, err := r.Cookie(shareSessionCookie)
	if err != nil || c.Value == "" {
		http.Error(w, "Share session not set", http.StatusNotFound)
		return
	}
	share, err := h.deps.ShareStore.GetShareBySlug(r.Context(), chi.URLParam(r, "slug"))
	if err != nil {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	if !share.IsDownloadable {
		http.Error(w, "Download is not allowed for this item", http.StatusForbidden)
		return
	}
	if err := h.checkDownload(r.Context(), share.UserID); err != nil {
		http.Error(w, "Download is not allowed for this item", http.StatusForbidden)
		return
	}
	sess, err := h.deps.ShareStore.GetShareSession(r.Context(), c.Value)
	if err != nil || sess.ShareID != share.ID {
		http.Error(w, "Share session not found", http.StatusNotFound)
		return
	}
	access, ok, err := h.shareOwnerAccess(r.Context(), share)
	if err != nil {
		shareFailure(w, r, "share owner access", err)
		return
	}
	if !ok {
		http.Error(w, "Share not found", http.StatusNotFound)
		return
	}
	item, err := h.deps.MediaStore.GetAudiobookByID(r.Context(), share.MediaItemID, access)
	if err != nil {
		shareFailure(w, r, "share item lookup", err)
		return
	}
	if item == nil {
		http.Error(w, "Library item not found", http.StatusNotFound)
		return
	}
	files, err := h.deps.MediaStore.GetMediaFiles(r.Context(), share.MediaItemID, access)
	if err != nil {
		shareFailure(w, r, "share download files", err)
		return
	}
	if len(files) == 0 {
		http.Error(w, "Library item not found", http.StatusNotFound)
		return
	}
	if len(files) == 1 {
		owner := ctxAuth{UserID: share.UserID, ProfileID: share.ProfileID}
		h.serveFileDownload(w, r, owner, files[0].ID, access)
		return
	}

	name := shareDownloadName(item.Title)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.zip"; filename*=UTF-8''`+url.PathEscape(name+".zip"))
	zw := zip.NewWriter(w)
	for i, f := range files {
		if f == nil {
			continue
		}
		src, err := os.Open(f.FilePath)
		if err != nil {
			slog.WarnContext(r.Context(), "abs share download: open failed", "component", "audiobooks", "err", err, "item", share.MediaItemID)
			break
		}
		entry, err := zw.CreateHeader(&zip.FileHeader{
			Name:   fmt.Sprintf("%02d - %s", i+1, filepath.Base(f.FilePath)),
			Method: zip.Store,
		})
		if err == nil {
			_, err = io.Copy(entry, src)
		}
		_ = src.Close()
		if err != nil {
			slog.WarnContext(r.Context(), "abs share download: copy failed", "component", "audiobooks", "err", err, "item", share.MediaItemID)
			break
		}
	}
	if err := zw.Close(); err != nil {
		slog.WarnContext(r.Context(), "abs share download: finish zip failed", "component", "audiobooks", "err", err)
	}
}

// shareDownloadName turns a book title into a zip file name: separators and
// control characters become spaces, and an empty title becomes "audiobook".
func shareDownloadName(title string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 32 || r == '/' || r == '\\' || r == '"' || r == ':' {
			return ' '
		}
		return r
	}, strings.TrimSpace(title))
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return "audiobook"
	}
	return cleaned
}
