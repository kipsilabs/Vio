package playback_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/clientip"
	"github.com/Silo-Server/silo-server/internal/netaccess"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/policy"
	"github.com/Silo-Server/silo-server/internal/tonemap"
)

func TestSessionManager_PolicyAdmissionDeciderMatchesLegacy(t *testing.T) {
	pdp := newPlaybackPolicyPDP(t)
	ctx := context.Background()

	for _, maxStreams := range []int{0, 1, 2} {
		for _, maxTranscodes := range []int{0, 1, 2} {
			for _, activeStreams := range []int{0, 1, 2} {
				for _, activeTranscodes := range []int{0, 1, 2} {
					if activeTranscodes > activeStreams {
						continue
					}
					for _, method := range []playback.PlayMethod{playback.PlayDirect, playback.PlayTranscode} {
						name := fmt.Sprintf("streams_%d_transcodes_%d_active_%d_%d_method_%s",
							maxStreams, maxTranscodes, activeStreams, activeTranscodes, method)
						t.Run(name, func(t *testing.T) {
							limits := playback.SessionLimits{MaxStreams: maxStreams, MaxTranscodes: maxTranscodes}
							legacy := withFixedLimits(seededSessionManager(t, activeStreams, activeTranscodes), limits)
							withPolicy := withFixedLimits(seededSessionManager(t, activeStreams, activeTranscodes), limits)
							withPolicy.SetAdmissionDecider(policy.NewPlaybackAdmissionDecider(pdp))

							_, legacyErr := legacy.StartSessionWithContext(ctx, 1, "profile-1", 900, method, false)
							_, policyErr := withPolicy.StartSessionWithContext(ctx, 1, "profile-1", 900, method, false)
							if !sameAdmissionError(policyErr, legacyErr) {
								t.Fatalf("policy admission error = %v, want legacy %v", policyErr, legacyErr)
							}
						})
					}
				}
			}
		}
	}
}

func TestSessionManager_AdmissionDeciderErrorDenies(t *testing.T) {
	sm := playback.NewSessionManager(0, 0)
	sm.SetAdmissionDecider(func(context.Context, playback.AdmissionRequest) (playback.AdmissionDecision, error) {
		return playback.AdmissionDecision{}, errors.New("policy unavailable")
	})

	_, err := sm.StartSession(1, "profile-1", 100, playback.PlayDirect, false)
	if !errors.Is(err, playback.ErrPlaybackNotAllowed) {
		t.Fatalf("StartSession with failing decider = %v, want ErrPlaybackNotAllowed", err)
	}
}

func seededSessionManager(t *testing.T, activeStreams, activeTranscodes int) *playback.SessionManager {
	t.Helper()
	sm := playback.NewSessionManager(0, 0)
	for i := 0; i < activeTranscodes; i++ {
		mustStartSession(t, sm, 1, "profile-1", 100+i, playback.PlayTranscode, false)
	}
	for i := activeTranscodes; i < activeStreams; i++ {
		mustStartSession(t, sm, 1, "profile-1", 100+i, playback.PlayDirect, false)
	}
	return sm
}

// withFixedLimits gives every user of sm the same limits.
func withFixedLimits(sm *playback.SessionManager, limits playback.SessionLimits) *playback.SessionManager {
	sm.SetLimitProvider(func(context.Context, int) (playback.SessionLimits, error) {
		return limits, nil
	})
	return sm
}

func newPlaybackPolicyPDP(t *testing.T) *policy.PDP {
	t.Helper()
	engine, err := policy.NewEngine(context.Background())
	if err != nil {
		t.Fatalf("NewEngine() error: %v", err)
	}
	return policy.NewPDP(engine)
}

func sameAdmissionError(got, want error) bool {
	switch {
	case want == nil:
		return got == nil
	case errors.Is(want, playback.ErrTooManyStreams):
		return errors.Is(got, playback.ErrTooManyStreams)
	case errors.Is(want, playback.ErrTooManyTranscodes):
		return errors.Is(got, playback.ErrTooManyTranscodes)
	default:
		return errors.Is(got, want)
	}
}

func TestSessionManager_MultipleUsers(t *testing.T) {
	sm := playback.NewSessionManager(2, 1) // max 2 streams per user

	// User 1 fills their slots.
	mustStartSession(t, sm, 1, "profile-1", 100, playback.PlayDirect, false)
	mustStartSession(t, sm, 1, "profile-1", 101, playback.PlayDirect, false)

	// User 1 should be blocked.
	if _, err := sm.StartSession(1, "profile-1", 102, playback.PlayDirect, false); !errors.Is(err, playback.ErrTooManyStreams) {
		t.Errorf("User1 session 3 = %v, want ErrTooManyStreams", err)
	}

	// User 2 should be unaffected.
	mustStartSession(t, sm, 2, "profile-2", 200, playback.PlayDirect, false)
	mustStartSession(t, sm, 2, "profile-2", 201, playback.PlayTranscode, false)

	// Verify counts are isolated.
	if sm.ActiveCount(1) != 2 {
		t.Errorf("User1 ActiveCount = %d, want 2", sm.ActiveCount(1))
	}
	if sm.ActiveCount(2) != 2 {
		t.Errorf("User2 ActiveCount = %d, want 2", sm.ActiveCount(2))
	}
	if sm.TranscodeCount(1) != 0 {
		t.Errorf("User1 TranscodeCount = %d, want 0", sm.TranscodeCount(1))
	}
	if sm.TranscodeCount(2) != 1 {
		t.Errorf("User2 TranscodeCount = %d, want 1", sm.TranscodeCount(2))
	}
}

func TestSessionManager_GetUserSessions(t *testing.T) {
	sm := playback.NewSessionManager(5, 2)

	// Create sessions for two users.
	mustStartSession(t, sm, 1, "profile-1", 100, playback.PlayDirect, false)
	mustStartSession(t, sm, 1, "profile-1", 101, playback.PlayTranscode, false)
	mustStartSession(t, sm, 2, "profile-2", 200, playback.PlayDirect, false)

	user1Sessions := sm.GetUserSessions(1)
	if len(user1Sessions) != 2 {
		t.Errorf("User1 sessions = %d, want 2", len(user1Sessions))
	}

	user2Sessions := sm.GetUserSessions(2)
	if len(user2Sessions) != 1 {
		t.Errorf("User2 sessions = %d, want 1", len(user2Sessions))
	}

	// Non-existent user should return nil/empty.
	user3Sessions := sm.GetUserSessions(3)
	if len(user3Sessions) != 0 {
		t.Errorf("User3 sessions = %d, want 0", len(user3Sessions))
	}
}

func TestSessionManager_AllSessions(t *testing.T) {
	sm := playback.NewSessionManager(5, 2)

	// Empty manager returns empty slice.
	all := sm.AllSessions()
	if len(all) != 0 {
		t.Errorf("AllSessions on empty manager = %d, want 0", len(all))
	}

	// Start sessions for two users.
	s1 := mustStartSession(t, sm, 1, "profile-1", 100, playback.PlayDirect, false)
	s2 := mustStartSession(t, sm, 1, "profile-1", 101, playback.PlayRemux, false)
	s3 := mustStartSession(t, sm, 2, "profile-2", 200, playback.PlayTranscode, false)

	all = sm.AllSessions()
	if len(all) != 3 {
		t.Fatalf("AllSessions = %d, want 3", len(all))
	}

	// Verify sessions are returned (order is non-deterministic with maps).
	ids := map[string]bool{}
	for _, s := range all {
		ids[s.ID] = true
	}
	for _, expected := range []string{s1.ID, s2.ID, s3.ID} {
		if !ids[expected] {
			t.Errorf("AllSessions missing session %s", expected)
		}
	}

	// Verify returned sessions are copies (mutating shouldn't affect manager).
	all[0].Position = 999.0
	original, _ := sm.GetSession(all[0].ID)
	if original.Position == 999.0 {
		t.Error("AllSessions should return copies, but mutation propagated")
	}
}

func TestApplyReplacementIfRouteRejectsStalePredecessor(t *testing.T) {
	mgr := playback.NewSessionManager(0, 0)
	session := mustStartSession(t, mgr, 1, "profile-1", 42, playback.PlayRemux, true)
	if err := mgr.SetTranscodeRoute(session.ID, playback.TranscodeRoute{NodeURL: "http://old-node", TransportID: "old-transport"}); err != nil {
		t.Fatalf("SetTranscodeRoute: %v", err)
	}
	replacement := playback.SessionReplacement{
		EffectiveMediaFileID: 42,
		StreamState: playback.SessionStreamState{
			PlayMethod:           playback.PlayTranscode,
			BasePlayMethod:       playback.PlayRemux,
			TranscodeAudio:       true,
			TranscodeRouteSet:    true,
			SubtitleTrackIndex:   -1,
			TranscodeNodeURL:     "http://new-node",
			TranscodeTransportID: "new-transport",
		},
	}

	_, published, err := mgr.ApplyReplacementIfRoute(
		session.ID,
		playback.TranscodeRoute{NodeURL: "http://stale-node", TransportID: "stale-transport"},
		replacement,
	)
	if err != nil {
		t.Fatalf("ApplyReplacementIfRoute stale: %v", err)
	}
	if published {
		t.Fatal("stale predecessor unexpectedly published a replacement")
	}

	_, published, err = mgr.ApplyReplacementIfRoute(
		session.ID,
		playback.TranscodeRoute{NodeURL: "http://old-node", TransportID: "old-transport"},
		replacement,
	)
	if err != nil {
		t.Fatalf("ApplyReplacementIfRoute current: %v", err)
	}
	if !published {
		t.Fatal("current predecessor did not publish its replacement")
	}
	got := mustGetSession(t, mgr, session.ID)
	if got.TranscodeNodeURL != "http://new-node" || got.TranscodeTransportID != "new-transport" {
		t.Fatalf("transcode route = %q/%q", got.TranscodeNodeURL, got.TranscodeTransportID)
	}
}

// TestSessionReplacementAppliesAndRollsBackAtomically verifies failed replacement restores the prior stream.
func TestSessionReplacementAppliesAndRollsBackAtomically(t *testing.T) {
	manager := playback.NewSessionManager(0, 0)
	session, err := manager.StartSessionWithFiles(7, "profile-1", 42, 42, playback.PlayDirect, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateStreamState(session.ID, playback.SessionStreamState{
		PlayMethod:             playback.PlayDirect,
		BasePlayMethod:         playback.PlayDirect,
		AudioTrackIndex:        0,
		TranscodeRouteSet:      true,
		SubtitleTrackIndex:     -1,
		StreamBitrateKbps:      8_000,
		SourceAudioChannels:    6,
		TranscodeHWAccel:       "qsv",
		ToneMapMode:            tonemap.ModeHardware,
		TranscodeNodeURL:       "http://old-node",
		TranscodeTransportID:   "old-transport",
		RoutingNetworkProvider: new("tailscale"),
	}); err != nil {
		t.Fatal(err)
	}
	position := 321.5
	rollback, err := manager.ApplyReplacement(session.ID, playback.SessionReplacement{
		EffectiveMediaFileID: 84,
		StreamState: playback.SessionStreamState{
			PlayMethod:             playback.PlayTranscode,
			BasePlayMethod:         playback.PlayTranscode,
			AudioTrackIndex:        2,
			TranscodeAudio:         true,
			TranscodeRouteSet:      true,
			SubtitleTrackIndex:     1,
			StreamBitrateKbps:      3_500,
			SourceAudioChannels:    8,
			TranscodeHWAccel:       "none",
			ToneMapMode:            tonemap.ModeSoftware,
			TranscodeNodeURL:       "http://new-node",
			TranscodeTransportID:   "new-transport",
			RoutingNetworkProvider: new(""),
		},
		PositionSeconds: &position,
		IsPaused:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	replaced := mustGetSession(t, manager, session.ID)
	if replaced.MediaFileID != 84 || replaced.PlayMethod != playback.PlayTranscode || replaced.AudioTrackIndex != 2 ||
		replaced.SourceAudioChannels != 8 || replaced.RoutingNetworkProvider == nil || *replaced.RoutingNetworkProvider != "" ||
		replaced.TranscodeNodeURL != "http://new-node" || replaced.TranscodeHWAccel != "none" || replaced.ToneMapMode != "software" || replaced.Position != position || !replaced.IsPaused {
		t.Fatalf("replacement session = %#v", replaced)
	}
	if err := manager.RollbackReplacement(session.ID, rollback); err != nil {
		t.Fatal(err)
	}
	restored := mustGetSession(t, manager, session.ID)
	if restored.MediaFileID != 42 || restored.PlayMethod != playback.PlayDirect || restored.AudioTrackIndex != 0 ||
		restored.SourceAudioChannels != 6 || restored.RoutingNetworkProvider == nil || *restored.RoutingNetworkProvider != "tailscale" ||
		restored.TranscodeNodeURL != "http://old-node" || restored.TranscodeTransportID != "old-transport" ||
		restored.TranscodeHWAccel != "qsv" || restored.ToneMapMode != "hardware" ||
		restored.Position != 0 || restored.IsPaused {
		t.Fatalf("restored session = %#v", restored)
	}
}

// A failed transcode session idle past the active grace is already absent from
// the live counts; replacement admission must exclude that session explicitly
// rather than decrement the totals, or the decrement frees a slot that belongs
// to another live transcode.
func TestCheckReplacementAllowedExcludesOnlyTheReplacedSession(t *testing.T) {
	sm := playback.NewSessionManager(10, 2)
	sm.SetLivenessGracePeriods(time.Hour, 2*time.Hour)

	failed := mustStartSession(t, sm, 1, "profile-1", 100, playback.PlayTranscode, false)
	// Age the failed session past the active grace so it no longer counts.
	failed.LastActivityAt = time.Now().Add(-2 * time.Hour)
	failed.UpdatedAt = failed.LastActivityAt
	failed.PlanCommittedAt = failed.LastActivityAt

	for i := 0; i < 2; i++ {
		mustStartSession(t, sm, 1, "profile-1", 200+i, playback.PlayTranscode, false)
	}

	if err := sm.CheckReplacementAllowed(context.Background(), failed.ID, playback.PlayTranscode, false); !errors.Is(err, playback.ErrTooManyTranscodes) {
		t.Fatalf("CheckReplacementAllowed = %v, want ErrTooManyTranscodes (both slots are held by live sessions)", err)
	}
}

func TestSessionManagerConfirmedPauseFencesOnlyAcceptedSamples(t *testing.T) {
	m := playback.NewSessionManager(0, 0)
	s := mustStartSession(t, m, 1, "profile-1", 100, playback.PlayDirect, false)
	if _, err := m.SetPaused(s.ID, true, 1, nil); err != nil {
		t.Fatal(err)
	}
	// Even a confirmation of the same state advances the fence.
	if changed, err := m.SetPaused(s.ID, true, 2, nil); err != nil || changed {
		t.Fatalf("same-state confirmation = %v, %v", changed, err)
	}
	if err := m.UpdateProgressSample(s.ID, playback.ProgressSampleV3{Sequence: 2, Position: 42}); err != nil {
		t.Fatal(err)
	}
	current, err := m.GetSession(s.ID)
	if err != nil || !current.IsPaused || current.Position != 42 {
		t.Fatalf("accepted sample replay = %+v, %v", current, err)
	}
	if err := m.UpdateProgressSample(s.ID, playback.ProgressSampleV3{Sequence: 3, Position: 43}); err != nil {
		t.Fatal(err)
	}
	// An older/default sequence cannot weaken the earlier fence.
	if _, err := m.SetPaused(s.ID, false, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateProgressSample(s.ID, playback.ProgressSampleV3{Sequence: 2, Position: 44, IsPaused: true}); err != nil {
		t.Fatal(err)
	}
	current, err = m.GetSession(s.ID)
	if err != nil || current.IsPaused || current.Position != 44 {
		t.Fatalf("newer progress and retained fence = %+v, %v", current, err)
	}
}

func mustStartSession(t *testing.T, sm *playback.SessionManager, userID int, profileID string, fileID int, method playback.PlayMethod, transcodeAudio bool) *playback.Session {
	t.Helper()
	session, err := sm.StartSession(userID, profileID, fileID, method, transcodeAudio)
	if err != nil {
		t.Fatalf("StartSession(user %d, file %d, %s): %v", userID, fileID, method, err)
	}
	return session
}

func mustGetSession(t *testing.T, sm *playback.SessionManager, sessionID string) *playback.Session {
	t.Helper()
	session, err := sm.GetSession(sessionID)
	if err != nil {
		t.Fatalf("GetSession(%s): %v", sessionID, err)
	}
	return session
}
