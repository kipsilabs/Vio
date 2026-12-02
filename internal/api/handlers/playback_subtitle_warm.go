package handlers

import (
	"context"
	"log/slog"
	"strings"
	"time"

	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

const (
	// startSubtitleWarmRemember is how long a session id counts as already
	// warmed. A repeated start for a live session is answered from the same
	// attempt within seconds; an hour keeps the guard meaningful across a slow
	// client retry without pinning the entry for the session's whole runtime.
	startSubtitleWarmRemember = time.Hour
	// startSubtitleWarmMaxSessions caps the memory the guard can take.
	startSubtitleWarmMaxSessions = 4096
)

// warmSelectedVirtualSubtitleAtStartV3 warms the playhead window of the one
// embedded text subtitle track a virtual session's plan selected, so the
// viewer's first enable is served from the cache instead of building the
// subtitle index inline from the provider.
//
// The gate is deliberately narrow: a plan that selects no subtitle, selects
// Off, or selects an external or bitmap track does nothing at all. There is no
// probe and no read in that case, and the warm never loops over the file's
// other tracks. This is what keeps a start from adding the broad warm's
// contention (#509) back: exactly one window for exactly one track.
//
// The warm resolves its input through the ordinary serve-path resolver and
// holds that registration for the extraction. PrefetchWindowsInBackground then
// supplies the detached admission class, the non-blocking warmSem slot, and the
// quiet-window shed check; a warm that is shed, blocked, or cannot resolve is
// dropped, leaving the inline request path exactly as it was. The cache
// identity is the same one the serve path computes for the track, so the kept
// window is the window a later request asks for.
//
// The returned channel closes when the warm settles or is skipped. Production
// ignores it; tests wait on it.
func (h *PlaybackHandler) warmSelectedVirtualSubtitleAtStartV3(ctx context.Context, session *playback.Session, file *models.MediaFile, result playback.PlannerResultV3) <-chan struct{} {
	done := make(chan struct{})
	if h == nil || h.SubtitleCache == nil || file == nil || session == nil || result.Plan == nil {
		close(done)
		return done
	}
	if !isVirtualPlaybackFile(file) {
		close(done)
		return done
	}
	ordinal, codec, ok := plannedEmbeddedTextSubtitleV3(file, result)
	if !ok {
		close(done)
		return done
	}
	live := h.liveStartWarmSession(session)
	if live == nil || strings.TrimSpace(live.VirtualSourceURI) == "" {
		close(done)
		return done
	}
	if !h.beginStartVirtualSubtitleWarm(live.ID) {
		close(done)
		return done
	}
	virtualURI := strings.TrimSpace(live.VirtualSourceURI)
	identity := virtualSubtitleCacheIdentity(file, virtualURI, ordinal)
	if identity == "" {
		close(done)
		return done
	}
	extract := h.startSubtitleWarmExtract
	if extract == nil {
		extract = playback.StreamExtractSubtitle
	}
	request := startSubtitleWarmRequestV3{
		session:    live,
		file:       file,
		virtualURI: virtualURI,
		ordinal:    ordinal,
		codec:      codec,
		embedded:   playback.EmbeddedSubtitleRefFor(file, ordinal),
		identity:   identity,
		ffmpegPath: h.playbackConfig().FFmpegPath,
		extract:    extract,
		requestID:  chimw.GetReqID(ctx),
	}
	go func() {
		defer close(done)
		h.runStartSubtitleWarmV3(ctx, request)
	}()
	return done
}

// startSubtitleWarmRequestV3 carries the immutable inputs one detached start
// warm needs after the session and plan have committed.
type startSubtitleWarmRequestV3 struct {
	session    *playback.Session
	file       *models.MediaFile
	virtualURI string
	ordinal    int
	codec      string
	embedded   *playback.EmbeddedSubtitleRef
	identity   string
	ffmpegPath string
	extract    func(context.Context, playback.StreamExtractOpts) error
	requestID  string
}

// runStartSubtitleWarmV3 resolves the session's pinned candidate once on the
// warm's own goroutine, then prefetches the selected track's playhead window
// through the ordinary detached window prefetch.
func (h *PlaybackHandler) runStartSubtitleWarmV3(ctx context.Context, req startSubtitleWarmRequestV3) {
	resolveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), virtualSubtitleWarmResolveTimeout)
	defer cancel()
	resolved, release, err := h.resolveVirtualInputURI(
		resolveCtx, req.virtualURI, req.file.VirtualOwnerInstallationID,
		req.session.UserID, req.session.ProfileID, false, nil, "",
	)
	if err != nil {
		slog.DebugContext(ctx, "virtual start subtitle warm skipped: source did not resolve",
			"component", "api", "session", req.session.ID, "file_id", req.file.ID, "error", err)
		return
	}
	if release != nil {
		defer release()
	}
	input := strings.TrimSpace(resolved.URL)
	if input == "" {
		return
	}
	grid := playback.SubtitleRequestGridFor(req.codec)
	opts := playback.StreamExtractOpts{
		InputPath:             input,
		TrackIndex:            req.ordinal,
		SourceCodec:           req.codec,
		Embedded:              req.embedded,
		CacheIdentity:         req.identity,
		FFmpegPath:            req.ffmpegPath,
		SourceSizeBytes:       req.file.FileSize,
		SourceDurationSeconds: float64(req.file.Duration),
		SourceBitrateKbps:     req.file.Bitrate,
	}
	// Exactly one window: the grid cell the playhead sits in, at the page
	// length the track's client requests. PrefetchWindowsInBackground takes
	// the detached slot without blocking and does its own shed check.
	windows := []playback.SubtitlePrefetchWindow{{
		StartSeconds:    grid.Start(req.session.Position),
		DurationSeconds: grid.PageSeconds,
	}}
	<-h.SubtitleCache.PrefetchWindowsInBackground(opts, windows, req.extract, req.requestID)
}

// plannedEmbeddedTextSubtitleV3 reports the embedded text track the plan
// selected for this session, or ok false when the plan selects none, selects
// a sidecar, or selects a bitmap track. The plan's transport ordinal is the
// embedded array position the serve path uses; a non-embedded selection has no
// transport ordinal and is skipped without resolving anything.
func plannedEmbeddedTextSubtitleV3(file *models.MediaFile, result playback.PlannerResultV3) (ordinal int, codec string, ok bool) {
	if file == nil || result.Plan == nil || result.Plan.SelectedTracks.Subtitle == nil {
		return 0, "", false
	}
	ordinal = result.SubtitleTransportTrackIndex
	if ordinal < 0 || ordinal >= len(file.SubtitleTracks) {
		return 0, "", false
	}
	codec = strings.TrimSpace(file.SubtitleTracks[ordinal].Codec)
	if codec == "" || playback.NeedsBurnIn(codec) {
		return 0, "", false
	}
	return ordinal, codec, true
}

// liveStartWarmSession prefers the committed session over the start handler's
// copy: UpdateStreamState writes VirtualSourceURI, and the serve path keys on
// that binding. A nil manager keeps the copy.
func (h *PlaybackHandler) liveStartWarmSession(session *playback.Session) *playback.Session {
	if session == nil {
		return nil
	}
	if h.sessionMgr != nil {
		if live, err := h.sessionMgr.GetSession(session.ID); err == nil && live != nil {
			return live
		}
	}
	return session
}

// beginStartVirtualSubtitleWarm records that sessionID asked for its start-time
// subtitle warm and reports whether this call owns it. A session is remembered
// for startSubtitleWarmRemember and the map is bounded like the former
// startPrefetches guard.
func (h *PlaybackHandler) beginStartVirtualSubtitleWarm(sessionID string) bool {
	if h == nil || sessionID == "" {
		return false
	}
	now := time.Now()
	h.startSubtitleWarmMu.Lock()
	defer h.startSubtitleWarmMu.Unlock()
	if h.startSubtitleWarms == nil {
		h.startSubtitleWarms = make(map[string]time.Time)
	}
	if at, ok := h.startSubtitleWarms[sessionID]; ok && now.Sub(at) < startSubtitleWarmRemember {
		return false
	}
	if len(h.startSubtitleWarms) >= startSubtitleWarmMaxSessions {
		for id, at := range h.startSubtitleWarms {
			if now.Sub(at) >= startSubtitleWarmRemember {
				delete(h.startSubtitleWarms, id)
			}
		}
		if len(h.startSubtitleWarms) >= startSubtitleWarmMaxSessions {
			clear(h.startSubtitleWarms)
		}
	}
	h.startSubtitleWarms[sessionID] = now
	return true
}
