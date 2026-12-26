package config

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Silo-Server/silo-server/internal/playback"
)

// Fork-owned artwork root defaults retained from edge.
const (
	DefaultArtworkLocalPath        = "/var/lib/vio/artwork"
	legacyDefaultArtworkLocalPath  = "/var/lib/silo/artwork"
	artworkIdentitySettingKey      = "artwork.storage_identity"
	artworkLocalRootIdentityPrefix = "local|"
)

func artworkLocalPath(stored map[string]string) string {
	if path := strings.TrimSpace(stored["artwork.local_path"]); path != "" {
		return path
	}
	if root, ok := artworkLocalRootFromIdentity(stored[artworkIdentitySettingKey]); ok {
		return root
	}
	if strings.TrimSpace(stored[artworkIdentitySettingKey]) != "" {
		return legacyDefaultArtworkLocalPath
	}
	return DefaultArtworkLocalPath
}

func artworkLocalRootFromIdentity(identity string) (string, bool) {
	root, ok := strings.CutPrefix(strings.TrimSpace(identity), artworkLocalRootIdentityPrefix)
	if !ok || !filepath.IsAbs(root) {
		return "", false
	}
	return filepath.Clean(root), true
}

// Shared upstream server-setting keys and helpers adopted by the sync branch.
const (
	PlaybackTranscodePresetSettingKey = "playback.transcode_preset"
	DefaultPlaybackTranscodePreset    = playback.TranscodePresetBalanced
	MetadataSavedLanguagesSettingKey  = "metadata.saved_languages"
	MetadataSavedLanguagesAll         = "all"
)

func PlaybackTranscodePreset(raw string) string {
	return playback.NormalizeTranscodePreset(raw)
}

func parseSettingBool(key, value string) (bool, error) {
	parsed, err := strconv.ParseBool(strings.ToLower(value))
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", key)
	}
	return parsed, nil
}
