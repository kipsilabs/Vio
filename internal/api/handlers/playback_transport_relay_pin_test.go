package handlers

import (
	"context"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/remotestream"
)

// TestLivePinnedAnchorInputUsesRememberedRelay pins the replan reuse: when the
// generation that owned the relay has already stopped, a seek still uses the
// remembered registration while it is live and still names the same candidate.
func TestLivePinnedAnchorInputUsesRememberedRelay(t *testing.T) {
	relay := remotestream.NewRelay()
	t.Cleanup(func() { _ = relay.Close(context.Background()) })
	const relayURL = "http://127.0.0.1:1/source/token/stream"
	h := &PlaybackHandler{
		RemoteStreamRelay: relay,
		tm:                playback.NewTranscodeManager(),
		RelayRegistrationStatus: func(string) remotestream.RegistrationStatus {
			return remotestream.RegistrationLive
		},
	}
	session := &playback.Session{ID: "session-pin", VirtualSourceURI: "virtual://movie/tt-pin?result=abc"}
	file := &models.MediaFile{ID: 7, FilePath: "virtual://movie/tt-pin?result=abc"}
	h.rememberVirtualRelayPin(session.ID, relayURL, file.FilePath)

	got, ok := h.livePinnedAnchorInputV3(session, file)
	if !ok || got != relayURL {
		t.Fatalf("live anchor input = %q ok=%t, want the remembered relay", got, ok)
	}

	// A different candidate must not reuse the pin.
	other := &models.MediaFile{ID: 8, FilePath: "virtual://movie/tt-pin?result=other"}
	if got, ok := h.livePinnedAnchorInputV3(session, other); ok {
		t.Fatalf("reused %q for a different candidate", got)
	}
}

// TestLivePinnedAnchorInputFallsBackToRememberedRelayWhenRunningInputIsVirtual
// pins the production shape of a virtual local transport: the running session
// stores the provider-neutral URI, not the relay URL it actually reads, so a
// seek must still reuse the remembered live registration instead of paying a
// provider resolve.
func TestLivePinnedAnchorInputFallsBackToRememberedRelayWhenRunningInputIsVirtual(t *testing.T) {
	relay := remotestream.NewRelay()
	t.Cleanup(func() { _ = relay.Close(context.Background()) })
	const relayURL = "http://127.0.0.1:1/source/token/stream"
	h := &PlaybackHandler{
		RemoteStreamRelay: relay,
		tm:                playback.NewTranscodeManager(),
		RelayRegistrationStatus: func(string) remotestream.RegistrationStatus {
			return remotestream.RegistrationLive
		},
	}
	const sessionURI = "virtual://series/tmdb/259140/1/7?result=abc"
	session := &playback.Session{ID: "session-pin-running", VirtualSourceURI: sessionURI}
	file := &models.MediaFile{ID: 7, FilePath: "virtual://series/tt32766897/1/7?result=abc"}
	h.rememberVirtualRelayPin(session.ID, relayURL, sessionURI)

	running, err := playback.NewReadyTranscodeSessionForTesting(t.TempDir(), playback.TranscodeOpts{
		InputPath: sessionURI, SessionID: session.ID, TargetCodecVideo: "copy", TargetCodecAudio: "copy",
	})
	if err != nil {
		t.Fatalf("ready transcode session: %v", err)
	}
	h.tm.RegisterTranscodeSession(session.ID, running)
	t.Cleanup(func() { h.tm.CloseTranscodeSession(session.ID, "") })

	got, ok := h.livePinnedAnchorInputV3(session, file)
	if !ok || got != relayURL {
		t.Fatalf("live anchor input = %q ok=%t, want the remembered relay %q", got, ok, relayURL)
	}
}
