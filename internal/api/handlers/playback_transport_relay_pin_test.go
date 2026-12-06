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

// TestVirtualKeyframeIndexIdentity pins the cache key shared by the start's
// prewarm and the seek's lookup: two spellings of the same concrete pick must
// share one index, while a different pick (or a local path) stays distinct.
func TestVirtualKeyframeIndexIdentity(t *testing.T) {
	// One file row spelled two ways must share a single warmed index.
	a := virtualKeyframeIndexIdentity(7, "virtual://series/tt32766897/1/7?result=abc")
	b := virtualKeyframeIndexIdentity(7, "virtual://series/tmdb/259140/1/7?profile=1080p&result=abc")
	if a == "" || a != b {
		t.Fatalf("identities differ for one pick: %q vs %q", a, b)
	}
	// A renumbered listing for the same row stays distinct.
	if other := virtualKeyframeIndexIdentity(7, "virtual://series/tt32766897/1/7?result=def"); other == a {
		t.Fatalf("different picks share identity %q", other)
	}
	// A provider id reused by another row must not share its global index.
	if otherRow := virtualKeyframeIndexIdentity(8, "virtual://series/tt32766897/1/7?result=abc"); otherRow == a {
		t.Fatalf("different media rows share identity %q despite the same provider id", otherRow)
	}
	if local := virtualKeyframeIndexIdentity(0, "/media/movie.mkv"); local != "/media/movie.mkv" {
		t.Fatalf("local path identity = %q", local)
	}
}

// TestWarmVirtualCopySeekIndex pins the start-time hook for a transport whose
// input was already resolved: the live registration is remembered under the
// session's virtual identity so the first seek can reuse it.
func TestWarmVirtualCopySeekIndex(t *testing.T) {
	relay := remotestream.NewRelay()
	t.Cleanup(func() { _ = relay.Close(context.Background()) })
	const relayURL = "http://127.0.0.1:1/source/token/stream"
	h := &PlaybackHandler{
		RemoteStreamRelay: relay,
		RelayRegistrationStatus: func(url string) remotestream.RegistrationStatus {
			if url == relayURL {
				return remotestream.RegistrationLive
			}
			return remotestream.RegistrationAbsent
		},
	}
	canonical := "virtual://series/tmdb/259140/1/7?result=warmhook9f3c1"
	started, err := playback.NewReadyTranscodeSessionForTesting(t.TempDir(), playback.TranscodeOpts{
		InputPath: relayURL, CanonicalInputPath: canonical, SessionID: "session-warm", TargetCodecVideo: "copy",
	})
	if err != nil {
		t.Fatalf("ready transcode session: %v", err)
	}
	// The caller's pre-start input is the provider URL; the started transport
	// rewrites it to the loopback relay registration the prewarm must read.
	h.warmVirtualCopySeekIndex(context.Background(), playback.TranscodeOpts{
		InputPath: "https://provider.example/stream", SessionID: "session-warm", TargetCodecVideo: "copy",
	}, started)
	url, uri, ok := h.recalledVirtualRelayPin("session-warm")
	if !ok || url != relayURL || uri != canonical {
		t.Fatalf("pin = %q %q ok=%t, want the live registration and canonical identity", url, uri, ok)
	}

	// A transcode is not a copy-video transport; it must not warm or pin.
	h.warmVirtualCopySeekIndex(context.Background(), playback.TranscodeOpts{
		InputPath: relayURL, SessionID: "session-transcode", TargetCodecVideo: "libx264", CanonicalInputPath: canonical,
	}, nil)
	if _, _, ok := h.recalledVirtualRelayPin("session-transcode"); ok {
		t.Fatal("warmed a transcode transport")
	}
}
