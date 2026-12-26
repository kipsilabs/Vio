package jellycompat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)
import (
	"github.com/Silo-Server/silo-server/internal/logredact"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/scanner"
	"github.com/Silo-Server/silo-server/internal/subtitles"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

func compatChildHLSSource(playSession *PlaybackSession, mediaSourceID string) *PlaybackMediaSource {
	return playbackRouteSource(playSession, mediaSourceID, false, false)
}

func validateCompatHLSRoute(w http.ResponseWriter, r *http.Request, source PlaybackMediaSource) bool {
	if isCompatHEVCV1Route(r) == compatHLSUsesHEVCV1Route(source) &&
		isCompatAudioV2Route(r) == compatHLSUsesAudioV2Route(source) &&
		isCompatRemuxV1Route(r) == compatHLSUsesRemuxV1Route(source) &&
		isCompatRemuxDVV1Route(r) == compatHLSUsesRemuxDVV1Route(source) &&
		isCompatRemuxTSV1Route(r) == compatHLSUsesRemuxTSV1Route(source) {
		return true
	}
	writeError(w, http.StatusNotFound, "NotFound", "Playback route not found")
	return false
}

func compatHLSUsesRemuxTSV1Route(source PlaybackMediaSource) bool {
	return source.HLSRemuxMPEGTS && !compatHLSUsesRemuxDVV1Route(source)
}

// HEVC encoding uses a route older API binaries cannot serve. Those binaries
// preserve TargetVideoCodec in shared session JSON but still execute H.264.
// This route also includes the audio-v2 recipe when the source needs downmixing.

func compatRecipeFileID(playSession *PlaybackSession, source PlaybackMediaSource) int {
	if playSession == nil {
		return 0
	}
	fileID := playSession.UpstreamMediaFileID
	if playSession.Recipe != nil {
		fileID = playSession.Recipe.MediaFileID
	}
	if fileID == 0 || fileID != source.FileID {
		return 0
	}
	return fileID
}

func (h *PlaybackHandler) lookupOwnPlaySession(w http.ResponseWriter, r *http.Request, session *Session, playSessionID string) (*PlaybackSession, bool) {
	playSession, found, err := h.playbackStore.Lookup(playSessionID)
	if err != nil {
		writePlaySessionLookupFailed(w, r, playSessionID, err)
		return nil, false
	}
	if !found || playSession.CompatToken != session.Token {
		writeError(w, http.StatusNotFound, "NotFound", "Playback session not found")
		return nil, false
	}
	return playSession, true
}

// HandleMasterManifest serves the compat-owned HLS manifest route.
// It returns a full-duration VOD manifest so clients can seek to any position.
// Segments that haven't been transcoded yet are served on-demand by the segment handler.

func (h *PlaybackHandler) forgetStoppedCompatWorker(ctx context.Context, play *PlaybackSession, source PlaybackMediaSource, node string) {
	if node == "" {
		return
	}
	err := h.playbackStore.Update(play.ID, func(current *PlaybackSession) error {
		if current.Terminal || current.UpstreamSessionID != play.UpstreamSessionID ||
			!compatRecipeMatchesSource(current.Recipe, source) || current.Recipe.SessionID != play.UpstreamSessionID ||
			!sameCompatNode(current.Recipe.TranscodeNodeURL, node) {
			return errUpstreamReplaced
		}
		current.TranscodeStarted = false
		current.Recipe = nil
		current.RoutingAssignment = nil
		return nil
	})
	if err != nil && !errors.Is(err, errUpstreamReplaced) && !errors.Is(err, ErrSessionNotFound) {
		slog.WarnContext(ctx, "clear stopped transcode worker", "component", "jellycompat", "error", logredact.SanitizeText(err.Error()))
	}
}

func (h *PlaybackHandler) remoteCompatDenied(ctx context.Context, playSession *PlaybackSession) bool {
	if h.StreamDeny == nil || playSession == nil {
		return false
	}
	transportID := playSession.UpstreamSessionID
	if h.StreamDeny.Denied(ctx, transportID) {
		return true
	}
	if playSession.Recipe == nil {
		return false
	}
	sessionID := playSession.Recipe.SessionID
	return sessionID != "" && sessionID != transportID && h.StreamDeny.Denied(ctx, sessionID)
}

// headMasterManifest answers a HEAD on a master playlist without starting
// playback: 410 when the play's upstream session was denied, 404 for a missing
// file, a retryable 503 when the file lookup fails, and otherwise the
// playlist's headers with no body. Those omit Content-Encoding and
// Content-Length: the playlist exists only once a GET starts the transcode,
// which a HEAD must not do.

func (h *PlaybackHandler) headMasterManifest(w http.ResponseWriter, r *http.Request, playSession *PlaybackSession, fileID int) {
	if h.remoteCompatDenied(r.Context(), playSession) {
		writeCompatSessionEnded(w)
		return
	}
	if h.fileResolver == nil {
		writeError(w, http.StatusInternalServerError, "ServerError", "File resolver not available")
		return
	}
	if _, err := h.fileResolver.GetByID(r.Context(), fileID); err != nil {
		writeCompatFileLookupError(w, r, fileID, err)
		return
	}
	playback.SetHLSManifestHeaders(w.Header())
	w.WriteHeader(http.StatusOK)
}

// writeCompatSessionEnded answers a relay request for a denied session: 410,
// no media bytes.

func writeCompatSessionEnded(w http.ResponseWriter) {
	writeError(w, http.StatusGone, "PlaybackSessionEnded", "Playback session ended")
}

func writeSubtitleExtractError(w http.ResponseWriter, err error) {
	if errors.Is(err, playback.ErrSubtitleReadsBusy) {
		w.Header().Set("Retry-After", strconv.Itoa(playback.SubtitleReadsRetryAfter))
		writeError(w, http.StatusServiceUnavailable, "ServiceUnavailable", "The server is busy; try again in a moment")
		return
	}
	writeError(w, http.StatusInternalServerError, "ServerError", "Failed to extract subtitle")
}

const (
	compatTargetVideoCodec     = "h264"
	compatTargetAudioCodec     = "aac"
	compatCopyCodec            = "copy"
	compatAudioCodecAC3        = "ac3"
	compatAudioCodecEAC3       = "eac3"
	compatAudioCodecFLAC       = "flac"
	compatAudioCodecMP3        = "mp3"
	compatAudioCodecOpus       = "opus"
	compatContainerMP4         = "mp4"
	compatVideoCodecHEVC       = "hevc"
	compatVideoCodecH265       = "h265"
	compatVideoCodecAV1        = "av1"
	compatVideoCodecVP9        = "vp9"
	compatRangeDOVI            = "DOVI"
	compatRangeDOVIWithHLG     = "DOVIWithHLG"
	compatRangeDOVIWithHDR     = "DOVIWithHDR10"
	compatRangeDOVIWithHDRPlus = "DOVIWithHDR10Plus"
	compatRangeDOVIWithSDR     = "DOVIWithSDR"
	compatRangeHDR10Plus       = "HDR10Plus"
	compatRangeHDR10           = "HDR10"
	compatRangeHLG             = "HLG"
	compatRangeSDR             = "SDR"
	compatRangeUnknown         = "Unknown"
)

const (
	compatTargetVideoCodec     = "h264"
	compatTargetAudioCodec     = "aac"
	compatCopyCodec            = "copy"
	compatAudioCodecAC3        = "ac3"
	compatAudioCodecEAC3       = "eac3"
	compatAudioCodecFLAC       = "flac"
	compatAudioCodecMP3        = "mp3"
	compatAudioCodecOpus       = "opus"
	compatContainerMP4         = "mp4"
	compatVideoCodecHEVC       = "hevc"
	compatVideoCodecH265       = "h265"
	compatVideoCodecAV1        = "av1"
	compatVideoCodecVP9        = "vp9"
	compatRangeDOVI            = "DOVI"
	compatRangeDOVIWithHLG     = "DOVIWithHLG"
	compatRangeDOVIWithHDR     = "DOVIWithHDR10"
	compatRangeDOVIWithHDRPlus = "DOVIWithHDR10Plus"
	compatRangeDOVIWithSDR     = "DOVIWithSDR"
	compatRangeHDR10Plus       = "HDR10Plus"
	compatRangeHDR10           = "HDR10"
	compatRangeHLG             = "HLG"
	compatRangeSDR             = "SDR"
	compatRangeUnknown         = "Unknown"
)

func (h *PlaybackHandler) saveReportedPosition(ctx context.Context, session *Session, playSession *PlaybackSession, mediaSourceID string, position float64, stop, paused bool) bool {
	if h.storeProvider == nil || playSession.ItemID == "" {
		return false
	}
	source, identified := reportedSource(playSession, mediaSourceID)
	progress, placed := h.itemProgress(ctx, playSession.ItemID, source, identified, position)
	if !placed {
		return false
	}
	store, err := h.storeProvider.ForUser(ctx, session.StreamAppUserID)
	if err != nil {
		return false
	}
	completed, err := userstore.SavePlaybackReport(ctx, store, userstore.PlaybackReport{
		ProfileID: session.ProfileID, MediaItemID: playSession.ItemID,
		Position: progress.position, Duration: progress.duration, Thresholds: progress.thresholds, Hints: progress.hints,
		// Every server shares the play's ID and start, and a revived upstream
		// session keeps them.
		Session: userstore.PlaybackSample{SessionID: playSession.ID, AcceptedAt: playSession.CreatedAt}, Stop: stop, Paused: paused,
	})
	if err != nil || !completed {
		return false
	}
	// A player that never sends Stopped still finished the item; the observer
	// takes a finished movie off the watchlist.
	if h.completionObserver != nil {
		h.completionObserver.HandleWatchedCompleted(ctx, session.StreamAppUserID, session.ProfileID, []string{playSession.ItemID})
	}
	return true
}

// upstreamRecipeCard returns the reconstruction recipe for a compat upstream
// session. A transcode carries its full recipe in the compat store
// (PlaybackSession.Recipe); direct/remux need only identity, rebuilt here from
// the compat session and the negotiated source.

func (h *PlaybackHandler) ensureBoundUpstreamPlayback(ctx context.Context, compatSession *Session, playSessionID string, source PlaybackMediaSource, method string) (*PlaybackSession, error) {
	return h.ensureUpstream(ctx, compatSession, playSessionID, source, method, false)
}

func (h *PlaybackHandler) ensureUpstream(
	ctx context.Context,
	compatSession *Session,
	playSessionID string,
	source PlaybackMediaSource,
	method string,
	mayReplace bool,
) (*PlaybackSession, error) {
	playSession, ok := h.playbackStore.Get(playSessionID)
	if !ok {
		return nil, ErrSessionNotFound
	}
	ctx = withNegotiatedClientInfo(ctx, playSession)
	// Captured before any mutation: the CAS attach below verifies no concurrent
	// request replaced the upstream session this request observed.
	observedUpstreamID := playSession.UpstreamSessionID
	if h.sessionMgr == nil {
		return nil, fmt.Errorf("session manager not available")
	}
	if upstreamReusable(playSession, source, method) {
		if done, err := h.reuseUpstream(ctx, compatSession, playSession, source, method); err != nil {
			return nil, err
		} else if done {
			return playSession, nil
		}
	} else if playSession.UpstreamSessionID != "" && playSession.UpstreamPlayMethod != "" && !mayReplace {
		return nil, errUpstreamReplaced
	}

	// replaced is this replica's copy of the upstream session a switch of play
	// method or media source retires. Its play ends once the switch has moved
	// the play off it.
	var replaced *playback.Session
	if playSession.UpstreamSessionID != "" && playSession.UpstreamPlayMethod != "" {
		// Not reusable for this request: another play method or version.
		replaced = h.retireUpstream(ctx, compatSession, playSession)
	}

	// Every exit from here ends the replaced session's play once: the switch
	// moves the play off it, or the replacement fails after its copy stopped.
	replacedFinished := false
	finishReplaced := func() {
		if !replacedFinished {
			replacedFinished = true
			h.finishReplacedUpstream(ctx, replaced)
		}
	}
	defer finishReplaced()

	startCtx := ctx
	if replaced != nil {
		startCtx = playback.WithReplacedSession(ctx, replaced.ID)
	}
	session, err := h.startCompatUpstream(startCtx, compatSession, source, method)
	if err != nil {
		return nil, err
	}
	_ = h.syncUpstreamAudioSelection(&PlaybackSession{
		UpstreamSessionID:  session.ID,
		UpstreamPlayMethod: method,
	}, source)
	// Attach the new upstream session only if no concurrent request replaced
	// the one we observed (range requests race with progress-report revives).
	// The loser stops its session instead of leaving an orphan that counts
	// toward the user's stream limits until stale cleanup.
	if updateErr := h.playbackStore.Update(playSessionID, func(current *PlaybackSession) error {
		if current.UpstreamSessionID != observedUpstreamID {
			return errUpstreamReplaced
		}
		current.UpstreamSessionID = session.ID
		current.UpstreamMediaFileID = source.FileID
		current.UpstreamPlayMethod = method
		current.TranscodeStarted = false
		// A new upstream session has no committed HLS route yet. Retaining the
		// previous recipe and assignment would let a late child playlist or
		// segment revive that obsolete transport without running the resolver.
		current.Recipe = nil
		current.RoutingAssignment = nil
		current.ProgressPersistenceKnown = true
		current.DisableProgressPersistence = session.DisableProgressPersistence
		return nil
	}); updateErr != nil {
		_ = h.sessionMgr.StopSession(session.ID)
		if errors.Is(updateErr, errUpstreamReplaced) {
			// Another request moved the play off the session this one
			// replaced, so that session's play is over all the same.
			finishReplaced()
			// Adopt the winner only when it serves the same play method and
			// file; otherwise a concurrent switch made this caller's
			// negotiated stream obsolete — surface the conflict rather than
			// continuing on a session bound to another method or version.
			// A winner attached on another replica has no native session here,
			// and rebuilding one before its recipe is committed would start a
			// second transcode under its id, so the client retries instead.
			// A winner always records its file, so no legacy zero applies.
			if winner, ok := h.playbackStore.Get(playSessionID); ok && winner.UpstreamPlayMethod == method && winner.UpstreamMediaFileID == source.FileID {
				if _, err := h.sessionMgr.GetSession(winner.UpstreamSessionID); err == nil {
					return winner, nil
				}
			}
			return nil, errUpstreamReplaced
		}
		return nil, updateErr
	}
	finishReplaced()
	updated, ok := h.playbackStore.Get(playSessionID)
	if !ok {
		return nil, ErrSessionNotFound
	}
	if updated.UpstreamSessionID != "" && updated.UpstreamSessionID != session.ID {
		// A concurrent switch replaced the session this request just attached;
		// serving under the newer one would stream this request's file as
		// another version's play. The switch stopped this session only if it
		// ran on this replica.
		_ = h.sessionMgr.StopSession(session.ID)
		return nil, errUpstreamReplaced
	}
	h.syncSessionsNow(ctx, "compat_start")
	if announcer, ok := h.sessionMgr.(lifecycleAnnouncer); ok {
		announcer.AnnounceStart(ctx, session.ID, "jellyfin")
	}
	h.sendCompatResumeStart(ctx, updated, session, &source)
	return updated, nil
}

// startCompatUpstream starts a native session streaming source with method.

func (h *PlaybackHandler) startCompatUpstream(ctx context.Context, compatSession *Session, source PlaybackMediaSource, method string) (*playback.Session, error) {
	playMethod := compatSessionMethod(method, source)
	// Only a remux transcodes audio on its own; a transcode encodes it anyway.
	transcodeAudio := playMethod == playback.PlayRemux && source.TranscodeAudio
	var session *playback.Session
	var err error
	if starter, ok := h.sessionMgr.(sessionStarterContext); ok {
		session, err = starter.StartSessionWithContext(ctx, compatSession.StreamAppUserID, compatSession.ProfileID, source.FileID, playMethod, transcodeAudio)
	} else {
		session, err = h.sessionMgr.StartSession(compatSession.StreamAppUserID, compatSession.ProfileID, source.FileID, playMethod, transcodeAudio)
	}
	if err != nil {
		return nil, err
	}
	if source.StreamLocation != "" {
		if setter, ok := h.sessionMgr.(interface{ SetStreamLocation(string, string) error }); ok {
			if err := setter.SetStreamLocation(session.ID, source.StreamLocation); err != nil {
				_ = h.sessionMgr.StopSession(session.ID)
				return nil, err
			}
		}
	}
	return session, nil
}

// reuseUpstream serves a request from the upstream session the play already
// has, rebuilding its native session after a restart. done is false when the
// upstream can't be rebuilt: playSession then has its upstream cleared, and
// the caller starts a fresh one.

func (h *PlaybackHandler) reuseUpstream(
	ctx context.Context,
	compatSession *Session,
	playSession *PlaybackSession,
	source PlaybackMediaSource,
	method string,
) (done bool, err error) {
	current, err := h.sessionMgr.GetSession(playSession.UpstreamSessionID)
	if err == nil {
		if !playSession.ProgressPersistenceKnown || playSession.DisableProgressPersistence != current.DisableProgressPersistence {
			h.recordCompatProgressPersistence(playSession.ID, current.DisableProgressPersistence)
		}
		_ = h.syncUpstreamAudioSelection(playSession, source)
		return true, nil
	}
	if !errors.Is(err, playback.ErrSessionNotFound) {
		return false, err
	}
	// After a restart the durable play session survives but the in-memory
	// native session is gone; rebuild it from the recipe card so ownership and
	// accounting are restored before the transcode is (re)started.
	if h.tm != nil {
		if rebuilt, err := h.reconstructUpstream(ctx, compatSession, playSession, source, method); err != nil || rebuilt {
			return rebuilt, err
		}
		// The durable compat row outlived the native session and no recipe
		// card can rebuild it. Any transcode still keyed to the stale id must
		// go first, or a second ffmpeg would start alongside it.
		h.tm.CloseTranscodeSession(playSession.UpstreamSessionID, "")
	}
	// The caller creates a fresh upstream session and persists the
	// replacement instead of serving under a stale ID.
	playSession.UpstreamSessionID = ""
	playSession.UpstreamPlayMethod = ""
	playSession.TranscodeStarted = false
	return false, nil
}

// reconstructUpstream rebuilds the play's native upstream session from its
// recipe card and reports whether it did.

func (h *PlaybackHandler) reconstructUpstream(
	ctx context.Context,
	compatSession *Session,
	playSession *PlaybackSession,
	source PlaybackMediaSource,
	method string,
) (bool, error) {
	card := h.upstreamRecipeCard(playSession, compatSession, source, method)
	fillReconstructedClientInfo(&card, playback.ClientInfoFromContext(ctx))
	reconstructed, admissionErr := h.tm.ReconstructSessionWithError(ctx, playSession.UpstreamSessionID, compatSession.StreamAppUserID, card)
	if admissionErr != nil {
		// The user's limits refused the play. Keep its upstream session
		// id: replacing it here could detach a transcode that another
		// API server is still starting, and a retry admits under it.
		return false, admissionErr
	}
	if reconstructed == nil {
		return false, nil
	}
	if !playSession.ProgressPersistenceKnown ||
		playSession.DisableProgressPersistence != reconstructed.DisableProgressPersistence {
		h.recordCompatProgressPersistence(playSession.ID, reconstructed.DisableProgressPersistence)
	}
	_ = h.syncUpstreamAudioSelection(playSession, source)
	h.sendCompatResumeStart(ctx, playSession, reconstructed, &source)
	return true, nil
}

// retireUpstream stops the play's upstream session for a switch of play
// method or version and returns the session whose play the switch ends: this
// replica's copy, or one built from the play's identity when the copy is
// elsewhere.

func (h *PlaybackHandler) retireUpstream(ctx context.Context, compatSession *Session, playSession *PlaybackSession) (replaced *playback.Session) {
	oldUpstreamSessionID := playSession.UpstreamSessionID
	transcodeNodeURL := ""
	if current, err := h.sessionMgr.GetSession(oldUpstreamSessionID); err == nil {
		transcodeNodeURL = current.TranscodeNodeURL
		_ = h.dispatchCompatScrobble(ctx, compatScrobbleStop, playSession, current, nil)
		snapshot := *current
		replaced = &snapshot
	} else {
		// The old session's copy is on another replica, or a concurrent
		// switch already removed it here. Its play still ends once this
		// switch moves the play off it.
		replaced = &playback.Session{
			ID: oldUpstreamSessionID, UserID: compatSession.StreamAppUserID, ProfileID: compatSession.ProfileID,
			MediaFileID: playSession.UpstreamMediaFileID, IsJellyfinCompat: true, Position: playback.PositionUnknown,
		}
	}
	_ = h.sessionMgr.StopSession(oldUpstreamSessionID)
	h.tm.CloseTranscodeSession(oldUpstreamSessionID, transcodeNodeURL)
	// The switch discards the old upstream session: drop its node recipe so
	// the abandoned id cannot reconstruct ffmpeg after a node restart. Best
	// effort and bounded — never block the new session's start on a store hiccup.
	if h.RecipeNodeStore != nil {
		delCtx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 2*time.Second)
		if err := h.RecipeNodeStore.Delete(delCtx, oldUpstreamSessionID); err != nil {
			slog.WarnContext(ctx, "delete node transcode recipe failed", "component", "jellycompat", "error", err,
				"playback_session_id", oldUpstreamSessionID)
		}
		cancel()
	}
	return replaced
}

// upstreamServesSource reports whether the play's upstream session streams
// source's file. A play stored before its upstream file was recorded counts
// as a match.

func upstreamServesSource(playSession *PlaybackSession, source PlaybackMediaSource) bool {
	return playSession.UpstreamMediaFileID == 0 || playSession.UpstreamMediaFileID == source.FileID
}

// upstreamReusable reports whether a request for source with method can be
// served by the play's current upstream session.

func upstreamReusable(playSession *PlaybackSession, source PlaybackMediaSource, method string) bool {
	return playSession.UpstreamSessionID != "" && playSession.UpstreamPlayMethod == method && upstreamServesSource(playSession, source)
}

// compatDetachedSnapshot is the session a Jellyfin stop records when no copy
// of it is left here: the stop's own snapshot, or the play's identity with
// its position unknown.

var errCompatUpstreamSessionGone = errors.New("upstream session ended during the transcode rebuild")

// errCompatFileLookupUnavailable means the media file lookup failed for a
// reason other than a missing file row, such as a database timeout.

var errCompatFileLookupUnavailable = errors.New("media file lookup unavailable")

func (h *PlaybackHandler) applyReportedAudioSelection(ctx context.Context, playSession *PlaybackSession, mediaSourceID string, selectedAudioStreamIndex int, positionSeconds float64) (*PlaybackSession, bool) {
	audioTrackIndex := 0
	updatedPlaySession, updatedSource, restarted, selectionErr := h.applyCompatAudioSelection(
		ctx, playSession, mediaSourceID, selectedAudioStreamIndex, positionSeconds,
	)
	if updatedPlaySession != nil {
		playSession = updatedPlaySession
	}
	if selectionErr != nil {
		slog.WarnContext(ctx, "jellycompat audio selection update failed", "component", "jellycompat",
			"play_session_id", playSessionFingerprint(playSession.ID),
			"audio_stream_index", selectedAudioStreamIndex,
			"error", selectionErr,
		)
		return playSession, false
	}
	if updatedSource != nil {
		if resolvedAudioTrackIndex, ok := compatAudioTrackIndex(*updatedSource); ok {
			audioTrackIndex = resolvedAudioTrackIndex
		}
		slog.InfoContext(ctx, "jellycompat audio selection updated", "component", "jellycompat",
			"play_session_id", playSessionFingerprint(playSession.ID),
			"media_source_id", updatedSource.ID,
			"audio_stream_index", selectedAudioStreamIndex,
			"audio_track_index", audioTrackIndex,
			"transcode_restarted", restarted,
		)
	}
	return playSession, true
}

type playSessionReadError struct {
	playSessionID string
	err           error
}

func (h *PlaybackHandler) endPlayIfFileGone(r *http.Request, playSession *PlaybackSession, err error) {
	if errors.Is(err, scanner.ErrFileNotFound) {
		h.teardownPlaySession(context.WithoutCancel(r.Context()), playSession, nil, nil)
	}
}

// writeCompatFileLookupError answers a media route whose file lookup failed:
// 404 only when the file row is gone. Any other failure (a database timeout,
// an exhausted pool) says nothing about the file, so the client gets a
// retryable 503 instead of being told the file was removed.

func writeCompatFileLookupError(w http.ResponseWriter, r *http.Request, fileID int, err error) {
	if errors.Is(err, scanner.ErrFileNotFound) {
		writeError(w, http.StatusNotFound, "NotFound", "Media file not found")
		return
	}
	if r.Context().Err() == nil {
		slog.WarnContext(r.Context(), "jellycompat: media file lookup failed; answering 503", "component", "jellycompat",
			"path", redactHLSPlaySessionID(r.URL.Path), "file_id", fileID, "error", logredact.SanitizeText(err.Error()))
	}
	writeSessionCheckUnavailable(w)
}

// writeIfPlaySessionUnreadable answers the retryable 503 for a route
// resolution that failed on an unreadable playback store, and reports whether
// it did, so a brief outage does not end playback with a 404 (#4067).

func writeIfPlaySessionUnreadable(w http.ResponseWriter, r *http.Request, err error) bool {
	readErr, ok := errors.AsType[*playSessionReadError](err)
	if !ok {
		return false
	}
	writePlaySessionLookupFailed(w, r, readErr.playSessionID, readErr.err)
	return true
}

func resolvePlaybackSessionRouteSource(
	session *PlaybackSession,
	routeID, mediaSourceID string,
	allowItemAlias, staticRequest bool,
) (*PlaybackMediaSource, bool) {
	if !playbackRouteMatches(session, routeID, mediaSourceID) {
		return nil, false
	}
	if mediaSourceIDsEqual(session.RouteItemID, routeID) {
		return playbackRouteSource(session, mediaSourceID, allowItemAlias, staticRequest), true
	}
	return findMediaSource(session, routeID), true
}

func boundMediaSource(session *PlaybackSession) *PlaybackMediaSource {
	if session == nil || session.UpstreamMediaFileID == 0 {
		return nil
	}
	return mediaSourceByFileID(session, session.UpstreamMediaFileID)
}

// mediaSourceByFileID returns a copy of the play's source for fileID, or nil.

func reportedSource(session *PlaybackSession, mediaSourceID string) (source *PlaybackMediaSource, identified bool) {
	if source := playedMediaSource(session, mediaSourceID); source != nil {
		return source, true
	}
	for _, source := range session.MediaSources {
		if source.Version.Duration > 0 {
			return &source, false
		}
	}
	return nil, false
}

func compatSessionMethod(method string, source PlaybackMediaSource) playback.PlayMethod {
	m := compatPlayMethod(method)
	if m == playback.PlayTranscode && compatHLSCopiesVideo(source) {
		return playback.PlayRemux
	}
	return m
}

var compatH264CodecProfiles = map[string]string{
	"constrained baseline":  "4240",
	"baseline":              "42E0",
	"main":                  "4D40",
	"high":                  "6400",
	"high 10":               "6E00",
	"high 10 intra":         "6E10",
	"high 4:2:2":            "7A00",
	"high 4:2:2 intra":      "7A10",
	"high 4:4:4 predictive": "F400",
	"high 4:4:4 intra":      "F410",
}

// compatHEVCCodecProfiles maps FFprobe's HEVC profile name, spaces removed,
// to the profile and compatibility fields of the hvc1 entry. Range Extensions
// and the other extension profiles are told apart only by constraint flags
// the probe does not report, so they get no entry.

var compatHEVCCodecProfiles = map[string]string{
	"main":   "1.4",
	"main10": "2.4",
}

// compatAV1CodecString builds the short form av01.0.LLM.DD (AV1 ISOBMFF,
// codecs parameter) for Main profile, the 4:2:0 profile the short form
// implies. FFprobe reports the level as seq_level_idx; level 2.0 is 0, which
// the catalog cannot tell apart from an unknown level, so it is left out. It
// does not report seq_tier, so the entry claims Main tier as Jellyfin does:
// the AV1 spec fixes Main tier up to seq_level_idx 7, and encoders write Main
// above it unless told otherwise.

const storedSubtitleIDQuery = "StoredSubtitleId"

// findStoredSubtitle looks up a stored subtitle by the ID an issued URL
// carries, returning nil when it is not found. Only the file's own stored
// subtitles match, so an ID from another file is not found.

func (h *PlaybackHandler) findStoredSubtitle(ctx context.Context, fileID, id int) (*subtitles.DownloadedSubtitle, error) {
	if h.SubtitleRepo == nil || h.SubtitleBlobs == nil {
		return nil, nil
	}
	sub, err := h.SubtitleRepo.GetDownloadedSubtitle(ctx, id)
	if err != nil {
		return nil, err
	}
	if sub == nil || sub.MediaFileID != fileID {
		return nil, nil
	}
	return sub, nil
}

func (h *PlaybackHandler) serveStoredSubtitle(w http.ResponseWriter, r *http.Request, dl subtitles.DownloadedSubtitle, requestedFormat string, segmentPTSOffset int64) {
	data, err := h.SubtitleBlobs.Get(r.Context(), dl.S3Key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ServerError", "Failed to load subtitle from storage")
		return
	}
	// Apply the stored timing correction before conversion or windowing.
	data, err = subtitles.DeliveryBytes(&dl, data)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ServerError", "Failed to prepare subtitle")
		return
	}
	// The correction can change behind the same URL.
	w.Header().Set("Cache-Control", "private, no-cache")
	h.subtitlePlayed(r, subtitles.SyncTarget{MediaFileID: dl.MediaFileID, StoredID: dl.ID})
	h.deliverTextSubtitle(w, r, string(dl.Format), data, requestedFormat, segmentPTSOffset)
}

// computeDownloadedSubBaseIndex returns the first index available for downloaded subtitles.
// This mirrors how buildMediaStreams assigns indices in handlers_playback.go:
// video tracks → audio tracks → subtitle tracks (using ffprobe index or positional index).

type playbackLimitsReader interface {
	LimitsForUser(ctx context.Context, userID int) (playback.SessionLimits, error)
}

// compatPlaybackLimits returns the account limits admission enforces, so
// negotiation offers only routes admission accepts. A manager without limits
// reports none. A failed lookup is returned: admission refuses every play
// while it fails, so no route negotiated without the limits would start.

func compatPlaybackLimits(ctx context.Context, manager any, userID int) (playback.SessionLimits, error) {
	reader, ok := manager.(playbackLimitsReader)
	if !ok || userID <= 0 {
		return playback.SessionLimits{}, nil
	}
	return reader.LimitsForUser(ctx, userID)
}
