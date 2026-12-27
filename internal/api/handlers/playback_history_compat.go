package handlers

import (
	"strings"

	"github.com/Silo-Server/silo-server/internal/playback"
)

const (
	legacyPlayMethodDirect = "direct_play"
	legacyPlayMethodRemux  = "direct_stream"
	insightsUnknownKey     = "unknown"
)

// canonicalPlayMethod folds recorded play method spellings to direct, remux or transcode.
func canonicalPlayMethod(method string) string {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case string(playback.PlayDirect), legacyPlayMethodDirect:
		return string(playback.PlayDirect)
	case string(playback.PlayRemux), legacyPlayMethodRemux:
		return string(playback.PlayRemux)
	case string(playback.PlayTranscode):
		return string(playback.PlayTranscode)
	default:
		return ""
	}
}
