package handlers

import (
	"context"

	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// prefetchEmbeddedTextAtStartV3 warms the embedded-subtitle index a session is
// about to read: the first text track's first window, plus every text
// rendition, so a subtitle enabled a few seconds after start is served from
// the index instead of building it inline.
//
// This runs only after both the attempt row and the transport have committed
// (see startPlannedPlaybackV3), so a start that rolls back never warms
// anything. It is the narrowest point holding the committed session id, the
// effective file, the normalized request and the final plan: the start handler
// itself has no session yet, and the first transport commit runs before the
// attempt row that makes the session durable.
//
// Remux and transcode are the routes that pay a server-side subtitle extract;
// a direct play reads its tracks itself. A virtual source resolves per request
// through the relay and has its own warm (warmVirtualSubtitle), while
// file.FilePath here is the provider URL, not something the index can read.
// Bitmap tracks are excluded inside the cache warm, which leaves PGS its own
// progressive page path.
func (h *PlaybackHandler) prefetchEmbeddedTextAtStartV3(ctx context.Context, sessionID string, file *models.MediaFile, req playback.StartRequestV3, result playback.PlannerResultV3) {
	if h == nil || h.SubtitleCache == nil || file == nil || result.Plan == nil || sessionID == "" {
		return
	}
	if result.PlayMethod != playback.PlayRemux && result.PlayMethod != playback.PlayTranscode {
		return
	}
	if isVirtualPlaybackFile(file) {
		return
	}
	refs := embeddedTextPrefetchRefs(file, result.SubtitleTrackIndex)
	if len(refs) == 0 {
		return
	}
	h.SubtitleCache.PrefetchEmbeddedTextAtStart(playback.EmbeddedStartPrefetch{
		SessionID:    sessionID,
		InputPath:    file.FilePath,
		Tracks:       refs,
		StartSeconds: floatOrZeroHandlerV3(req.StartPosition),
		FFmpegPath:   h.playbackConfig().FFmpegPath,
		RequestID:    chimw.GetReqID(ctx),
	})
}

// embeddedTextPrefetchRefs lists the file's embedded text tracks in the order
// the session is most likely to fetch them: the plan's selected embedded track
// first, then the rest in stream order. The plan's subtitle ordinal counts
// downloaded sidecars before embedded tracks, so it is shifted here. Bitmap
// codecs and tracks without a codec are left out; the cache bound applies to
// this list.
func embeddedTextPrefetchRefs(file *models.MediaFile, planSubtitleIndex int) []playback.EmbeddedSubtitleRef {
	if file == nil || len(file.SubtitleTracks) == 0 {
		return nil
	}
	planned := planSubtitleIndex - len(file.ExternalSubtitles)
	refs := make([]playback.EmbeddedSubtitleRef, 0, len(file.SubtitleTracks))
	add := func(ordinal int) {
		ref := playback.EmbeddedSubtitleRefFor(file, ordinal)
		if ref == nil || ref.Codec == "" || playback.NeedsBurnIn(ref.Codec) {
			return
		}
		refs = append(refs, *ref)
	}
	if planned >= 0 && planned < len(file.SubtitleTracks) {
		add(planned)
	}
	for ordinal := range file.SubtitleTracks {
		if ordinal != planned {
			add(ordinal)
		}
	}
	return refs
}
