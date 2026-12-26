package abs

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/oklog/ulid/v2"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/fspath"
	"github.com/Silo-Server/silo-server/internal/models"
)

var slugRe = regexp.MustCompile(`^[a-z0-9-]{4,64}$`)

type feedOpenBody struct {
	Slug     string `json:"slug"`
	Minified bool   `json:"minified"`
}

func (h *Handler) handleListRSSFeeds(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.deps.RSSFeedStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"feeds": []any{}})
		return
	}
	rows, err := h.deps.RSSFeedStore.ListUserFeeds(r.Context(), a.UserID, a.ProfileID)
	if err != nil {
		slog.ErrorContext(r.Context(), "abs feed list failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "feed list failed", http.StatusInternalServerError)
		return
	}
	base := h.absBaseURL(r)
	out := make([]map[string]any, 0, len(rows))
	for _, f := range rows {
		out = append(out, rssFeedToABS(f, base))
	}
	writeJSON(w, http.StatusOK, map[string]any{"feeds": out})
}

// mountFeedRoutes registers the RSS feed reads, opens and close under prefix.
func (h *Handler) mountFeedRoutes(r chi.Router, prefix string) {
	r.Get(prefix+"/feeds", h.handleListRSSFeeds)
	r.Post(prefix+"/feeds/item/{itemId}/open", h.handleOpenItemFeed)
	r.Post(prefix+"/feeds/collection/{collectionId}/open", h.handleOpenCollectionFeed)
	r.Post(prefix+"/feeds/series/{seriesId}/open", h.handleOpenSeriesFeed)
	r.Post(prefix+"/feeds/{id}/close", h.handleCloseFeed)
}

func (h *Handler) handleOpenItemFeed(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.deps.RSSFeedStore == nil || h.deps.AccessResolver == nil {
		http.Error(w, "feed store unavailable", http.StatusServiceUnavailable)
		return
	}
	itemID := chi.URLParam(r, "itemId")
	// A feed serves its book to anyone who has the link, so only the acting
	// administrator may open one: Audiobookshelf allows administrators only,
	// and here that is the primary profile of an admin account. The caller is
	// resolved as the feed's owner, the way resolvePublicFeed resolves it
	// again on every fetch.
	access, actingAdmin, err := h.deps.AccessResolver.ResolveABSOwnerAccess(r.Context(), a.UserID, a.ProfileID)
	if errors.Is(err, ErrOwnerUnavailable) || (err == nil && !actingAdmin) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs feed owner access failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "feed open failed", http.StatusInternalServerError)
		return
	}
	item, err := h.deps.MediaStore.GetAudiobookByID(r.Context(), itemID, access)
	if err != nil || item == nil {
		http.Error(w, "item not found", http.StatusNotFound)
		return
	}
	// A public feed hands its files to any podcast app, so opening one is a
	// download. resolvePublicFeed rechecks the owner on every fetch.
	if err := h.checkDownload(r.Context(), a.UserID); err != nil {
		if downloadRefused(err) {
			http.Error(w, "download not allowed", http.StatusForbidden)
		} else {
			slog.ErrorContext(r.Context(), "abs feed download check failed", "component", "audiobooks", "err", err, "user", a.UserID)
			http.Error(w, "feed open failed", http.StatusInternalServerError)
		}
		return
	}

	var body feedOpenBody
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)

	slug := strings.ToLower(strings.TrimSpace(body.Slug))
	if slug == "" {
		slug = randomSlug()
	} else if !slugRe.MatchString(slug) {
		http.Error(w, "invalid slug", http.StatusBadRequest)
		return
	}

	f := RSSFeed{
		ID:            ulid.Make().String(),
		UserID:        a.UserID,
		ProfileID:     a.ProfileID,
		LibraryItemID: itemID,
		Slug:          slug,
		Minified:      body.Minified,
	}
	if err := h.deps.RSSFeedStore.CreateFeed(r.Context(), f); err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "unique") {
			http.Error(w, "slug taken", http.StatusConflict)
			return
		}
		slog.ErrorContext(r.Context(), "abs feed create failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "feed persist failed", http.StatusInternalServerError)
		return
	}

	persisted, err := h.deps.RSSFeedStore.GetFeed(r.Context(), f.ID)
	if errors.Is(err, ErrNotFound) || err != nil {
		f.CreatedAt = time.Now()
		persisted = f
	}
	writeJSON(w, http.StatusOK, rssFeedToABS(persisted, h.absBaseURL(r)))
}

// feedOwnerAccess resolves the caller as a feed owner: an acting
// administrator who may download, since a feed hands its files to any podcast
// app. On false the response is written.
func (h *Handler) feedOwnerAccess(w http.ResponseWriter, r *http.Request, a ctxAuth) (catalog.AccessFilter, bool) {
	if h.deps.AccessResolver == nil {
		http.Error(w, "feed store unavailable", http.StatusServiceUnavailable)
		return catalog.AccessFilter{}, false
	}
	access, actingAdmin, err := h.deps.AccessResolver.ResolveABSOwnerAccess(r.Context(), a.UserID, a.ProfileID)
	if errors.Is(err, ErrOwnerUnavailable) || (err == nil && !actingAdmin) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return catalog.AccessFilter{}, false
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs feed owner access failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "feed open failed", http.StatusInternalServerError)
		return catalog.AccessFilter{}, false
	}
	if err := h.checkDownload(r.Context(), a.UserID); err != nil {
		if downloadRefused(err) {
			http.Error(w, "download not allowed", http.StatusForbidden)
		} else {
			slog.ErrorContext(r.Context(), "abs feed download check failed", "component", "audiobooks", "err", err, "user", a.UserID)
			http.Error(w, "feed open failed", http.StatusInternalServerError)
		}
		return catalog.AccessFilter{}, false
	}
	return access, true
}

// feedOpenSlug reads the slug a feed-open body asks for, generating one when
// the body names none. On false the response is written.
func feedOpenSlug(w http.ResponseWriter, r *http.Request, body feedOpenBody) (string, bool) {
	slug := strings.ToLower(strings.TrimSpace(body.Slug))
	if slug == "" {
		return randomSlug(), true
	}
	if !slugRe.MatchString(slug) {
		http.Error(w, "invalid slug", http.StatusBadRequest)
		return "", false
	}
	return slug, true
}

// handleOpenCollectionFeed — POST /feeds/collection/{collectionId}/open (admin)
// Opens an RSS feed of a collection's books. The collection must be readable
// by the caller (their own or public); its books are re-checked against the
// owner's access on every fetch.
func (h *Handler) handleOpenCollectionFeed(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.deps.RSSFeedStore == nil || h.deps.CollectionStore == nil {
		http.Error(w, "feed store unavailable", http.StatusServiceUnavailable)
		return
	}
	if _, ok := h.feedOwnerAccess(w, r, a); !ok {
		return
	}
	c, err := h.deps.CollectionStore.GetCollection(r.Context(), chi.URLParam(r, "collectionId"))
	if errors.Is(err, ErrNotFound) || (err == nil && !sameABSPrincipal(a, c.UserID, c.ProfileID) && !c.IsPublic) {
		http.Error(w, "collection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs collection feed get failed", "component", "audiobooks", "err", err)
		http.Error(w, "feed open failed", http.StatusInternalServerError)
		return
	}
	var body feedOpenBody
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	slug, ok := feedOpenSlug(w, r, body)
	if !ok {
		return
	}
	f := RSSFeed{
		ID:           ulid.Make().String(),
		UserID:       a.UserID,
		ProfileID:    a.ProfileID,
		EntityType:   FeedEntityCollection,
		EntityID:     c.ID,
		CollectionID: c.ID,
		Title:        c.Name,
		Slug:         slug,
		Minified:     body.Minified,
	}
	if c.UserID != a.UserID {
		f.CollectionUserID = c.UserID
	}
	if err := h.deps.RSSFeedStore.CreateFeed(r.Context(), f); err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "unique") {
			http.Error(w, "slug taken", http.StatusConflict)
			return
		}
		slog.ErrorContext(r.Context(), "abs collection feed create failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "feed persist failed", http.StatusInternalServerError)
		return
	}
	persisted, err := h.deps.RSSFeedStore.GetFeed(r.Context(), f.ID)
	if err != nil {
		f.CreatedAt = time.Now()
		persisted = f
	}
	writeJSON(w, http.StatusOK, rssFeedToABS(persisted, h.absBaseURL(r)))
}

// handleOpenSeriesFeed — POST /feeds/series/{seriesId}/open (admin)
// Opens an RSS feed of a series' books, re-checked against the owner's access
// on every fetch.
func (h *Handler) handleOpenSeriesFeed(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.deps.RSSFeedStore == nil {
		http.Error(w, "feed store unavailable", http.StatusServiceUnavailable)
		return
	}
	access, ok := h.feedOwnerAccess(w, r, a)
	if !ok {
		return
	}
	seriesID := chi.URLParam(r, "seriesId")
	series, err := h.deps.MediaStore.GetSeriesByName(r.Context(), seriesID, access)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "series not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs series feed lookup failed", "component", "audiobooks", "err", err, "series", seriesID)
		http.Error(w, "feed open failed", http.StatusInternalServerError)
		return
	}
	var body feedOpenBody
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	slug, ok := feedOpenSlug(w, r, body)
	if !ok {
		return
	}
	f := RSSFeed{
		ID:         ulid.Make().String(),
		UserID:     a.UserID,
		ProfileID:  a.ProfileID,
		EntityType: FeedEntitySeries,
		EntityID:   series.ID,
		Title:      series.Name,
		Slug:       slug,
		Minified:   body.Minified,
	}
	h.redirectToCover(w, r, src.cover.PosterPath)
}

// redirectToCover answers with a redirect to a stored poster, as the item
// cover route does, or 404 when it cannot be resolved.
func (h *Handler) redirectToCover(w http.ResponseWriter, r *http.Request, posterPath string) {
	target := posterPath
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		target = ""
		if h.deps.CoverResolver != nil && posterPath != "" {
			target = h.deps.CoverResolver(r.Context(), posterPath, "original")
		}
	}
	if target == "" {
		writeABSStatus(w, http.StatusNotFound)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// handlePublicFeedFile — GET /feed/{slug}/item/{episodeId}/* and Silo's
// earlier /feed/{slug}/file/{ino}: streams one episode's audio file.
func (h *Handler) handlePublicFeedFile(w http.ResponseWriter, r *http.Request) {
	setABSMediaNoStore(w.Header(), absMediaCacheControl)
	f, src, ok := h.resolvePublicFeedSource(w, r, chi.URLParam(r, "slug"), false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "episodeId")
	if id == "" {
		id = chi.URLParam(r, "ino")
	}
	eps := src.episodes(f)
	i := slices.IndexFunc(eps, func(ep feedEpisode) bool { return ep.id == id })
	if i < 0 {
		writeABSStatus(w, http.StatusNotFound)
		return
	}
	mf := eps[i].file
	// The slug is the capability and there is no authenticated caller, so
	// the transfer's subject is the feed's owner.
	attachABSTransfer(r.Context(), f.UserID, f.ProfileID, mf.ID)
	if ct := audioContentType(filepath.Ext(mf.FilePath)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeFile(w, r, fspath.Decode(mf.FilePath))
}

func (h *Handler) checkFeedLocked(w http.ResponseWriter, r *http.Request) bool {
	if h.feedAttempts == nil {
		return true
	}
	retry, locked := h.feedAttempts.IsLocked(r.Context(), "abs_feed:"+clientIP(r))
	if locked {
		w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(retry)))
		writeABSText(w, http.StatusTooManyRequests, "Too many requests, please try again later.")
		return false
	}
	return true
}

// recordFeedMiss counts one failed public feed lookup toward the per-IP
// slug-guessing limit and answers 429 once locked out, else 404. Valid feed
// XML, cover, and episode Range requests are never charged so podcast apps
// downloading multi-part books are not throttled.
func (h *Handler) recordFeedMiss(w http.ResponseWriter, r *http.Request) {
	if h.feedAttempts != nil {
		if retry, ok := h.feedAttempts.Reserve(r.Context(), "abs_feed:"+clientIP(r)); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(retry)))
			writeABSText(w, http.StatusTooManyRequests, "Too many requests, please try again later.")
			return
		}
		slog.ErrorContext(r.Context(), "abs series feed create failed", "component", "audiobooks", "err", err, "user", a.UserID)
		http.Error(w, "feed persist failed", http.StatusInternalServerError)
		return
	}
	persisted, err := h.deps.RSSFeedStore.GetFeed(r.Context(), f.ID)
	if err != nil {
		f.CreatedAt = time.Now()
		persisted = f
	}
	writeJSON(w, http.StatusOK, rssFeedToABS(persisted, h.absBaseURL(r)))
}

func (h *Handler) handleCloseFeed(w http.ResponseWriter, r *http.Request) {
	a, ok := absAuthFrom(r)
	if !ok || a.UserID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.deps.RSSFeedStore == nil {
		http.Error(w, "feed not found", http.StatusNotFound)
		return
	}
	id := chi.URLParam(r, "id")
	f, err := h.deps.RSSFeedStore.GetFeed(r.Context(), id)
	if errors.Is(err, ErrNotFound) || (err == nil && !sameABSPrincipal(a, f.UserID, f.ProfileID)) {
		http.Error(w, "feed not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "abs feed get-for-close failed", "component", "audiobooks", "err", err, "id", id)
		http.Error(w, "feed get failed", http.StatusInternalServerError)
		return
	}
	if err := h.deps.RSSFeedStore.CloseFeed(r.Context(), id); err != nil {
		slog.ErrorContext(r.Context(), "abs feed close failed", "component", "audiobooks", "err", err, "id", id)
		http.Error(w, "feed close failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func randomSlug() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	for i, b := range buf {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf)
}

// handlePublicFeed — GET /feed/{slug}.xml and GET /feed/{slug}.
// Public, no auth. The slug is the capability token.
func (h *Handler) handlePublicFeed(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSuffix(chi.URLParam(r, "slug"), ".xml")
	f, access, ok := h.resolvePublicFeed(w, r, slug)
	if !ok {
		return
	}
	entries, ok := h.publicFeedEntries(w, r, f, access)
	if !ok {
		return
	}
	if len(entries) == 0 {
		http.Error(w, "feed not found", http.StatusNotFound)
		return
	}
	xml := renderFeedXMLEntries(f, entries, h.absBaseURL(r))
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	_, _ = w.Write([]byte(xml))
}

// resolvePublicFeed loads the open feed for slug and its owner's current
// access. The slug grants no access of its own: the feed serves only what its
// stored owner and profile could fetch through the authenticated routes today,
// and only while the owner is the acting administrator and may download. A
// closed or unknown feed, an owner who is not the acting administrator or may
// no longer download, an unavailable owner, and an item the owner can no longer
// see all answer the same 404, so the response does not reveal which applies.
// On false the response is written.
func (h *Handler) resolvePublicFeed(w http.ResponseWriter, r *http.Request, slug string) (RSSFeed, catalog.AccessFilter, bool) {
	ctx := r.Context()
	if h.deps.RSSFeedStore == nil || h.deps.AccessResolver == nil {
		http.Error(w, "feed not found", http.StatusNotFound)
		return RSSFeed{}, catalog.AccessFilter{}, false
	}
	f, err := h.deps.RSSFeedStore.GetFeedBySlug(ctx, slug)
	if errors.Is(err, ErrNotFound) || (err == nil && f.ClosedAt != nil) {
		http.Error(w, "feed not found", http.StatusNotFound)
		return RSSFeed{}, catalog.AccessFilter{}, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "abs public feed get failed", "component", "audiobooks", "err", err, "slug", slug)
		http.Error(w, "feed get failed", http.StatusInternalServerError)
		return RSSFeed{}, catalog.AccessFilter{}, false
	}

	access, actingAdmin, err := h.deps.AccessResolver.ResolveABSOwnerAccess(ctx, f.UserID, f.ProfileID)
	if errors.Is(err, ErrOwnerUnavailable) || (err == nil && !actingAdmin) {
		http.Error(w, "feed not found", http.StatusNotFound)
		return RSSFeed{}, catalog.AccessFilter{}, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "abs public feed owner access failed", "component", "audiobooks", "err", err, "feed", f.ID)
		http.Error(w, "feed get failed", http.StatusInternalServerError)
		return RSSFeed{}, catalog.AccessFilter{}, false
	}
	if err := h.checkDownload(ctx, f.UserID); err != nil {
		if downloadRefused(err) {
			http.Error(w, "feed not found", http.StatusNotFound)
		} else {
			slog.ErrorContext(ctx, "abs public feed owner download check failed", "component", "audiobooks", "err", err, "feed", f.ID)
			http.Error(w, "feed get failed", http.StatusInternalServerError)
		}
		return RSSFeed{}, catalog.AccessFilter{}, false
	}
	return f, access, true
}

// feedEntry is one book a feed publishes, with the files that pass the
// owner's access.
type feedEntry struct {
	Item  *models.MediaItem
	Files []*models.MediaFile
}

// publicFeedEntries returns the books a feed publishes. A collection feed
// lists the collection's books the owner may see, a series feed the series'
// books, and a libraryItem feed its one book. On false the response is
// written.
func (h *Handler) publicFeedEntries(w http.ResponseWriter, r *http.Request, f RSSFeed, access catalog.AccessFilter) ([]feedEntry, bool) {
	ctx := r.Context()
	var items []*models.MediaItem
	switch f.EntityType {
	case FeedEntityCollection:
		if h.deps.CollectionStore == nil {
			http.Error(w, "feed not found", http.StatusNotFound)
			return nil, false
		}
		rows, err := h.deps.CollectionStore.ListCollectionItems(ctx, f.CollectionID)
		if err != nil {
			slog.ErrorContext(ctx, "abs public feed items failed", "component", "audiobooks", "err", err, "feed", f.ID)
			http.Error(w, "feed get failed", http.StatusInternalServerError)
			return nil, false
		}
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.LibraryItemID)
		}
		visible, err := h.deps.MediaStore.GetAudiobooksByIDs(ctx, ids, access)
		if err != nil {
			slog.ErrorContext(ctx, "abs public feed books failed", "component", "audiobooks", "err", err, "feed", f.ID)
			http.Error(w, "feed get failed", http.StatusInternalServerError)
			return nil, false
		}
		for _, id := range ids {
			if item := visible[id]; item != nil {
				items = append(items, item)
			}
		}
	case FeedEntitySeries:
		series, err := h.deps.MediaStore.GetSeriesByName(ctx, f.EntityID, access)
		if errors.Is(err, ErrNotFound) {
			http.Error(w, "feed not found", http.StatusNotFound)
			return nil, false
		}
		if err != nil {
			slog.ErrorContext(ctx, "abs public feed series failed", "component", "audiobooks", "err", err, "feed", f.ID)
			http.Error(w, "feed get failed", http.StatusInternalServerError)
			return nil, false
		}
		items = series.Books
	default:
		item, err := h.deps.MediaStore.GetAudiobookByID(ctx, f.LibraryItemID, access)
		if err != nil {
			slog.ErrorContext(ctx, "abs public feed item failed", "component", "audiobooks", "err", err, "feed", f.ID)
			http.Error(w, "feed get failed", http.StatusInternalServerError)
			return nil, false
		}
		if item == nil {
			http.Error(w, "feed not found", http.StatusNotFound)
			return nil, false
		}
		items = []*models.MediaItem{item}
	}
	out := make([]feedEntry, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		files, err := h.deps.MediaStore.GetMediaFiles(ctx, item.ContentID, access)
		if err != nil {
			slog.ErrorContext(ctx, "abs public feed files failed", "component", "audiobooks", "err", err, "feed", f.ID, "item", item.ContentID)
			http.Error(w, "feed get failed", http.StatusInternalServerError)
			return nil, false
		}
		if len(files) == 0 {
			continue
		}
		out = append(out, feedEntry{Item: item, Files: files})
	}
	return out, true
}

// renderFeedXMLEntries builds a minimal RSS 2.0 + iTunes document for the
// feed's books, one item per file.
func renderFeedXMLEntries(f RSSFeed, entries []feedEntry, baseURL string) string {
	title := f.Title
	if title == "" && len(entries) > 0 {
		title = entries[0].Item.Title
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd">` + "\n")
	b.WriteString("<channel>\n")
	b.WriteString("<title>" + xmlEscape(title) + "</title>\n")
	b.WriteString("<link>" + xmlEscape(baseURL+"/feed/"+f.Slug+".xml") + "</link>\n")
	b.WriteString("<description>silo audiobook feed</description>\n")
	for _, entry := range entries {
		for _, mf := range entry.Files {
			enc := baseURL + "/feed/" + f.Slug + "/file/" + strconv.Itoa(mf.ID)
			b.WriteString("<item>\n")
			b.WriteString("<title>" + xmlEscape(entry.Item.Title) + "</title>\n")
			b.WriteString(`<enclosure url="` + xmlEscape(enc) + `" type="audio/mpeg" length="0"/>` + "\n")
			b.WriteString("<guid>" + xmlEscape(f.Slug+"-"+strconv.Itoa(mf.ID)) + "</guid>\n")
			b.WriteString("</item>\n")
		}
	}
	b.WriteString("</channel>\n")
	b.WriteString("</rss>\n")
	return b.String()
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// handlePublicFeedFile — GET /feed/{slug}/file/{ino}. Streams the media file
// when the feed is open and the ino is one of the files the feed lists, so
// the file passes the owner's current access.
func (h *Handler) handlePublicFeedFile(w http.ResponseWriter, r *http.Request) {
	f, access, ok := h.resolvePublicFeed(w, r, chi.URLParam(r, "slug"))
	if !ok {
		return
	}
	ino, parseErr := strconv.Atoi(chi.URLParam(r, "ino"))
	if parseErr != nil {
		http.Error(w, "invalid ino", http.StatusBadRequest)
		return
	}
	// GetMediaFiles returns nothing for an item the owner can no longer see,
	// which answers like a closed feed.
	entries, ok := h.publicFeedEntries(w, r, f, access)
	if !ok {
		return
	}
	var mf *models.MediaFile
	for _, entry := range entries {
		if idx := slices.IndexFunc(entry.Files, func(file *models.MediaFile) bool { return file.ID == ino }); idx >= 0 {
			mf = entry.Files[idx]
			break
		}
	}
	if mf == nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	// §4.2b: "the RSS feed route must resolve the feed owner". The slug is the
	// capability and there is no authenticated caller, so the subject is the
	// feed's owner rather than whoever fetched it.
	attachABSTransfer(r.Context(), f.UserID, f.ProfileID, mf.ID)
	setABSMediaNoStore(w.Header(), absMediaCacheControl)
	http.ServeFile(w, r, fspath.Decode(mf.FilePath))
}
