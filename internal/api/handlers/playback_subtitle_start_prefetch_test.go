package handlers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// startPrefetchFakeEmbeddedSource records every index read the warm asks for
// and fails it, which is the shape of a source whose index cannot be read: the
// warm must stop, and the request path must still serve inline.
type startPrefetchFakeEmbeddedSource struct {
	mu      sync.Mutex
	windows []string
	whole   []string
}

func (f *startPrefetchFakeEmbeddedSource) WholeTrack(_ context.Context, path string, _ playback.EmbeddedSubtitleRef) (*playback.SubtitlePacketInput, error) {
	f.mu.Lock()
	f.whole = append(f.whole, path)
	f.mu.Unlock()
	return nil, errors.New("no readable index")
}

func (f *startPrefetchFakeEmbeddedSource) Window(_ context.Context, path string, _ playback.EmbeddedSubtitleRef, _, _ time.Duration) (*playback.SubtitlePacketInput, error) {
	f.mu.Lock()
	f.windows = append(f.windows, path)
	f.mu.Unlock()
	return nil, errors.New("no readable index")
}

func (f *startPrefetchFakeEmbeddedSource) DemuxCopy(context.Context, string, playback.EmbeddedSubtitleRef) (playback.DemuxCopy, error) {
	return playback.DemuxCopy{}, errors.New("not kept")
}

func (f *startPrefetchFakeEmbeddedSource) KeepDemuxed(context.Context, string, playback.EmbeddedSubtitleRef, playback.DemuxCopy, int64, time.Time) error {
	return errors.New("not kept")
}

func (f *startPrefetchFakeEmbeddedSource) reads() (windows, whole []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.windows...), append([]string(nil), f.whole...)
}

// newVirtualStartPrefetchFixture wires a handler with a running API-local
// transport for a virtual session. The transport's relay URL is the stream the
// start already resolved; the fixture's resolver fails loudly if the warm
// tries to resolve the provider again.
func newVirtualStartPrefetchFixture(t *testing.T) (*PlaybackHandler, *playback.SubtitleCache, *startPrefetchFakeEmbeddedSource, string, *models.MediaFile) {
	t.Helper()
	const sessionID = "virtual-start-prefetch-session"
	const relayURL = "http://127.0.0.1:37373/source/token/stream"

	cacheDir := t.TempDir()
	cache := playback.NewSubtitleCache(func() string { return cacheDir })
	src := &startPrefetchFakeEmbeddedSource{}
	cache.SetEmbeddedSource(src)

	sessions := playback.NewSessionManager(0, 0)
	sessions.RegisterReconstructed(&playback.Session{
		ID:               sessionID,
		UserID:           1,
		MediaFileID:      42,
		PlayMethod:       playback.PlayTranscode,
		VirtualSourceURI: "virtual://series/tmdb/259140/1/3?result=candidate",
	})
	handler := NewPlaybackHandler(sessions)
	handler.SubtitleCache = cache
	handler.PlaybackConfig = func() config.PlaybackConfig {
		return config.PlaybackConfig{FFmpegPath: "false"}
	}
	handler.VirtualPlaybackResolver = VirtualPlaybackResolverFunc(func(context.Context, string, int, string, int) (string, error) {
		t.Error("the virtual start warm resolved the provider again")
		return "", errors.New("provider resolution must not run")
	})

	ts, err := playback.NewReadyTranscodeSessionForTesting(t.TempDir(), playback.TranscodeOpts{
		SessionID: sessionID,
		InputPath: relayURL,
	})
	if err != nil {
		t.Fatalf("create running transport session: %v", err)
	}
	handler.tm.RegisterTranscodeSession(sessionID, ts)

	file := &models.MediaFile{
		ID:       42,
		FilePath: "virtual://series/tmdb/259140/1/3?result=candidate",
		SubtitleTracks: []models.SubtitleTrack{{
			Index:    10,
			Language: "en",
			Codec:    "ass",
		}},
	}
	return handler, cache, src, relayURL, file
}

func virtualStartPrefetchResult() playback.PlannerResultV3 {
	return playback.PlannerResultV3{
		Plan:               &playback.PlanV3{},
		PlayMethod:         playback.PlayTranscode,
		SubtitleTrackIndex: 0,
	}
}

// A virtual start warms the stream its API-local transport already reads,
// without resolving the provider, and only once for the session.
func TestVirtualStartPrefetchesResolvedTransportOnce(t *testing.T) {
	handler, _, src, relayURL, file := newVirtualStartPrefetchFixture(t)

	handler.prefetchEmbeddedTextAtStartV3(t.Context(), "virtual-start-prefetch-session", file, playback.StartRequestV3{}, virtualStartPrefetchResult())

	waitForCondition(t, func() bool {
		windows, whole := src.reads()
		return len(windows) > 0 && len(whole) > 0
	}, "virtual start did not warm the transport's stream")

	windows, whole := src.reads()
	for _, path := range append(append([]string(nil), windows...), whole...) {
		if path != relayURL {
			t.Fatalf("warm read %q, want the transport's resolved relay URL %q", path, relayURL)
		}
	}
	before := len(windows) + len(whole)

	// A repeated start for the same session is the existing once-per-session
	// guard; it must not kick a second warm.
	handler.prefetchEmbeddedTextAtStartV3(t.Context(), "virtual-start-prefetch-session", file, playback.StartRequestV3{}, virtualStartPrefetchResult())
	windows, whole = src.reads()
	if got := len(windows) + len(whole); got != before {
		t.Fatalf("repeated virtual start read the index again: %d reads -> %d", before, got)
	}
}

// A virtual start whose warm cannot take a slot must leave the session's
// subtitle request path serving inline, exactly as it did before the warm.
func TestVirtualStartWarmBlockedLeavesRequestPathServing(t *testing.T) {
	handler, cache, src, relayURL, file := newVirtualStartPrefetchFixture(t)
	holdWarmSlots(t, cache, 2)

	handler.prefetchEmbeddedTextAtStartV3(t.Context(), "virtual-start-prefetch-session", file, playback.StartRequestV3{}, virtualStartPrefetchResult())

	if windows, whole := src.reads(); len(windows) != 0 || len(whole) != 0 {
		t.Fatalf("a blocked warm read the source: windows %d, whole %d", len(windows), len(whole))
	}

	ref := playback.EmbeddedSubtitleRefFor(file, 0)
	opts := playback.StreamExtractOpts{
		InputPath:             relayURL,
		TrackIndex:            0,
		SourceCodec:           "subrip",
		Embedded:              ref,
		DurationSeconds:       120,
		WindowRequested:       true,
		DisableBackgroundWarm: true,
	}
	const body = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\ninline\n"
	rec := httptest.NewRecorder()
	if _, err := cache.ServeExtractWithResult(rec, httptest.NewRequest(http.MethodGet, "/", nil), opts,
		func(_ context.Context, extractOpts playback.StreamExtractOpts) error {
			_, err := io.WriteString(extractOpts.Writer, body)
			return err
		}); err != nil {
		t.Fatalf("request path with the warm blocked: %v", err)
	}
	if rec.Body.String() != body {
		t.Fatalf("request path body = %q, want inline extraction", rec.Body.String())
	}
}

// holdWarmSlots takes every warm slot with a prefetch that blocks inside its
// extractor, so a warm kicked afterwards finds no capacity and is dropped.
func holdWarmSlots(t *testing.T, cache *playback.SubtitleCache, slots int) {
	t.Helper()
	holds := make([]chan struct{}, slots)
	started := make([]chan struct{}, slots)
	done := make([]<-chan struct{}, slots)
	for i := 0; i < slots; i++ {
		hold := make(chan struct{})
		start := make(chan struct{})
		path := filepath.Join(t.TempDir(), "hold.mkv")
		if err := os.WriteFile(path, []byte("hold"), 0o644); err != nil {
			t.Fatalf("write holding source: %v", err)
		}
		done[i] = cache.PrefetchWindowsInBackground(playback.StreamExtractOpts{
			InputPath:   path,
			TrackIndex:  i,
			SourceCodec: "subrip",
		}, []playback.SubtitlePrefetchWindow{{StartSeconds: 10, DurationSeconds: 10}},
			func(ctx context.Context, _ playback.StreamExtractOpts) error {
				select {
				case <-start:
				default:
					close(start)
				}
				select {
				case <-hold:
				case <-ctx.Done():
				}
				return nil
			}, "hold-warm-slot")
		holds[i] = hold
		started[i] = start
	}
	for i := range started {
		waitForCondition(t, func() bool {
			select {
			case <-started[i]:
				return true
			default:
				return false
			}
		}, "a holding prefetch did not take a warm slot")
	}
	t.Cleanup(func() {
		for _, hold := range holds {
			close(hold)
		}
		for _, d := range done {
			<-d
		}
	})
}
