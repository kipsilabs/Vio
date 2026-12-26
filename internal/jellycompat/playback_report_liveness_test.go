package jellycompat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/playback"
)

// The tests in this file cover issue #244: an Infuse Static=true direct play
// vanished from the admin Activity View mid-playback with a frozen position.
// Three defects compounded:
//
//  1. handlePlaybackReport resolved the play session strictly by PlaySessionId,
//     but a Static direct play that skipped PlaybackInfo reports under the
//     client's own generated id, so every progress report silently no-op'd and
//     the position never advanced.
//  2. With progress reports dropped, nothing refreshed the upstream session's
//     activity, so stale cleanup reaped it ~45s in while the client kept
//     streaming. HandleVideoStream never marked an in-flight transport the way
//     the native stream handler does.
//  3. ensureUpstreamPlayback early-returned whenever UpstreamSessionID was set
//     without checking the session still existed, so a reaped session was
//     never recreated and the stream card never came back.

// newReportLivenessHandler builds a PlaybackHandler with one stored play
// session whose upstream session id is registered in the fake session manager.
func newReportLivenessHandler(upstreamID string, registerUpstream bool) (*PlaybackHandler, *testCompatSessionManager, string, string) {
	codec := NewResourceIDCodec()
	version := testCompatVersion()
	source := testCompatSource(codec, version)
	encodedItemID := codec.EncodeStringID(EncodedIDItem, "movie-1")

	playbackStore := NewPlaybackSessionStore(time.Hour, nil)
	playbackStore.Put(PlaybackSession{
		ID:                       "play-1",
		CompatToken:              "token-1",
		ItemID:                   "movie-1",
		RouteItemID:              encodedItemID,
		UserID:                   "user-1",
		UpstreamSessionID:        upstreamID,
		UpstreamPlayMethod:       "direct",
		ProgressPersistenceKnown: true,
		MediaSources:             []PlaybackMediaSource{source},
	})

	sessions := map[string]*playback.Session{}
	if registerUpstream {
		sessions[upstreamID] = &playback.Session{
			ID:             upstreamID,
			PlayMethod:     playback.PlayDirect,
			BasePlayMethod: playback.PlayDirect,
		}
	}
	sessionMgr := &testCompatSessionManager{sessions: sessions}
	handler := &PlaybackHandler{
		codec:         codec,
		playbackStore: playbackStore,
		sessionMgr:    sessionMgr,
		tm:            playback.NewTranscodeManager(),
	}
	return handler, sessionMgr, encodedItemID, source.ID
}

func postProgressReport(handler *PlaybackHandler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Progress", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey,
		&Session{Token: "token-1", StreamAppUserID: 1, ProfileID: "profile-1"}))
	rec := httptest.NewRecorder()
	handler.HandleSessionPlayingProgress(rec, req)
	return rec
}

// TestHandlePlaybackReport_MediaSourceIDFallbackWhenItemUnknown covers clients
// that omit or send an unmatchable ItemId: the MediaSourceId in the report
// still identifies the play session.
func TestHandlePlaybackReport_MediaSourceIDFallbackWhenItemUnknown(t *testing.T) {
	handler, mgr, _, sourceID := newReportLivenessHandler("upstream-1", true)

	rec := postProgressReport(handler,
		`{"PlaySessionId":"infuse-client-psid","MediaSourceId":"`+sourceID+`","PositionTicks":600000000}`)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(mgr.progressUpdates) != 1 {
		t.Fatalf("UpdateProgress calls = %d, want 1 (MediaSourceId must resolve the play session)", len(mgr.progressUpdates))
	}
	if got := mgr.progressUpdates[0].sessionID; got != "upstream-1" {
		t.Fatalf("UpdateProgress session = %q, want upstream-1", got)
	}
}

// TestHandlePlaybackReport_ForeignTokenDoesNotMatch ensures the fallback stays
// scoped to the caller's own compat token: a report authenticated with a
// different token must not read or touch another user's play session.
func TestHandlePlaybackReport_ForeignTokenDoesNotMatch(t *testing.T) {
	handler, mgr, encodedItemID, sourceID := newReportLivenessHandler("upstream-1", true)

	req := httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Progress", strings.NewReader(
		`{"PlaySessionId":"infuse-client-psid","ItemId":"`+encodedItemID+`","MediaSourceId":"`+sourceID+`","PositionTicks":600000000}`))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey,
		&Session{Token: "other-token", StreamAppUserID: 2, ProfileID: "profile-2"}))
	rec := httptest.NewRecorder()
	handler.HandleSessionPlayingProgress(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(mgr.progressUpdates) != 0 {
		t.Fatalf("UpdateProgress calls = %d, want 0 (foreign token must not bind another caller's session)", len(mgr.progressUpdates))
	}
}

// TestHandlePlaybackReport_RevivesReapedUpstreamSession proves a progress
// report for a play session whose upstream session was reaped by stale cleanup
// recreates the upstream session instead of silently dropping the report, so
// the still-playing client reappears in the admin Activity View.
func TestHandlePlaybackReport_RevivesReapedUpstreamSession(t *testing.T) {
	handler, mgr, _, sourceID := newReportLivenessHandler("upstream-reaped", false)

	rec := postProgressReport(handler,
		`{"PlaySessionId":"play-1","MediaSourceId":"`+sourceID+`","PositionTicks":9000000000}`)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if mgr.startCalls != 1 {
		t.Fatalf("StartSession calls = %d, want 1 (reaped upstream session must be recreated)", mgr.startCalls)
	}
	updated, ok := handler.playbackStore.Get("play-1")
	if !ok {
		t.Fatal("expected play session to remain in store")
	}
	if updated.UpstreamSessionID != "upstream-started" {
		t.Fatalf("UpstreamSessionID = %q, want upstream-started", updated.UpstreamSessionID)
	}
	last := mgr.progressUpdates[len(mgr.progressUpdates)-1]
	if last.sessionID != "upstream-started" || last.position != 900 {
		t.Fatalf("last progress update = %+v, want session upstream-started at 900s", last)
	}
}

// TestHandlePlaybackReport_StoppedDoesNotReviveUpstream ensures the revival
// path does not resurrect a session for a Stopped report: stopping playback of
// an already-reaped session must stay a no-op teardown, not create a ghost.
func TestHandlePlaybackReport_StoppedDoesNotReviveUpstream(t *testing.T) {
	handler, mgr, _, sourceID := newReportLivenessHandler("upstream-reaped", false)

	req := httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Stopped", strings.NewReader(
		`{"PlaySessionId":"play-1","MediaSourceId":"`+sourceID+`","PositionTicks":9000000000}`))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey,
		&Session{Token: "token-1", StreamAppUserID: 1, ProfileID: "profile-1"}))
	rec := httptest.NewRecorder()
	handler.HandleSessionPlayingStopped(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if mgr.startCalls != 0 {
		t.Fatalf("StartSession calls = %d, want 0 (Stopped must not revive a reaped session)", mgr.startCalls)
	}
	if _, ok := handler.playbackStore.Get("play-1"); ok {
		t.Fatal("expected Stopped report to tear down the play session")
	}
}

// TestHandlePlaybackReport_StopViaUniqueRouteDoesNotTearDown proves a delayed
// Stopped report cannot use a same-item route to tear down a newer play.
func TestHandlePlaybackReport_StopViaUniqueRouteDoesNotTearDown(t *testing.T) {
	handler, mgr, encodedItemID, sourceID := newReportLivenessHandler("upstream-1", true)

	req := httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Stopped", strings.NewReader(
		`{"PlaySessionId":"never-seen-psid","ItemId":"`+encodedItemID+`","MediaSourceId":"`+sourceID+`","PositionTicks":9000000000}`))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey,
		&Session{Token: "token-1", StreamAppUserID: 1, ProfileID: "profile-1"}))
	rec := httptest.NewRecorder()
	handler.HandleSessionPlayingStopped(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(mgr.stopCalls) != 0 {
		t.Fatalf("StopSession calls = %v, want none", mgr.stopCalls)
	}
	if _, ok := handler.playbackStore.Get("play-1"); !ok {
		t.Fatal("route-only Stopped report tore down the active play session")
	}
	if len(mgr.progressUpdates) != 0 {
		t.Fatalf("progress updates = %+v, want none", mgr.progressUpdates)
	}
}

// TestEnsureUpstreamPlayback_ReviveClosesStaleTranscode proves that when a
// reaped upstream session is recreated under the same play method, any
// transcode still keyed to the stale upstream id is closed first — otherwise
// a second ffmpeg would start alongside the orphaned one.
func TestEnsureUpstreamPlayback_ReviveClosesStaleTranscode(t *testing.T) {
	handler, mgr, _, _ := newReportLivenessHandler("upstream-reaped", false)
	// Stale transcode still keyed by the reaped id (never-started session; Close is a no-op).
	staleTranscode := &playback.TranscodeSession{}
	handler.tm.RegisterTranscodeSession("upstream-reaped", staleTranscode)

	playSession, _ := handler.playbackStore.Get("play-1")
	source := playSession.MediaSources[0]
	if _, err := handler.ensureUpstreamPlayback(context.Background(),
		&Session{Token: "token-1", StreamAppUserID: 1, ProfileID: "profile-1"},
		"play-1", source, "direct"); err != nil {
		t.Fatalf("ensureUpstreamPlayback: %v", err)
	}

	if mgr.startCalls != 1 {
		t.Fatalf("StartSession calls = %d, want 1", mgr.startCalls)
	}
	if handler.tm.GetTranscodeSession("upstream-reaped") != nil {
		t.Fatal("expected the stale transcode entry to be closed before recreating the upstream session")
	}
}

// TestHandlePlaybackReport_AliasResolvedAudioSelectionApplies proves an
// audio-track change carried by an alias-resolved report is applied: store
// mutations must key on the resolved play session id, not the client's own
// PlaySessionId (which is not a store key for Static direct play).
func TestHandlePlaybackReport_AliasResolvedAudioSelectionApplies(t *testing.T) {
	handler, mgr, _, sourceID := newReportLivenessHandler("upstream-1", true)
	if err := handler.playbackStore.Update("play-1", func(current *PlaybackSession) error {
		current.ClientPlaySessionID = "infuse-client-psid"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// testCompatSource pre-selects audio stream index 2; switch to index 1.
	rec := postProgressReport(handler,
		`{"PlaySessionId":"infuse-client-psid","MediaSourceId":"`+sourceID+`","AudioStreamIndex":1,"PositionTicks":600000000}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	updated, ok := handler.playbackStore.Get("play-1")
	if !ok {
		t.Fatal("expected play session in store")
	}
	if updated.MediaSources[0].SelectedAudioStreamIndex == nil || *updated.MediaSources[0].SelectedAudioStreamIndex != 1 {
		t.Fatalf("SelectedAudioStreamIndex = %v, want 1 (audio change must apply to the resolved session)", updated.MediaSources[0].SelectedAudioStreamIndex)
	}
	if len(mgr.audioTrackCalls) != 1 {
		t.Fatalf("upstream audio track calls = %d, want 1", len(mgr.audioTrackCalls))
	}
}

// TestHandlePlaybackReport_DuplicateAliasFallsBackToRoute proves a client that
// reuses one PlaySessionId across different items cannot misbind reports: the
// ambiguous alias is skipped and the report resolves by ItemId route instead,
// and a Stopped report with only the ambiguous alias (no ItemId) tears nothing
// down.
func TestHandlePlaybackReport_DuplicateAliasFallsBackToRoute(t *testing.T) {
	handler, mgr, encodedItemID, sourceID := newReportLivenessHandler("upstream-1", true)
	// Same client alias on a second live session for a DIFFERENT item.
	otherItemID := handler.codec.EncodeStringID(EncodedIDItem, "movie-2")
	handler.playbackStore.Put(PlaybackSession{
		ID:                  "play-2",
		CompatToken:         "token-1",
		ItemID:              "movie-2",
		RouteItemID:         otherItemID,
		ClientPlaySessionID: "reused-psid",
		UpstreamSessionID:   "upstream-2",
		UpstreamPlayMethod:  "direct",
	})
	mgr.sessions["upstream-2"] = &playback.Session{ID: "upstream-2", PlayMethod: playback.PlayDirect}
	if err := handler.playbackStore.Update("play-1", func(current *PlaybackSession) error {
		current.ClientPlaySessionID = "reused-psid"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Progress with the duplicate alias plus ItemId: must bind play-1 by route.
	rec := postProgressReport(handler,
		`{"PlaySessionId":"reused-psid","ItemId":"`+encodedItemID+`","MediaSourceId":"`+sourceID+`","PositionTicks":600000000}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(mgr.progressUpdates) != 1 || mgr.progressUpdates[0].sessionID != "upstream-1" {
		t.Fatalf("progress updates = %+v, want one update on upstream-1 via item route", mgr.progressUpdates)
	}

	// Stopped with only the duplicate alias: ambiguous, must tear nothing down.
	req := httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Stopped",
		strings.NewReader(`{"PlaySessionId":"reused-psid","PositionTicks":600000000}`))
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey,
		&Session{Token: "token-1", StreamAppUserID: 1, ProfileID: "profile-1"}))
	rr := httptest.NewRecorder()
	handler.HandleSessionPlayingStopped(rr, req)
	if len(mgr.stopCalls) != 0 {
		t.Fatalf("StopSession calls = %v, want none for an ambiguous duplicate alias", mgr.stopCalls)
	}
}

// TestHandlePlaybackReport_AliasContradictedByItemFallsBack proves an alias
// whose session disagrees with the report's ItemId is rejected (a stale or
// reused client id) and the report resolves by route instead.
func TestHandlePlaybackReport_AliasContradictedByItemFallsBack(t *testing.T) {
	handler, mgr, _, _ := newReportLivenessHandler("upstream-1", true)
	// Alias points at play-1 (movie-1), but the report is about movie-2.
	if err := handler.playbackStore.Update("play-1", func(current *PlaybackSession) error {
		current.ClientPlaySessionID = "stale-psid"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	otherItemID := handler.codec.EncodeStringID(EncodedIDItem, "movie-2")
	handler.playbackStore.Put(PlaybackSession{
		ID:                 "play-2",
		CompatToken:        "token-1",
		ItemID:             "movie-2",
		RouteItemID:        otherItemID,
		UpstreamSessionID:  "upstream-2",
		UpstreamPlayMethod: "direct",
	})
	mgr.sessions["upstream-2"] = &playback.Session{ID: "upstream-2", PlayMethod: playback.PlayDirect}

	rec := postProgressReport(handler,
		`{"PlaySessionId":"stale-psid","ItemId":"`+otherItemID+`","PositionTicks":600000000}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(mgr.progressUpdates) != 1 || mgr.progressUpdates[0].sessionID != "upstream-2" {
		t.Fatalf("progress updates = %+v, want one update on upstream-2 (the reported item)", mgr.progressUpdates)
	}
}

// racingStartSessionManager simulates a concurrent request winning the
// upstream-attach race: while this caller is inside StartSession, the store's
// play session is re-pointed at a different upstream id/method. winnerLocal
// says whether the winner attached in this process (so its native session is
// here) or on another replica.
type racingStartSessionManager struct {
	testCompatSessionManager
	store        CompatPlaybackStore
	winnerMethod string
	winnerLocal  bool
}

func (m *racingStartSessionManager) StartSession(userID int, profileID string, fileID int, method playback.PlayMethod, transcodeAudio bool) (*playback.Session, error) {
	_ = m.store.Update("play-1", func(current *PlaybackSession) error {
		current.UpstreamSessionID = "upstream-winner"
		current.UpstreamPlayMethod = m.winnerMethod
		return nil
	})
	if m.winnerLocal {
		if m.sessions == nil {
			m.sessions = make(map[string]*playback.Session)
		}
		m.sessions["upstream-winner"] = &playback.Session{ID: "upstream-winner", PlayMethod: method}
	}
	return m.testCompatSessionManager.StartSession(userID, profileID, fileID, method, transcodeAudio)
}

// A Jellyfin player that has the whole file only sends reports, so those of a
// play sent as one response count as playback progress, measured against the
// version it streams. An HLS play's do not.
func TestReportsOfSingleResponsePlaysArePlaybackProgress(t *testing.T) {
	for method, want := range map[string]bool{
		string(playback.PlayDirect):    true,
		string(playback.PlayRemux):     true,
		string(playback.PlayTranscode): false,
	} {
		t.Run(method, func(t *testing.T) {
			h, mgr, item, source := newReportLivenessHandler("upstream-1", true)
			stored, _ := h.playbackStore.Get("play-1")
			play := *stored
			play.UpstreamPlayMethod = method
			play.MediaSources[0].Version.Duration = 3600
			play.UpstreamMediaFileID = play.MediaSources[0].FileID
			h.playbackStore.Put(play)
			rec := postProgressReport(h, `{"PlaySessionId":"play-1","ItemId":"`+item+`","MediaSourceId":"`+source+`","PositionTicks":1200000000}`)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
			var wantReports []playback.PositionReport
			if want {
				wantReports = []playback.PositionReport{{Position: 120, Runtime: 3600}}
			}
			if !slices.Equal(mgr.positionReports, wantReports) {
				t.Fatalf("counted %+v, want %+v", mgr.positionReports, wantReports)
			}
		})
	}
}
