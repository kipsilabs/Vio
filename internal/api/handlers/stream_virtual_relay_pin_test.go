package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/remotestream"
)

// The two small Matroska fixtures carry different SubRip cue text, so a serve
// that reads the wrong release is visible in the response body. They are the
// same ones the index-reader tests use.
const (
	subtitlePinFixtureOld = "../../scanner/testdata/subtitles.mkv"
	subtitlePinFixtureNew = "../../scanner/testdata/subtitles-bcp47.mkv"
)

type sessionRelayPinFixture struct {
	handler   *StreamHandler
	manager   *playback.SessionManager
	session   *playback.Session
	fileOld   *models.MediaFile
	fileNew   *models.MediaFile
	serverOld *httptest.Server
	serverNew *httptest.Server
	// opensOld/opensNew count provider requests; resolves counts provider
	// listing calls (the "fresh open" this change removes).
	opensOld atomic.Int64
	opensNew atomic.Int64
	resolves atomic.Int64
	dir      string
	ffmpeg   string
}

func newSessionRelayPinFixture(t *testing.T) *sessionRelayPinFixture {
	t.Helper()
	dir := t.TempDir()
	f := &sessionRelayPinFixture{dir: dir, ffmpeg: filepath.Join(dir, "ffmpeg")}

	// FFmpeg reads the subtitle-only Matroska stream from stdin and answers VTT
	// whose cue names the release the bytes came from.
	writeExecutableScript(t, f.ffmpeg, `#!/bin/sh
tmp=$(mktemp)
cat > "$tmp"
printf 'WEBVTT\n\n00:00:00.000 --> 00:00:01.000\n'
if grep -aq 'Hello' "$tmp"; then printf 'old\n'
elif grep -aq 'Ola' "$tmp"; then printf 'new\n'
else printf 'unknown\n'
fi
rm -f "$tmp"
`)
	// The index reader asks ffprobe for the source start time; the layout probe
	// asks for the live stream list. The fixture's rows carry the matching
	// inventory, so both answers come from the same script.
	newLayout, err := json.Marshal(map[string]any{"streams": []map[string]any{{
		"index":      1,
		"codec_name": "subrip",
		"codec_type": "subtitle",
		"tags":       map[string]string{"language": "por"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	writeExecutableScript(t, filepath.Join(dir, "ffprobe"), `#!/bin/sh
case "$*" in
  *format=start_time*) printf '0\n' ;;
  *) printf '%s' '`+string(newLayout)+`' ;;
esac
`)

	oldBytes, err := os.ReadFile(subtitlePinFixtureOld)
	if err != nil {
		t.Fatal(err)
	}
	newBytes, err := os.ReadFile(subtitlePinFixtureNew)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(data []byte, opens *atomic.Int64) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			opens.Add(1)
			w.Header().Set("Content-Type", "video/x-matroska")
			http.ServeContent(w, r, "media.mkv", time.Unix(1_700_000_000, 0), bytes.NewReader(data))
		}))
	}
	f.serverOld = serve(oldBytes, &f.opensOld)
	f.serverNew = serve(newBytes, &f.opensNew)
	t.Cleanup(f.serverOld.Close)
	t.Cleanup(f.serverNew.Close)

	const (
		oldURI = "virtual://movie/relay-pin?result=old-release"
		newURI = "virtual://movie/relay-pin?result=new-release"
	)
	f.fileOld = &models.MediaFile{
		ID: 91, ContentID: "movie-relay-pin", FilePath: oldURI,
		FileSize:                   1,
		SubtitleTracks:             []models.SubtitleTrack{{Index: 0, Codec: "subrip", Language: "eng"}},
		VirtualOwnerInstallationID: 5,
	}
	f.fileNew = &models.MediaFile{
		ID: 92, ContentID: "movie-relay-pin", FilePath: newURI,
		FileSize: 1,
		// The BCP-47 fixture carries two Portuguese SubRip tracks; pin the
		// container track number so the index reader's ordinal match is
		// unambiguous.
		SubtitleTracks:             []models.SubtitleTrack{{Index: 0, ContainerTrackID: "2", Codec: "subrip", Language: "por"}},
		VirtualOwnerInstallationID: 5,
	}

	f.manager = playback.NewSessionManager(0, 0)
	session, err := f.manager.StartSession(1, "profile-1", f.fileOld.ID, playback.PlayDirect, false)
	if err != nil {
		t.Fatal(err)
	}
	f.session = session
	f.bindSession(t, f.fileOld)

	f.handler = NewStreamHandler(f.manager, mapPlaybackFileResolver{files: map[int]*models.MediaFile{
		f.fileOld.ID: f.fileOld,
		f.fileNew.ID: f.fileNew,
	}})
	f.handler.PlaybackConfig = playbackTestConfig(f.ffmpeg, dir)
	f.handler.SubtitleCache = playback.NewSubtitleCache(func() string { return dir })
	f.handler.SubtitleCache.SetEmbeddedSource(playback.NewIndexedSubtitleSource(func() string { return f.ffmpeg }))
	f.handler.RemoteStreamRelay = remotestream.NewRelay()
	t.Cleanup(func() { _ = f.handler.RemoteStreamRelay.Close(context.Background()) })
	f.handler.AllowPrivateStreams = func(int) bool { return true }
	f.handler.VirtualMediaDetailedResolver = VirtualMediaDetailedResolverFunc(func(_ context.Context, uri string, _ int, _ int, _ string, _ bool, _ []string, _ string) (ResolvedVirtualMedia, error) {
		f.resolves.Add(1)
		switch uri {
		case oldURI:
			return ResolvedVirtualMedia{URL: f.serverOld.URL + "/old.mkv", URI: uri, CandidateID: "old-release"}, nil
		case newURI:
			return ResolvedVirtualMedia{URL: f.serverNew.URL + "/new.mkv", URI: uri, CandidateID: "new-release"}, nil
		default:
			return ResolvedVirtualMedia{}, fmt.Errorf("unexpected virtual URI %q", uri)
		}
	})
	t.Cleanup(f.handler.waitForBackgroundSubtitleWarms)
	return f
}

// bindSession writes the binding and the evidence the serve path needs to
// trust the plan-time inventory (so a fixture test without rotation skips the
// live layout probe).
func (f *sessionRelayPinFixture) bindSession(t *testing.T, file *models.MediaFile) {
	t.Helper()
	if err := f.manager.UpdateStreamState(f.session.ID, playback.SessionStreamState{
		VirtualSourceSet:                           true,
		VirtualSourceURI:                           file.FilePath,
		VirtualSourceOwnerInstallationID:           file.VirtualOwnerInstallationID,
		VirtualSubtitleEvidenceSet:                 true,
		VirtualSubtitleTracks:                      file.SubtitleTracks,
		VirtualSubtitleEvidenceURI:                 file.FilePath,
		VirtualSubtitleEvidenceFileID:              file.ID,
		VirtualSubtitleEvidenceOwnerInstallationID: file.VirtualOwnerInstallationID,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *sessionRelayPinFixture) rotateToNewRelease(t *testing.T) {
	t.Helper()
	// A rotation the serve layer follows: the binding and the plan-time evidence
	// move to the new candidate together, as a replan does. The generation
	// advances, which is the fence the pin must honor.
	if err := f.manager.UpdateStreamState(f.session.ID, playback.SessionStreamState{
		VirtualSourceSet:                           true,
		VirtualSourceURI:                           f.fileNew.FilePath,
		VirtualSourceOwnerInstallationID:           f.fileNew.VirtualOwnerInstallationID,
		VirtualSubtitleEvidenceSet:                 true,
		VirtualSubtitleTracks:                      f.fileNew.SubtitleTracks,
		VirtualSubtitleEvidenceURI:                 f.fileNew.FilePath,
		VirtualSubtitleEvidenceFileID:              f.fileNew.ID,
		VirtualSubtitleEvidenceOwnerInstallationID: f.fileNew.VirtualOwnerInstallationID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.SetEffectiveMediaFileID(f.session.ID, f.fileNew.ID); err != nil {
		t.Fatal(err)
	}
}

func (f *sessionRelayPinFixture) requestSubtitle(sessionID string, fileID int) *httptest.ResponseRecorder {
	target := "/stream/" + sessionID + "/subtitles/0.vtt?file_id=" + strconv.Itoa(fileID)
	response := httptest.NewRecorder()
	f.handler.HandleSubtitle(response, playbackTestRequest(http.MethodGet, target, nil,
		map[string]string{"session_id": sessionID, "track": "0.vtt"}))
	return response
}

func (f *sessionRelayPinFixture) pinCount() int {
	f.handler.virtualRelayPins.mu.Lock()
	defer f.handler.virtualRelayPins.mu.Unlock()
	return len(f.handler.virtualRelayPins.pins)
}

func (f *sessionRelayPinFixture) waitForPins(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f.pinCount() == want {
			return
		}
		time.Sleep(5 * time.Millisecond) //nolint:forbidigo // Polls the pin registry: teardown drops it on the manager's watch goroutine.
	}
	t.Fatalf("session relay pins = %d, want %d", f.pinCount(), want)
}

func (f *sessionRelayPinFixture) waitForRegistrations(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f.handler.RemoteStreamRelay.ActiveRegistrations() == want {
			return
		}
		time.Sleep(5 * time.Millisecond) //nolint:forbidigo // Polls the pin registry: teardown drops it on the manager's watch goroutine.
	}
	t.Fatalf("relay registrations = %d, want %d", f.handler.RemoteStreamRelay.ActiveRegistrations(), want)
}

// Two subtitle requests for one unchanged binding must reuse the relay
// registration: one provider listing, one upstream open, and no new
// registration for the second request. That stable URL is what makes the
// embedded-subtitle index cache hit instead of re-opening the provider.
func TestVirtualSubtitleRelayPinReusesRegistrationAcrossRequests(t *testing.T) {
	f := newSessionRelayPinFixture(t)

	first := f.requestSubtitle(f.session.ID, f.fileOld.ID)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "old") {
		t.Fatalf("first subtitle = %d %q, want 200 with the old release cue", first.Code, first.Body.String())
	}
	if got := f.resolves.Load(); got != 1 {
		t.Fatalf("provider resolves after first request = %d, want 1", got)
	}
	firstOpens := f.opensOld.Load()
	if firstOpens == 0 {
		t.Fatal("first request never opened the upstream")
	}
	registered := f.handler.RemoteStreamRelay.ActiveRegistrations()
	if registered != 1 {
		t.Fatalf("registrations after first request = %d, want 1", registered)
	}

	second := f.requestSubtitle(f.session.ID, f.fileOld.ID)
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), "old") {
		t.Fatalf("second subtitle = %d %q, want 200 with the old release cue", second.Code, second.Body.String())
	}
	if got := f.resolves.Load(); got != 1 {
		t.Fatalf("provider resolves after second request = %d, want 1; the pinned relay was not reused", got)
	}
	if got := f.handler.RemoteStreamRelay.ActiveRegistrations(); got != registered {
		t.Fatalf("registration delta after second request = %d, want 0", got-registered)
	}
	if got := f.opensOld.Load(); got != firstOpens {
		t.Fatalf("upstream opens after second request = %d, want the first request's %d; the index cache missed", got, firstOpens)
	}
}

// A rotated binding must never be read through the previous release's token.
// The pin is dropped, the current binding is re-pinned, and the next request
// reuses the new pin. Without the pin the third request resolves a third time;
// with an unfenced pin the second request would read the old release.
func TestVirtualSubtitleRelayPinFencesBindingRotation(t *testing.T) {
	f := newSessionRelayPinFixture(t)

	first := f.requestSubtitle(f.session.ID, f.fileOld.ID)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "old") {
		t.Fatalf("first subtitle = %d %q, want 200 with the old release cue", first.Code, first.Body.String())
	}
	oldOpens := f.opensOld.Load()
	if got := f.resolves.Load(); got != 1 {
		t.Fatalf("provider resolves after first request = %d, want 1", got)
	}

	f.rotateToNewRelease(t)

	second := f.requestSubtitle(f.session.ID, f.fileNew.ID)
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), "new") {
		t.Fatalf("subtitle after rotation = %d %q, want 200 with the new release cue", second.Code, second.Body.String())
	}
	if got := f.resolves.Load(); got != 2 {
		t.Fatalf("provider resolves after rotation = %d, want 2; the stale pin was not replaced", got)
	}
	if got := f.opensOld.Load(); got != oldOpens {
		t.Fatalf("old release opened again after rotation: %d -> %d", oldOpens, got)
	}
	if f.opensNew.Load() == 0 {
		t.Fatal("new release was never opened after rotation")
	}

	// The re-pinned binding is reused like any other.
	third := f.requestSubtitle(f.session.ID, f.fileNew.ID)
	if third.Code != http.StatusOK || !strings.Contains(third.Body.String(), "new") {
		t.Fatalf("third subtitle = %d %q, want 200 with the new release cue", third.Code, third.Body.String())
	}
	if got := f.resolves.Load(); got != 2 {
		t.Fatalf("provider resolves after third request = %d, want 2; the new binding was not pinned", got)
	}
}

// Session teardown drops the holder reference but must not release the relay
// registration out from under an extraction that is already reading it.
func TestVirtualSubtitleRelayPinTeardownWaitsForInFlightAttach(t *testing.T) {
	f := newSessionRelayPinFixture(t)

	gate := filepath.Join(f.dir, "ffmpeg.gate")
	started := filepath.Join(f.dir, "ffmpeg.started")
	writeExecutableScript(t, f.ffmpeg, `#!/bin/sh
cat > /dev/null
touch '`+started+`'
while [ ! -f '`+gate+`' ]; do sleep 0.01; done
printf 'WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nold\n'
`)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- f.requestSubtitle(f.session.ID, f.fileOld.ID)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("subtitle extraction never started")
		}
		time.Sleep(5 * time.Millisecond) //nolint:forbidigo // Polls the fake encoder's observable start marker.
	}
	if got := f.handler.RemoteStreamRelay.ActiveRegistrations(); got != 1 {
		t.Fatalf("registrations while serving = %d, want 1", got)
	}

	if err := f.manager.StopSession(f.session.ID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	f.waitForPins(t, 0)

	// The holder is gone, but the in-flight attach still owns a reference, so
	// the relay entry must survive until the read drains.
	if got := f.handler.RemoteStreamRelay.ActiveRegistrations(); got != 1 {
		t.Fatalf("registrations after session teardown = %d, want 1 while the read is in flight", got)
	}

	if err := os.WriteFile(gate, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-done:
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "old") {
			t.Fatalf("in-flight subtitle = %d %q, want a clean 200", response.Code, response.Body.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("in-flight subtitle did not finish after the upstream was released")
	}
	f.waitForRegistrations(t, 0)
}
