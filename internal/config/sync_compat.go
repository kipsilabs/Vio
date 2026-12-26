package config

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Silo-Server/silo-server/internal/playback"
)

// Shared upstream server-setting keys and helpers adopted by the sync branch.
const (
	PlaybackTranscodePresetSettingKey = "playback.transcode_preset"
	DefaultPlaybackTranscodePreset    = playback.TranscodePresetBalanced
	MetadataSavedLanguagesSettingKey  = "metadata.saved_languages"
	MetadataSavedLanguagesAll         = "all"
	StreamSigningKeysSettingKey       = "auth.stream_signing_keys"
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
