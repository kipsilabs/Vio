package handlers

import (
	"context"
	"strings"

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
// a direct play reads its tracks itself. A virtual source is warmed only when
// this start already holds the resolved stream: an API-local transport is
// reading it through the relay, so the warm reads those same bytes without
// resolving the provider again (see virtualStartPrefetchInputV3). A transcode
// executed on a node has no local stream in hand and is skipped rather than
// spending a provider round-trip on the start path; the stream handler's own
// warm covers its later window misses. Bitmap tracks are excluded inside the
// cache warm, which leaves PGS its own progressive page path.
func (h *PlaybackHandler) prefetchEmbeddedTextAtStartV3(ctx context.Context, sessionID string, file *models.MediaFile, req playback.StartRequestV3, result playback.PlannerResultV3) {
	if h == nil || h.SubtitleCache == nil || file == nil || result.Plan == nil || sessionID == "" {
		return
	}
	if result.PlayMethod != playback.PlayRemux && result.PlayMethod != playback.PlayTranscode {
		return
	}
	inputPath := file.FilePath
	var cacheIdentity func(track playback.EmbeddedSubtitleRef) string
	if isVirtualPlaybackFile(file) {
		// The serve path keys a virtual track by the session's bound candidate,
		// not by the relay URL (which rotates per registration), so the warm
		// must use that same identity to keep the window a later request asks
		// for. Read the committed session binding rather than re-deriving it
		// from the plan; the two are written together at transport commit.
		if h.sessionMgr == nil {
			return
		}
		live, err := h.sessionMgr.GetSession(sessionID)
		if err != nil || live == nil || strings.TrimSpace(live.VirtualSourceURI) == "" {
			return
		}
		inputPath = h.virtualStartPrefetchInputV3(sessionID)
		if inputPath == "" {
			return
		}
		cacheIdentity = func(track playback.EmbeddedSubtitleRef) string {
			return virtualSubtitleCacheIdentity(file, live.VirtualSourceURI, track.Ordinal)
		}
	}
	refs := embeddedTextPrefetchRefs(file, result.SubtitleTrackIndex)
	if len(refs) == 0 {
		return
	}
	h.SubtitleCache.PrefetchEmbeddedTextAtStart(playback.EmbeddedStartPrefetch{
		SessionID:     sessionID,
		InputPath:     inputPath,
		Tracks:        refs,
		CacheIdentity: cacheIdentity,
		StartSeconds:  floatOrZeroHandlerV3(req.StartPosition),
		FFmpegPath:    h.playbackConfig().FFmpegPath,
		RequestID:     chimw.GetReqID(ctx),
	})
}

// virtualStartPrefetchInputV3 returns the relay URL this session's running
// API-local transport is already reading, or "" when there is none.
//
// The start resolved the virtual candidate once, registered the bytes with the
// relay, and started the transport on that registration. A later subtitle
// request resolves the same candidate to the relay's content-key reuse, so an
// index the warm builds on this URL is the index that request reads. Resolving
// here instead would be a second provider round-trip on the start path, and the
// warm exists to remove the cold index build, not to add that.
//
// A transcode executed on a node has no local transcode session, and a
// transport that is not running has no stream to read; both return "" and the
// warm is skipped. Best-effort throughout: a transport that stops after the
// kick simply fails the warm, leaving the request path as it was.
func (h *PlaybackHandler) virtualStartPrefetchInputV3(sessionID string) string {
	if h == nil || h.tm == nil || sessionID == "" {
		return ""
	}
	ts := h.tm.GetTranscodeSession(sessionID)
	if ts == nil || !ts.IsRunning() {
		return ""
	}
	input := strings.TrimSpace(ts.Opts().InputPath)
	if input == "" || strings.HasPrefix(strings.ToLower(input), virtualPlaybackPrefix) {
		return ""
	}
	return input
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
