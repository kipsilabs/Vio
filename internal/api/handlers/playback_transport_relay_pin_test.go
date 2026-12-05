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
