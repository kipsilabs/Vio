package playback

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/Silo-Server/silo-server/internal/models"
)

// VirtualSubtitleCacheIdentity derives the cache identity for a virtual row's
// extracted subtitle artifact, folding in the probed subtitle inventory token.
func VirtualSubtitleCacheIdentity(fileID int, virtualSourceURI string, trackIndex int, inventory ...string) string {
	pinned := ""
	if parsed, err := url.Parse(strings.TrimSpace(virtualSourceURI)); err == nil {
		pinned = strings.TrimSpace(parsed.Query().Get("result"))
	}
	inv := ""
	if len(inventory) > 0 {
		inv = inventory[0]
	}
	if inv != "" {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%d|%s", fileID, pinned, trackIndex, inv)))
		return hex.EncodeToString(sum[:12])
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%d", fileID, pinned, trackIndex)))
	return fmt.Sprintf("%x", sum[:12])
}

// SubtitleInventoryToken is a stable token for one row's probed subtitle
// inventory.
func SubtitleInventoryToken(tracks []models.SubtitleTrack) string {
	if len(tracks) == 0 {
		return "none" //nolint:goconst // Conditional-playback sentinel; other "none" literals in this package mean different values
	}
	var b strings.Builder
	for _, track := range tracks {
		b.WriteString(strconv.Itoa(track.Index))
		b.WriteByte(':')
		b.WriteString(strings.ToLower(strings.TrimSpace(track.Codec)))
		b.WriteByte(':')
		b.WriteString(strings.ToLower(strings.TrimSpace(track.Language)))
		if track.Forced {
			b.WriteString(":forced")
		}
		if track.HearingImpaired {
			b.WriteString(":hi")
		}
		b.WriteByte('|')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// CodecCarriesDolbyVisionV3 reports whether a video bitstream codec can carry
// a Dolby Vision RPU.
func CodecCarriesDolbyVisionV3(codec string) bool {
	switch normalizeCodecV3(codec) {
	case "h264", "mpeg2video", "mpeg2", "vp9", "vc1", "mpeg4":
		return false
	default:
		return true
	}
}
