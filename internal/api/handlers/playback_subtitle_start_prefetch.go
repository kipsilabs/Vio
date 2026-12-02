package handlers

import (
	"context"
	"strings"

	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// prefetchEmbeddedTextAtStartV3 warms the embedded-subtitle index a session is
// about to read: the text tracks' playhead windows, so a subtitle enabled a few
// seconds after start is served from the cache instead of building the index
// inline.
//
// This runs only after both the attempt row and the transport have committed
// (see startPlannedPlaybackV3), so a start that rolls back never warms
// anything. It is the narrowest point holding the committed session id, the
// effective file, the normalized request and the final plan: the start handler
// itself has no session yet, and the first transport commit runs before the
// attempt row that makes the session durable.
//
// Remux and transcode are the routes that pay a server-side subtitle extract;
// a direct play reads its tracks itself. A virtual source resolves to one relay
// registration on the warm's own goroutine, holds it for every track, and
// releases it when the warm finishes. That registration is independent of both
// the start request and the transport: a transcode executed on a node has no
// local stream, and a start that already holds an API-local transport registers
// the same content key, so the relay reuses that entry instead of opening a
// second upstream. Bitmap tracks are excluded inside the cache warm, which
// leaves PGS its own progressive page path.
func (h *PlaybackHandler) prefetchEmbeddedTextAtStartV3(ctx context.Context, sessionID string, file *models.MediaFile, req playback.StartRequestV3, result playback.PlannerResultV3) <-chan struct{} {
	if h == nil || h.SubtitleCache == nil || file == nil || result.Plan == nil || sessionID == "" {
		return closedStartPrefetch()
	}
	if result.PlayMethod != playback.PlayRemux && result.PlayMethod != playback.PlayTranscode {
		return closedStartPrefetch()
	}
	refs := embeddedTextPrefetchRefs(file, result.SubtitleTrackIndex)
	if len(refs) == 0 {
		// Nothing the session could turn on. The live probe is not worth a
		// provider read when the row advertises no text track at all.
		return closedStartPrefetch()
	}
	if isVirtualPlaybackFile(file) {
		return h.prefetchVirtualTextAtStartV3(ctx, sessionID, file, req, result, refs)
	}
	return h.SubtitleCache.PrefetchEmbeddedTextAtStart(playback.EmbeddedStartPrefetch{
		SessionID:    sessionID,
		InputPath:    file.FilePath,
		Tracks:       refs,
		StartSeconds: floatOrZeroHandlerV3(req.StartPosition),
		FFmpegPath:   h.playbackConfig().FFmpegPath,
		RequestID:    chimw.GetReqID(ctx),
	})
}

// prefetchVirtualTextAtStartV3 hands the cache a virtual warm whose
// registration, live layout and cache identity all come from this committed
// session.
//
// The resolve closure runs once on the warm goroutine, never on the start
// request. It uses the relay's ordinary (reusing) registration, so a transport
// already reading the content shares one upstream; the serve path's later
// resolve lands on the same live registration through the relay's content-key
// reuse, which is why the index and windows this warm builds are the ones a
// click reads. The layout closure probes the live release once, so every text
// track the file actually advertises is warmed, not only the plan's first
// pick. The identity callback keeps the window keys exactly the ones the serve
// path computes after its own drift probe.
func (h *PlaybackHandler) prefetchVirtualTextAtStartV3(ctx context.Context, sessionID string, file *models.MediaFile, req playback.StartRequestV3, result playback.PlannerResultV3, refs []playback.EmbeddedSubtitleRef) <-chan struct{} {
	if h.sessionMgr == nil || h.RemoteStreamRelay == nil {
		return closedStartPrefetch()
	}
	live, err := h.sessionMgr.GetSession(sessionID)
	if err != nil || live == nil || strings.TrimSpace(live.VirtualSourceURI) == "" {
		return closedStartPrefetch()
	}
	if subtitleStartWarmDeclinedV3(req, result) {
		return closedStartPrefetch()
	}
	virtualURI := live.VirtualSourceURI
	ownerInstallationID := file.VirtualOwnerInstallationID
	userID, profileID := live.UserID, live.ProfileID
	ffmpegPath := h.playbackConfig().FFmpegPath
	return h.SubtitleCache.PrefetchEmbeddedTextAtStart(playback.EmbeddedStartPrefetch{
		SessionID:    sessionID,
		Tracks:       refs,
		StartSeconds: floatOrZeroHandlerV3(req.StartPosition),
		FFmpegPath:   ffmpegPath,
		RequestID:    chimw.GetReqID(ctx),
		CacheIdentity: func(track playback.EmbeddedSubtitleRef) string {
			return virtualSubtitleCacheIdentity(file, virtualURI, track.Ordinal)
		},
		Virtual: &playback.VirtualStartPrefetch{
			MediaFileID: file.ID,
			Resolve: func(warmCtx context.Context) (string, func(), error) {
				resolveCtx, cancel := context.WithTimeout(warmCtx, virtualSubtitleWarmResolveTimeout)
				defer cancel()
				resolved, release, resolveErr := h.resolveVirtualInputURI(
					resolveCtx, virtualURI, ownerInstallationID, userID, profileID, false, nil, "",
				)
				if resolveErr != nil {
					return "", nil, resolveErr
				}
				return resolved.URL, release, nil
			},
			Layout: func(probeCtx context.Context, input string) ([]models.SubtitleTrack, error) {
				budget := remoteProbeBudget(probeCtx, file, playback.RemoteProbeFloor, playback.SubtitleProbeMax)
				probe := h.SubtitleLayoutProbe
				if probe == nil {
					probe = playback.ProbeSubtitleLayoutWithin
				}
				return probe(probeCtx, ffmpegPath, input, budget)
			},
		},
	})
}

// subtitleStartWarmDeclinedV3 reports whether the start already says subtitles
// are off for this session. An explicit off pick is the only intent available
// at start without reading profile settings: a request that omits the pick is
// "unknown" (the viewer may enable a track after playback starts), so the warm
// runs and the detached admission gates are its only bound.
func subtitleStartWarmDeclinedV3(req playback.StartRequestV3, result playback.PlannerResultV3) bool {
	if result.SubtitleTrackIndex >= 0 {
		return false
	}
	return req.SubtitleTrackIndex != nil && *req.SubtitleTrackIndex == playback.SubtitleTrackOffIndexV3
}

func closedStartPrefetch() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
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
