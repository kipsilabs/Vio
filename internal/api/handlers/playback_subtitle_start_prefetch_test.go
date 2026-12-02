//nolint:misspell // the ASS fixture carries the format's Dialogue event keyword
package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/remotestream"
)

const virtualStartWarmVTT = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nwarmed\n"

const virtualStartWarmASS = `[Script Info]
ScriptType: v4.00+
[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,Arial,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,2,0,2,10,10,10,1
[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,warmed
`

// startWarmCountingSource reads every window through the relay URL the handler
// resolved, so an upstream request is the observable cost of a cold read. The
// fake FFmpeg below ignores the bytes; the count is what the test asserts.
type startWarmCountingSource struct {
	mu      sync.Mutex
	windows int
}

func (s *startWarmCountingSource) Window(ctx context.Context, path string, _ playback.EmbeddedSubtitleRef, _, _ time.Duration) (*playback.SubtitlePacketInput, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", "bytes=0-3")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("relay window read: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.windows++
	s.mu.Unlock()
	return &playback.SubtitlePacketInput{
		Stream: func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		},
		StreamFormat: "matroska",
	}, nil
}

func (s *startWarmCountingSource) WholeTrack(context.Context, string, playback.EmbeddedSubtitleRef) (*playback.SubtitlePacketInput, error) {
	return nil, errors.New("the start warm reads windows")
}

func (s *startWarmCountingSource) DemuxCopy(context.Context, string, playback.EmbeddedSubtitleRef) (playback.DemuxCopy, error) {
	return playback.DemuxCopy{}, errors.New("not kept")
}

func (s *startWarmCountingSource) KeepDemuxed(context.Context, string, playback.EmbeddedSubtitleRef, playback.DemuxCopy, int64, time.Time) error {
	return errors.New("not kept")
}

func (s *startWarmCountingSource) windowReads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.windows
}

// writeStartWarmFFmpeg writes a stand-in FFmpeg that drains the packet pipe and
// emits one cue. The build image has no FFmpeg, and the test is about the cache
// and the relay, not about FFmpeg demuxing.
func writeStartWarmFFmpeg(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\ncat >/dev/null\ncase \" $* \" in\n*' -f ass '*) cat <<'SUBTITLE_EOF'\n" + virtualStartWarmASS + "SUBTITLE_EOF\n;;\n*) cat <<'SUBTITLE_EOF'\n" + virtualStartWarmVTT + "SUBTITLE_EOF\n;;\nesac\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write stand-in ffmpeg: %v", err)
	}
	return path
}

type virtualStartWarmFixture struct {
	handler       *PlaybackHandler
	cache         *playback.SubtitleCache
	source        *startWarmCountingSource
	session       *playback.Session
	file          *models.MediaFile
	relayURL      string
	upstreamOpens *atomic.Int64
	resolverCalls *atomic.Int64
	probeCalls    *atomic.Int64
}

// newVirtualStartWarmFixture starts a virtual session whose provider URL is a
// fake upstream behind the real relay. The upstream counts every range open,
// and the relay registration is held by the test so the warm's resolve and a
// later serve both land on the same content-key entry.
func newVirtualStartWarmFixture(t *testing.T) *virtualStartWarmFixture {
	t.Helper()
	var upstreamOpens atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamOpens.Add(1)
		http.ServeContent(w, r, "release.mkv", time.Time{}, bytes.NewReader(bytes.Repeat([]byte("media"), 64)))
	}))
	t.Cleanup(upstream.Close)

	relay := remotestream.NewRelay()
	t.Cleanup(func() { _ = relay.Close(context.Background()) })
	relayURL, releaseRelay, err := relay.RegisterInsecure(context.Background(), upstream.URL)
	if err != nil {
		t.Fatalf("register fake upstream: %v", err)
	}
	t.Cleanup(releaseRelay)

	cacheDir := t.TempDir()
	cache := playback.NewSubtitleCache(func() string { return cacheDir })
	source := &startWarmCountingSource{}
	cache.SetEmbeddedSource(source)

	session := &playback.Session{
		ID:               "virtual-start-warm-session",
		UserID:           1,
		ProfileID:        "profile-1",
		MediaFileID:      42,
		PlayMethod:       playback.PlayTranscode,
		VirtualSourceURI: "virtual://series/tmdb/259140/1/3?result=candidate",
	}
	sessions := playback.NewSessionManager(0, 0)
	sessions.RegisterReconstructed(session)

	handler := NewPlaybackHandler(sessions)
	handler.SubtitleCache = cache
	handler.RemoteStreamRelay = relay
	handler.AllowPrivateStreams = func(int) bool { return true }
	handler.PlaybackConfig = func() config.PlaybackConfig {
		return config.PlaybackConfig{FFmpegPath: writeStartWarmFFmpeg(t)}
	}
	var resolverCalls, probeCalls atomic.Int64
	handler.VirtualMediaResolver = VirtualMediaResolverFunc(func(context.Context, string, int, int, string) (string, error) {
		resolverCalls.Add(1)
		return upstream.URL, nil
	})
	handler.SubtitleLayoutProbe = func(context.Context, string, string, time.Duration) ([]models.SubtitleTrack, error) {
		probeCalls.Add(1)
		return []models.SubtitleTrack{
			{Index: 0, Codec: "ass", Language: "eng"},
			{Index: 1, Codec: "subrip", Language: "fra"},
			// A bitmap track is advertised too: the warm must leave it to its
			// own page path.
			{Index: 2, Codec: "hdmv_pgs_subtitle", Language: "deu"},
		}, nil
	}

	file := &models.MediaFile{
		ID:                         42,
		FilePath:                   session.VirtualSourceURI,
		VirtualOwnerInstallationID: 7,
		SubtitleTracks: []models.SubtitleTrack{
			{Index: 0, Codec: "ass", Language: "eng"},
			{Index: 1, Codec: "subrip", Language: "fra"},
			{Index: 2, Codec: "hdmv_pgs_subtitle", Language: "deu"},
		},
	}
	return &virtualStartWarmFixture{
		handler:       handler,
		cache:         cache,
		source:        source,
		session:       session,
		file:          file,
		relayURL:      relayURL,
		upstreamOpens: &upstreamOpens,
		resolverCalls: &resolverCalls,
		probeCalls:    &probeCalls,
	}
}

func virtualStartWarmResult() playback.PlannerResultV3 {
	return playback.PlannerResultV3{
		Plan:               &playback.PlanV3{},
		PlayMethod:         playback.PlayTranscode,
		SubtitleTrackIndex: -1,
	}
}

func waitStartWarm(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("virtual start warm did not settle")
	}
}

func virtualStartWarmBodyFor(codec string) string {
	if playback.IsASS(codec) {
		return virtualStartWarmASS
	}
	return virtualStartWarmVTT
}

// A virtual start resolves one relay registration, probes the live release,
// and warms the playhead window of every live text track. A later windowed
// serve of either track is then answered from the cache without opening the
// upstream again; the bitmap track is not warmed.
func TestVirtualStartWarmsEveryTextTrackWithoutUpstreamReadOnServe(t *testing.T) {
	f := newVirtualStartWarmFixture(t)

	done := f.handler.prefetchEmbeddedTextAtStartV3(t.Context(), f.session.ID, f.file, playback.StartRequestV3{}, virtualStartWarmResult())
	waitStartWarm(t, done)

	if got := f.resolverCalls.Load(); got != 1 {
		t.Fatalf("provider resolves = %d, want one held registration for the whole warm", got)
	}
	if got := f.probeCalls.Load(); got != 1 {
		t.Fatalf("live layout probes = %d, want 1", got)
	}
	if got := f.source.windowReads(); got != 4 {
		t.Fatalf("warmed windows = %d, want 4 (two text tracks x two grid windows, no PGS)", got)
	}
	warmOpens := f.upstreamOpens.Load()
	if warmOpens == 0 {
		t.Fatal("the start warm never opened the upstream through the relay")
	}

	for _, ordinal := range []int{0, 1} {
		track := f.file.SubtitleTracks[ordinal]
		grid := playback.SubtitleRequestGridFor(track.Codec)
		ref := playback.EmbeddedSubtitleRefFor(f.file, ordinal)
		opts := playback.StreamExtractOpts{
			InputPath:             f.relayURL,
			TrackIndex:            ordinal,
			SourceCodec:           track.Codec,
			Embedded:              ref,
			CacheIdentity:         virtualSubtitleCacheIdentity(f.file, f.session.VirtualSourceURI, ordinal),
			SeekSeconds:           0,
			DurationSeconds:       grid.PageSeconds,
			WindowRequested:       true,
			AllowWindow:           true,
			DisableBackgroundWarm: true,
		}
		before := f.upstreamOpens.Load()
		readsBefore := f.source.windowReads()
		rec := httptest.NewRecorder()
		_, err := f.cache.ServeExtractWithResult(rec, httptest.NewRequest(http.MethodGet, "/", nil), opts,
			func(context.Context, playback.StreamExtractOpts) error {
				return errors.New("a warmed window was extracted again")
			})
		if err != nil {
			t.Fatalf("serve warmed track %d: %v", ordinal, err)
		}
		if rec.Body.String() != virtualStartWarmBodyFor(track.Codec) {
			t.Fatalf("served body for track %d = %q, want the warmed cue", ordinal, rec.Body.String())
		}
		if after := f.upstreamOpens.Load(); after != before {
			t.Fatalf("serving warmed track %d opened %d upstream ranges, want 0", ordinal, after-before)
		}
		if after := f.source.windowReads(); after != readsBefore {
			t.Fatalf("serving warmed track %d read the source %d times, want 0", ordinal, after-readsBefore)
		}
	}
}

// An explicit subtitle-off start is the one intent available cheaply at start:
// a viewer who said off does not pay a provider resolve or relay reads.
func TestVirtualStartWarmHonorsExplicitSubtitleOff(t *testing.T) {
	f := newVirtualStartWarmFixture(t)
	off := playback.SubtitleTrackOffIndexV3
	req := playback.StartRequestV3{SubtitleTrackIndex: &off}

	done := f.handler.prefetchEmbeddedTextAtStartV3(t.Context(), f.session.ID, f.file, req, virtualStartWarmResult())
	waitStartWarm(t, done)

	if got := f.resolverCalls.Load(); got != 0 {
		t.Fatalf("provider resolves = %d, want 0 for an explicit subtitle-off start", got)
	}
	if got := f.probeCalls.Load(); got != 0 {
		t.Fatalf("live layout probes = %d, want 0 for an explicit subtitle-off start", got)
	}
	if got := f.upstreamOpens.Load(); got != 0 {
		t.Fatalf("upstream opens = %d, want 0 for an explicit subtitle-off start", got)
	}
}
