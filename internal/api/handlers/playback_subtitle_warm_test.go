package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

const virtualStartSubtitleWarmRelayURL = "http://127.0.0.1:37373/source/token/stream"

type startSubtitleWarmFixtureV3 struct {
	handler  *PlaybackHandler
	session  *playback.Session
	file     *models.MediaFile
	resolves *atomic.Int32
}

// newStartSubtitleWarmFixtureV3 wires a committed virtual session and a file
// the plan can select from. The resolver is counted, so a gate that must do
// nothing can prove it never resolved the provider.
func newStartSubtitleWarmFixtureV3(t *testing.T, tracks []models.SubtitleTrack) *startSubtitleWarmFixtureV3 {
	t.Helper()
	const sessionID = "virtual-start-subtitle-warm"
	const virtualURI = "virtual://series/tmdb/259140/1/3?result=candidate"
	sessions := playback.NewSessionManager(0, 0)
	session := &playback.Session{
		ID:               sessionID,
		UserID:           1,
		ProfileID:        "profile",
		MediaFileID:      42,
		PlayMethod:       playback.PlayRemux,
		Position:         240,
		VirtualSourceURI: virtualURI,
	}
	sessions.RegisterReconstructed(session)
	cache := playback.NewSubtitleCache(func() string { return t.TempDir() })
	handler := NewPlaybackHandler(sessions)
	handler.SubtitleCache = cache
	handler.PlaybackConfig = func() config.PlaybackConfig {
		return config.PlaybackConfig{FFmpegPath: "false"}
	}
	resolves := &atomic.Int32{}
	handler.VirtualMediaResolver = VirtualMediaResolverFunc(func(context.Context, string, int, int, string) (string, error) {
		resolves.Add(1)
		return virtualStartSubtitleWarmRelayURL, nil
	})
	file := &models.MediaFile{
		ID:             42,
		FileSize:       8 << 30,
		Duration:       5400,
		FilePath:       virtualURI,
		SubtitleTracks: tracks,
	}
	return &startSubtitleWarmFixtureV3{handler: handler, session: session, file: file, resolves: resolves}
}

func selectedSubtitleResultV3(file *models.MediaFile, ordinal int) playback.PlannerResultV3 {
	index := ordinal
	return playback.PlannerResultV3{
		Plan: &playback.PlanV3{SelectedTracks: playback.SelectedTracksV3{
			Subtitle: &playback.TrackIdentityV3{
				ID:    playback.TrackIDV3(file.ID, "subtitle", ordinal),
				Index: &index,
			},
		}},
		PlayMethod:                  playback.PlayRemux,
		SubtitleTrackIndex:          ordinal,
		SubtitleTransportTrackIndex: ordinal,
		SubtitleCodec:               file.SubtitleTracks[ordinal].Codec,
	}
}

// A virtual start whose plan selects an embedded text track warms exactly one
// window, for that track's serve identity, once for the session.
func TestVirtualStartWarmsOnlyTheSelectedEmbeddedTextSubtitle(t *testing.T) {
	fixture := newStartSubtitleWarmFixtureV3(t, []models.SubtitleTrack{
		{Index: 3, Language: "en", Codec: "subrip"},
		{Index: 5, Language: "fr", Codec: "ass"},
	})
	var mu sync.Mutex
	var extracts []playback.StreamExtractOpts
	fixture.handler.startSubtitleWarmExtract = func(_ context.Context, opts playback.StreamExtractOpts) error {
		mu.Lock()
		extracts = append(extracts, opts)
		mu.Unlock()
		return nil
	}
	result := selectedSubtitleResultV3(fixture.file, 1)

	<-fixture.handler.warmSelectedVirtualSubtitleAtStartV3(t.Context(), fixture.session, fixture.file, result)

	mu.Lock()
	got := append([]playback.StreamExtractOpts(nil), extracts...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("start warm extracted %d windows, want exactly 1", len(got))
	}
	if resolves := fixture.resolves.Load(); resolves != 1 {
		t.Fatalf("start warm resolved the provider %d times, want 1", resolves)
	}
	wantIdentity := virtualSubtitleCacheIdentity(fixture.file, fixture.session.VirtualSourceURI, 1)
	if got[0].CacheIdentity != wantIdentity {
		t.Fatalf("warm identity = %q, want the serve identity %q", got[0].CacheIdentity, wantIdentity)
	}
	if got[0].TrackIndex != 1 {
		t.Fatalf("warm track = %d, want the selected embedded track 1", got[0].TrackIndex)
	}
	grid := playback.SubtitleRequestGridFor("ass")
	if got[0].SeekSeconds != grid.Start(fixture.session.Position) || got[0].DurationSeconds != grid.PageSeconds {
		t.Fatalf("warm window = %.3f+%.3f, want the playhead cell %.3f+%.3f",
			got[0].SeekSeconds, got[0].DurationSeconds,
			grid.Start(fixture.session.Position), grid.PageSeconds)
	}
	if got[0].InputPath != virtualStartSubtitleWarmRelayURL {
		t.Fatalf("warm input = %q, want the resolved relay URL %q", got[0].InputPath, virtualStartSubtitleWarmRelayURL)
	}

	// A repeated start for the same session must not resolve or read again.
	<-fixture.handler.warmSelectedVirtualSubtitleAtStartV3(t.Context(), fixture.session, fixture.file, result)
	mu.Lock()
	after := len(extracts)
	mu.Unlock()
	if after != 1 || fixture.resolves.Load() != 1 {
		t.Fatalf("repeated start warm resolved %d times and extracted %d windows, want 1 and 1", fixture.resolves.Load(), after)
	}
}

// A plan that selects no subtitle, or selects a bitmap track, must perform no
// resolve, no probe and no read.
func TestVirtualStartWithoutSelectedTextSubtitleDoesNothing(t *testing.T) {
	cases := []struct {
		name   string
		tracks []models.SubtitleTrack
		result func(*models.MediaFile) playback.PlannerResultV3
	}{
		{
			name:   "no selection",
			tracks: []models.SubtitleTrack{{Index: 3, Language: "en", Codec: "subrip"}},
			result: func(*models.MediaFile) playback.PlannerResultV3 {
				return playback.PlannerResultV3{
					Plan:                        &playback.PlanV3{},
					PlayMethod:                  playback.PlayRemux,
					SubtitleTrackIndex:          -1,
					SubtitleTransportTrackIndex: -1,
				}
			},
		},
		{
			name:   "bitmap selection",
			tracks: []models.SubtitleTrack{{Index: 3, Language: "en", Codec: "pgs"}},
			result: func(file *models.MediaFile) playback.PlannerResultV3 {
				return selectedSubtitleResultV3(file, 0)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newStartSubtitleWarmFixtureV3(t, tc.tracks)
			var extracts atomic.Int32
			fixture.handler.startSubtitleWarmExtract = func(context.Context, playback.StreamExtractOpts) error {
				extracts.Add(1)
				return nil
			}
			<-fixture.handler.warmSelectedVirtualSubtitleAtStartV3(t.Context(), fixture.session, fixture.file, tc.result(fixture.file))
			if got := fixture.resolves.Load(); got != 0 {
				t.Fatalf("warm resolved the provider %d times without a selected text track, want 0", got)
			}
			if got := extracts.Load(); got != 0 {
				t.Fatalf("warm extracted %d windows without a selected text track, want 0", got)
			}
		})
	}
}

// A blocked warm must leave the inline request path serving exactly as it did
// before the warm existed.
func TestVirtualStartBlockedWarmLeavesInlineRequestPathUnchanged(t *testing.T) {
	fixture := newStartSubtitleWarmFixtureV3(t, []models.SubtitleTrack{
		{Index: 3, Language: "en", Codec: "subrip"},
	})
	var extracts atomic.Int32
	fixture.handler.startSubtitleWarmExtract = func(context.Context, playback.StreamExtractOpts) error {
		extracts.Add(1)
		return nil
	}
	holdSubtitleWarmSlots(t, fixture.handler.SubtitleCache, 2)
	<-fixture.handler.warmSelectedVirtualSubtitleAtStartV3(t.Context(), fixture.session, fixture.file, selectedSubtitleResultV3(fixture.file, 0))
	if got := extracts.Load(); got != 0 {
		t.Fatalf("a blocked warm extracted %d windows, want 0", got)
	}

	const body = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\ninline\n"
	opts := playback.StreamExtractOpts{
		InputPath:             virtualStartSubtitleWarmRelayURL,
		TrackIndex:            0,
		SourceCodec:           "subrip",
		Embedded:              playback.EmbeddedSubtitleRefFor(fixture.file, 0),
		CacheIdentity:         virtualSubtitleCacheIdentity(fixture.file, fixture.session.VirtualSourceURI, 0),
		DurationSeconds:       120,
		WindowRequested:       true,
		DisableBackgroundWarm: true,
	}
	rec := httptest.NewRecorder()
	if _, err := fixture.handler.SubtitleCache.ServeExtractWithResult(rec, httptest.NewRequest(http.MethodGet, "/", nil), opts,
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

// holdSubtitleWarmSlots takes every warm slot with a prefetch that blocks
// inside its extractor, so a warm kicked afterwards finds no capacity and is
// dropped.
func holdSubtitleWarmSlots(t *testing.T, cache *playback.SubtitleCache, slots int) {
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
			}, "hold-start-subtitle-warm-slot")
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
