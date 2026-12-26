package jellycompat

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Silo-Server/silo-server/internal/blobstore"
	"github.com/Silo-Server/silo-server/internal/profileavatar"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// compatUserID formats a pseudo-user id as Jellyfin serializes a Guid in JSON:
// 32 lowercase hex digits without dashes. Clients that validate the shape
// (Seerr's avatar proxy accepts only /^[a-f0-9]{32}$/) reject the dashed form.
// Only user ids take this form; item and server ids keep theirs, because
// clients store those and a format change would orphan the stored copies.
func compatUserID(id uuid.UUID) string {
	return hex.EncodeToString(id[:])
}

// isPseudoUser reports whether raw names id. It accepts the 32-digit form
// Silo now emits and the dashed form it emitted before, which clients that
// signed in earlier still send in routes and queries.
func isPseudoUser(raw string, id uuid.UUID) bool {
	parsed, err := uuid.Parse(strings.TrimSpace(raw))
	return err == nil && parsed == id
}

// pseudoUserOwner is the account and household profile a pseudo-user id was
// derived from (see PseudoUserID).
type pseudoUserOwner struct {
	UserID    int
	ProfileID string
}

// pseudoUserTokenLookup is implemented by session persistence that can find
// the sessions of a pseudo-user id across replicas.
type pseudoUserTokenLookup interface {
	PseudoUserTokens(ctx context.Context, id uuid.UUID, now time.Time, limit int) ([]string, error)
}

// maxUserAvatarBytes bounds the display variant read into memory. Uploads are
// re-encoded to a 256px WebP, a few tens of kilobytes.
const maxUserAvatarBytes = 2 << 20

// userAvatarCacheControl lets clients and proxies keep an avatar briefly.
// Clients that carry the PrimaryImageTag in the URL pick up a new upload at
// once; the rest within the hour.
const userAvatarCacheControl = "public, max-age=3600"

// A pseudo-user maps to a household profile. Its avatar is either a
// bundled PNG from the frontend or an upload from the private store.
type compatUserAvatars struct {
	owners  *SessionStore
	stores  userstore.UserStoreProvider
	blobs   blobstore.Store
	presets fs.FS
}

func newCompatUserAvatars(owners *SessionStore, stores userstore.UserStoreProvider, blobs blobstore.Store, presets fs.FS) *compatUserAvatars {
	if stores == nil || (blobs == nil && presets == nil) {
		return nil
	}
	return &compatUserAvatars{owners: owners, stores: stores, blobs: blobs, presets: presets}
}

func (a *compatUserAvatars) presetPath(profile *userstore.Profile) string {
	if a.presets == nil {
		return ""
	}
	ref := profileavatar.Reference(profile.ID, profile.Avatar)
	return strings.TrimPrefix(profileavatar.PresetURL(ref), "/")
}

// primaryImageTag returns the PrimaryImageTag for a profile, or "" when it has
// no avatar this listener serves. The tag changes with the profile row, so a
// new upload under the same blob key still busts client caches.
func (a *compatUserAvatars) primaryImageTag(profile *userstore.Profile) string {
	if a == nil || profile == nil {
		return ""
	}
	if preset := a.presetPath(profile); preset != "" {
		return tagValue("user-avatar:" + preset)
	}
	key, ok := userstore.UploadedAvatarDisplayKey(profile.Avatar)
	if !ok || a.blobs == nil {
		return ""
	}
	return tagValue("user-avatar:" + key + ":" + profile.UpdatedAt)
}

// errNoUserAvatar reports a pseudo-user with no servable avatar: unknown id,
// deleted profile, or no image.
var errNoUserAvatar = errors.New("user avatar not found")

// userAvatarRef names either an uploaded display key or a bundled preset.
type userAvatarRef struct {
	preset string
	key    string
	tag    string
}

type userAvatarImage struct {
	data        []byte
	contentType string
	modTime     time.Time
}

func (a *compatUserAvatars) load(ctx context.Context, id uuid.UUID) (userAvatarImage, error) {
	var none userAvatarImage
	if a == nil || a.owners == nil {
		return none, errNoUserAvatar
	}
	owner, err := a.owners.PseudoUserOwner(ctx, id)
	if errors.Is(err, ErrSessionNotFound) {
		return none, errNoUserAvatar
	}
	if err != nil {
		return none, err
	}
	store, err := a.stores.ForUser(ctx, owner.UserID)
	if err != nil {
		return none, fmt.Errorf("open user store: %w", err)
	}
	profile, err := store.GetProfile(ctx, owner.ProfileID)
	if err != nil {
		return none, fmt.Errorf("load profile: %w", err)
	}
	if profile == nil {
		return none, errNoUserAvatar
	}
	if preset := a.presetPath(profile); preset != "" {
		return userAvatarRef{preset: preset, tag: a.primaryImageTag(profile)}, nil
	}
	key, ok := userstore.UploadedAvatarDisplayKey(profile.Avatar)
	if !ok || a.blobs == nil {
		return none, errNoUserAvatar
	}
	return userAvatarRef{key: key, tag: a.primaryImageTag(profile)}, nil
}

// read loads the image selected by resolve.
func (a *compatUserAvatars) read(ctx context.Context, ref userAvatarRef) (userAvatarImage, error) {
	var none userAvatarImage
	if ref.preset != "" {
		data, err := fs.ReadFile(a.presets, ref.preset)
		if errors.Is(err, fs.ErrNotExist) {
			return none, errNoUserAvatar
		}
		return userAvatarImage{data: data, contentType: "image/png"}, err
	}
	key := ref.key
	body, info, err := a.blobs.Get(ctx, key)
	if errors.Is(err, blobstore.ErrNotFound) {
		return none, errNoUserAvatar
	}
	if err != nil {
		return none, fmt.Errorf("read avatar: %w", err)
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, maxUserAvatarBytes+1))
	if err != nil {
		return none, fmt.Errorf("read avatar: %w", err)
	}
	if len(data) > maxUserAvatarBytes {
		return none, fmt.Errorf("avatar %s exceeds %d bytes", key, maxUserAvatarBytes)
	}
	contentType := mime.TypeByExtension(path.Ext(key))
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	return userAvatarImage{data: data, contentType: contentType, modTime: info.ModTime}, nil
}

// HandleUserImage serves a Jellyfin user's avatar.
//
// Jellyfin user-image GETs are anonymous: clients fetch avatars through plain
// image loaders that carry no auth, and Seerr's avatar proxy fetches
// /UserImage?UserId= server-side. The pseudo-user id is resolved through the
// compat session rows, so any replica can answer. A user without an
// avatar answers 404, which clients and Seerr treat as "draw the default".
func (h *ImagesHandler) HandleUserImage(w http.ResponseWriter, r *http.Request) {
	raw := chiURLParam(r, "id")
	if raw == "" {
		// The modern /UserImage route carries the id as a query parameter.
		raw = newCaseInsensitiveQuery(r.URL.Query()).Get("userId")
	}
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil {
		writeError(w, http.StatusNotFound, "NotFound", "User image not found")
		return
	}
	image, err := h.userAvatars.load(r.Context(), id)
	if errors.Is(err, errNoUserAvatar) {
		writeError(w, http.StatusNotFound, "NotFound", "User image not found")
		return
	}
	slog.WarnContext(r.Context(), "jellycompat user avatar load failed", "error", err)
	writeError(w, http.StatusServiceUnavailable, "ServiceUnavailable", "User image unavailable")
}

// serveUserAvatar answers HandleUserImage for the avatar ref names.
func (h *ImagesHandler) serveUserAvatar(w http.ResponseWriter, r *http.Request, ref userAvatarRef) {
	cacheControl := userAvatarRevalidate
	if ref.preset == "" && ref.tag != "" && ref.tag == compatImageRequestTag(r) {
		cacheControl = artworkkey.ResponseCacheControl(ref.key, time.Time{}, h.clock())
	}
	// A versioned key never changes its bytes, so its revision is a strong
	// ETag and a revalidation that lists it needs no storage read. A request
	// with another precondition, which RFC 9110 evaluates first, goes through
	// http.ServeContent after the read like any other.
	var etag string
	if parts, ok := artworkkey.ParseAvatarKey(ref.key); ok && parts.Revision != "" {
		etag = `"` + parts.Revision + `"`
		if r.Header.Get("If-Match") == "" && r.Header.Get("If-Unmodified-Since") == "" &&
			ifNoneMatchLists(r.Header.Get("If-None-Match"), etag) {
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", cacheControl)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	image, err := h.userAvatars.read(r.Context(), ref)
	if err != nil {
		slog.WarnContext(r.Context(), "jellycompat user avatar load failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "ServiceUnavailable", "User image unavailable")
		return
	}
	w.Header().Set("Content-Type", image.contentType)
	w.Header().Set("Cache-Control", userAvatarCacheControl)
	http.ServeContent(w, r, "", image.modTime, bytes.NewReader(image.data))
}
