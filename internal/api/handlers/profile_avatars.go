package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/artworkurl"
	"github.com/Silo-Server/silo-server/internal/blobstore"
	"github.com/Silo-Server/silo-server/internal/imageutil"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

const (
	profileAvatarPresetPrefix = "preset:"
	profileAvatarUploadPrefix = userstore.AvatarUploadPrefix
	profileAvatarMaxFileSize  = 10 << 20
)

func normalizePresetAvatarReference(profileID, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}
	if strings.HasPrefix(value, profileAvatarUploadPrefix) {
		return "", fmt.Errorf("custom upload avatar references are not allowed in JSON profile updates")
	}
	value = profileavatar.Reference(profileID, value)
	if profileavatar.PresetURL(value) == "" {
		return "", fmt.Errorf("unknown avatar preset")
	}
	return value, nil
}

func isKnownPresetAvatarID(id string) bool {
	if _, ok := legacyProfileAvatarIDs[id]; ok {
		return true
	}
	_, _, ok := parseDiceBearPresetID(id)
	return ok
}

func isUploadedAvatarRef(ref string) bool {
	return userstore.IsUploadedAvatarRef(ref)
}

func avatarRefReplacesUpload(currentRef, nextRef string) bool {
	return isUploadedAvatarRef(currentRef) && strings.TrimSpace(currentRef) != strings.TrimSpace(nextRef)
}

func resolveProfileAvatar(ctx context.Context, store profileAvatarStore, ttl time.Duration, ref string, resolvers ...artworkurl.Resolver) (source string, url string) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "none", ""
	}
	if strings.HasPrefix(trimmed, profileAvatarPresetPrefix) {
		presetID := strings.TrimPrefix(trimmed, profileAvatarPresetPrefix)
		if !isKnownPresetAvatarID(presetID) {
			return "none", ""
		}
		return "preset", bundledProfileAvatarURL(presetID)
	}
	if strings.HasPrefix(trimmed, profileAvatarUploadPrefix) {
		if store == nil {
			return "upload", ""
		}
		displayKey := uploadedAvatarDisplayKey(strings.TrimPrefix(trimmed, profileAvatarUploadPrefix))
		presignTTL := ttl
		if presignTTL <= 0 {
			presignTTL = 15 * time.Minute
		}
		if direct, ok := store.(blobstore.DirectURLer); ok {
			if resolved, _, err := direct.DirectURL(ctx, displayKey, presignTTL, 0); err == nil && resolved != "" {
				return "upload", resolved
			}
			return "upload", ""
		}
		if len(resolvers) > 0 && resolvers[0] != nil {
			if resolved, ok := artworkurl.ResolveURLFor(ctx, resolvers[0], displayKey, presignTTL); ok {
				return "upload", resolved.URL
			}
		}
		return "upload", ""
	}
	if isKnownPresetAvatarID(trimmed) {
		return "preset", bundledProfileAvatarURL(trimmed)
	}
	return "none", ""
}

func bundledProfileAvatarURL(id string) string {
	if style, seed, ok := parseDiceBearPresetID(id); ok {
		return diceBearAvatarURL(style, seed)
	}
	return "/profile-avatars/" + id + ".svg"
}

func parseDiceBearPresetID(id string) (style string, seed string, ok bool) {
	parts := strings.Split(id, ":")
	if len(parts) != 3 || parts[0] != "dicebear" {
		return "", "", false
	}
	style = strings.TrimSpace(parts[1])
	seed = strings.TrimSpace(parts[2])
	if _, supported := supportedDiceBearAvatarStyles[style]; !supported {
		return "", "", false
	}
	if !isSafeAvatarSeed(seed) {
		return "", "", false
	}
	return style, seed, true
}

func isSafeAvatarSeed(seed string) bool {
	if seed == "" || len(seed) > 64 {
		return false
	}
	for _, char := range seed {
		switch {
		case char >= 'a' && char <= 'z':
		case char >= 'A' && char <= 'Z':
		case char >= '0' && char <= '9':
		case char == '-':
		default:
			return false
		}
	}
	return true
}

func diceBearAvatarURL(style string, seed string) string {
	query := url.Values{}
	query.Set("seed", seed)
	query.Set("size", "128")
	query.Set("radius", "24")
	query.Set("backgroundType", "gradientLinear")
	return "https://api.dicebear.com/9.x/" + style + "/svg?" + query.Encode()
}

func profileAvatarPrefix(userID int, profileID string) string {
	return fmt.Sprintf("profile-avatars/%d/%s", userID, profileID)
}

func uploadedAvatarOriginalKey(userID int, profileID string) string {
	return profileAvatarPrefix(userID, profileID) + "/original.webp"
}

func uploadedAvatarDisplayKey(originalKey string) string {
	return userstore.AvatarDisplayKey(originalKey)
}

func deleteUploadedAvatarObjects(ctx context.Context, store profileAvatarStore, userID int, profileID string) error {
	if store == nil {
		return nil
	}
	_, err := store.DeletePrefix(ctx, profileAvatarPrefix(userID, profileID)+"/")
	return err
}

func (h *ProfileHandler) HandleUploadAvatar(w http.ResponseWriter, r *http.Request) {
	userID := apimw.GetUserID(r.Context())
	if userID == 0 {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}
	if h.AvatarStore == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Avatar upload storage is not configured")
		return
	}

	profileID := chi.URLParam(r, "id")
	if profileID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "Profile ID is required")
		return
	}

	store, err := h.storeProvider.ForUser(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "Failed to access user store")
		return
	}
	profile, err := store.GetProfile(r.Context(), profileID)
	if err != nil || profile == nil {
		writeError(w, http.StatusNotFound, "not_found", "Profile not found")
		return
	}

	if err := r.ParseMultipartForm(profileAvatarMaxFileSize); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "Invalid multipart form")
		return
	}

	file, header, err := r.FormFile("avatar")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "Missing avatar file")
		return
	}
	defer func() { _ = file.Close() }()

	view, err := h.UploadAvatar(r.Context(), ProfileAvatarUpload{
		UserID: userID, ProfileID: profileID, ContentType: header.Header.Get("Content-Type"), File: file,
	})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// ProfileAvatarUpload is an avatar upload with its multipart part already
// extracted and its caller already reduced to an identity.
type ProfileAvatarUpload struct {
	UserID    int
	ProfileID string
	// ActiveProfileID is the profile the caller acts as ("" when none).
	ActiveProfileID string
	// VerifyProfile confirms a PIN-locked primary profile is verified for
	// this request; it returns access.ErrProfileUnverified when it is not.
	VerifyProfile func(profile *userstore.Profile) error
	// AccountAdmin marks a server administrator managing this account's
	// household through the admin API (the caller already passed the acting
	// admin check and the Owner rules); it replaces the household-manager
	// check.
	AccountAdmin bool
	// ContentType is the part's declared media type; JPEG, PNG and WebP are
	// accepted.
	ContentType string
	File        io.Reader
	// SourceSHA256 is the lower-case hex SHA-256 of the picture's file as it
	// was first uploaded, which a device copying a picture from another
	// server sends; "" stores the hash of the bytes received.
	SourceSHA256 string
}

// ProfileAvatarDeleteCommand is an avatar removal with its caller already
// reduced to an identity. The caller fields mean what they do on
// ProfileAvatarUpload.
type ProfileAvatarDeleteCommand struct {
	UserID          int
	ProfileID       string
	ActiveProfileID string
	VerifyProfile   func(profile *userstore.Profile) error
	AccountAdmin    bool
}

// authorizeAvatarWrite applies the profile edit's household rule to an avatar
// write: the household manager, or a server administrator through the admin
// API, may change any profile's avatar, and any other caller only the avatar
// of the profile it acts as. As with CreateProfile's first profile, a caller
// acting as no profile may change the avatar of an account's only profile:
// there is no other member to protect, and the web app uploads a new first
// profile's picture before it selects that profile.
func authorizeAvatarWrite(
	ctx context.Context,
	store userstore.UserStore,
	accountAdmin bool,
	activeProfileID, profileID string,
	verify func(*userstore.Profile) error,
) error {
	if activeProfileID != "" && activeProfileID == profileID {
		return nil
	}
	if activeProfileID == "" && !accountAdmin {
		profiles, err := store.ListProfiles(ctx)
		if err != nil {
			return apiError(http.StatusInternalServerError, "internal_error", "Failed to list profiles")
		}
		if len(profiles) == 1 && profiles[0].ID == profileID {
			return nil
		}
	}
	canManage, _, err := manageHouseholdAs(ctx, store, accountAdmin, activeProfileID, verify)
	if err != nil {
		return profileManagementError(err)
	}
	if !canManage {
		return apiError(http.StatusForbidden, "forbidden", "You can only change the active profile's avatar")
	}
	return nil
}

// UploadAvatar stores a profile's uploaded avatar: the store guard, the
// profile lookup, the household check (authorizeAvatarWrite), the media-type
// and size checks, the resized variants, the object writes and the profile
// reference. uploadProfileAvatar and uploadAdminUserProfileAvatar call it; a
// failure is an *APIError carrying the v1 status, code and message. The
// caller must have checked that the upload store is configured
// (AvatarUploadEnabled) so a missing store is a 503 rather than a bug.
func (h *ProfileHandler) UploadAvatar(ctx context.Context, up ProfileAvatarUpload) (ProfileView, error) {
	var none ProfileView
	if h.AvatarStore == nil {
		return none, apiError(http.StatusServiceUnavailable, "unavailable", "Avatar upload storage is not configured")
	}
	userID, profileID := up.UserID, up.ProfileID
	store, err := h.storeProvider.ForUser(ctx, userID)
	if err != nil {
		return none, apiError(http.StatusInternalServerError, "internal_error", "Failed to access user store")
	}
	profile, err := store.GetProfile(ctx, profileID)
	if err != nil || profile == nil {
		return none, apiError(http.StatusNotFound, "not_found", "Profile not found")
	}
	if err := authorizeAvatarWrite(ctx, store, up.AccountAdmin, up.ActiveProfileID, profileID, up.VerifyProfile); err != nil {
		return none, err
	}

	if posterExtension(up.ContentType) == "" {
		return none, apiError(http.StatusBadRequest, "bad_request", "Unsupported image type; use JPEG, PNG, or WebP")
	}

	data, err := io.ReadAll(io.LimitReader(up.File, profileAvatarMaxFileSize+1))
	if err != nil {
		return none, apiError(http.StatusInternalServerError, "internal_error", "Failed to read upload")
	}
	if len(data) > profileAvatarMaxFileSize {
		return none, apiError(http.StatusRequestEntityTooLarge, "too_large", "Avatar must be under 10 MB")
	}

	result, err := imageutil.GenerateSquareVariants(data, []int{256})
	if err != nil {
		return none, apiError(http.StatusBadRequest, "bad_request", "Invalid image file")
	}

	originalKey := uploadedAvatarOriginalKey(userID, profileID)
	for _, variant := range result.Variants {
		key := profileAvatarPrefix(userID, profileID) + "/" + variant.Key + result.Ext
		if err := h.AvatarStore.Put(ctx, key, variant.Data); err != nil {
			return none, apiError(http.StatusInternalServerError, "internal_error", "Failed to store avatar")
		}
	}

	sourceHash := up.SourceSHA256
	if sourceHash == "" {
		sum := sha256.Sum256(data)
		sourceHash = hex.EncodeToString(sum[:])
	}
	err = h.Avatars.WithUploadLock(ctx, userID, store, func(ctx context.Context, held *profileavatar.Held) error {
		locked, err := held.Store().GetProfile(ctx, profileID)
		if err != nil || locked == nil {
			return apiError(http.StatusNotFound, "not_found", "Profile not found")
		}
		displaced := locked.Avatar
		if err := held.Publish(ctx, profileID, revision, displaced, result.Variants); err != nil {
			return avatarError(err, apiError(http.StatusInternalServerError, "internal_error", "Failed to store avatar"))
		}
		ref := profileAvatarUploadPrefix + artworkkey.AvatarKey(userID, profileID, revision, "original")
		if err := held.WriteRefWithSource(ctx, profileID, ref, &sourceHash); err != nil {
			return avatarError(err, apiError(http.StatusInternalServerError, "internal_error", "Failed to save avatar"))
		}
		held.Settle(ctx, profileID, displaced)
		return nil
	})
	if err != nil {
		return none, avatarError(err, apiError(http.StatusInternalServerError, "internal_error", "Failed to store avatar"))
	}

	updatedProfile, err := store.GetProfile(ctx, profileID)
	if err != nil || updatedProfile == nil {
		return none, apiError(http.StatusInternalServerError, "internal_error", "Failed to retrieve updated profile")
	}
	return h.toProfileResponse(ctx, store, *updatedProfile), nil
}

func (h *ProfileHandler) HandleDeleteAvatar(w http.ResponseWriter, r *http.Request) {
	userID := apimw.GetUserID(r.Context())
	if userID == 0 {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	profileID := chi.URLParam(r, "id")
	if profileID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "Profile ID is required")
		return
	}

	view, err := h.DeleteAvatar(r.Context(), userID, profileID)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// DeleteAvatar clears a profile's uploaded avatar (a preset reference is
// left alone) and removes its objects, under the account's avatar lock, after
// the household check (authorizeAvatarWrite). deleteProfileAvatar and
// deleteAdminUserProfileAvatar call it; a failure is an *APIError carrying
// the v1 status, code and message.
func (h *ProfileHandler) DeleteAvatar(ctx context.Context, cmd ProfileAvatarDeleteCommand) (ProfileView, error) {
	var none ProfileView
	userID, profileID := cmd.UserID, cmd.ProfileID
	store, err := h.storeProvider.ForUser(ctx, userID)
	if err != nil {
		return none, apiError(http.StatusInternalServerError, "internal_error", "Failed to access user store")
	}
	profile, err := store.GetProfile(ctx, profileID)
	if err != nil || profile == nil {
		return none, apiError(http.StatusNotFound, "not_found", "Profile not found")
	}
	if err := authorizeAvatarWrite(ctx, store, cmd.AccountAdmin, cmd.ActiveProfileID, profileID, cmd.VerifyProfile); err != nil {
		return none, err
	}

	if isUploadedAvatarRef(profile.Avatar) {
		emptyRef := ""
		if err := store.UpdateProfile(ctx, profileID, userstore.UpdateProfileInput{Avatar: &emptyRef}); err != nil {
			return none, apiError(http.StatusInternalServerError, "internal_error", "Failed to clear avatar")
		}
		_ = deleteUploadedAvatarObjects(ctx, h.AvatarStore, userID, profileID)
	}

	updatedProfile, err := store.GetProfile(ctx, profileID)
	if err != nil || updatedProfile == nil {
		return none, apiError(http.StatusInternalServerError, "internal_error", "Failed to retrieve updated profile")
	}
	return h.toProfileResponse(ctx, store, *updatedProfile), nil
}

// profileAvatarSourceSHA256 returns the source hash of the profile's uploaded
// avatar, "" when the avatar is not an upload. An upload stored before the
// server kept hashes has none: the hash of its stored original stands in,
// computed the first time it is asked for and kept, so every later answer
// and every server the picture is copied to names it the same way. A store
// that keeps no hashes gets the computed one each time.
func (h *ProfileHandler) profileAvatarSourceSHA256(ctx context.Context, store userstore.UserStore, profile userstore.Profile) (string, error) {
	if !userstore.IsUploadedAvatarRef(profile.Avatar) {
		return "", nil
	}
	if profile.AvatarSourceSHA256 != "" {
		return profile.AvatarSourceSHA256, nil
	}
	if !h.Avatars.Enabled() {
		return "", errors.New("avatar upload storage is not configured")
	}
	sum, err := h.Avatars.StoredHash(ctx, profile.Avatar)
	if err != nil {
		return "", fmt.Errorf("reading avatar of profile %s: %w", profile.ID, err)
	}
	recorder, ok := store.(userstore.ProfileAvatarHashRecorder)
	if !ok {
		return sum, nil
	}
	recorded, err := recorder.RecordProfileAvatarSourceSHA256(ctx, profile.ID, profile.Avatar, sum)
	if err != nil {
		return "", err
	}
	if recorded {
		return sum, nil
	}
	// Nothing was written: the picture changed, another request recorded a
	// hash first, or the store behind a decorator keeps no hashes. Answer
	// with what the profile holds now, and with the computed hash when it
	// still shows this picture with none recorded.
	current, err := store.GetProfile(ctx, profile.ID)
	if err != nil {
		return "", err
	}
	if current == nil {
		return "", fmt.Errorf("profile %s not found", profile.ID)
	}
	if current.AvatarSourceSHA256 == "" && current.Avatar == profile.Avatar {
		return sum, nil
	}
	return current.AvatarSourceSHA256, nil
}
