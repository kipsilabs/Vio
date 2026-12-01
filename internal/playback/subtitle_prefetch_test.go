package playback

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const prefetchWindowVTT = "WEBVTT\n\n00:04:00.000 --> 00:04:01.000\nprefetched\n"

// A playhead prefetch must keep the covering windows in the last-good window
// cache, so a later request for one of them is served without a second extract.
func TestPrefetchWindowsCachesWindowsForLaterServe(t *testing.T) {
	cache, source := newTestCache(t)
	var extractMu sync.Mutex
	var extracts []StreamExtractOpts
	extract := func(_ context.Context, opts StreamExtractOpts) error {
		extractMu.Lock()
		extracts = append(extracts, opts)
		extractMu.Unlock()
		_, err := io.WriteString(opts.Writer, prefetchWindowVTT)
		return err
	}
	opts := StreamExtractOpts{
		InputPath:       source,
		TrackIndex:      0,
		SourceCodec:     "subrip",
		SeekSeconds:     0,
		DurationSeconds: 120,
		WindowRequested: true,
	}
	windows := []SubtitlePrefetchWindow{
		{StartSeconds: 240, DurationSeconds: 120},
		{StartSeconds: 360, DurationSeconds: 120},
	}
	select {
	case <-cache.PrefetchWindowsInBackground(opts, windows, extract, "prefetch-cache"):
	case <-time.After(5 * time.Second):
		t.Fatal("window prefetch did not settle")
	}
	extractMu.Lock()
	if len(extracts) != 2 {
		extractMu.Unlock()
		t.Fatalf("prefetch extracts = %d, want 2", len(extracts))
	}
	for _, got := range extracts {
		if !got.WindowRequested || got.SeekSeconds == 0 || got.DurationSeconds <= 0 {
			extractMu.Unlock()
			t.Fatalf("prefetch extract was not a bounded window: seek=%v duration=%v", got.SeekSeconds, got.DurationSeconds)
		}
	}
	extractMu.Unlock()

	// The exact prefetched window and a smaller request contained in it are both
	// served from the window cache. Neither may spawn another extraction.
	for _, request := range []struct{ seek, duration float64 }{
		{seek: 240, duration: 120},
		{seek: 250, duration: 50},
	} {
		reqOpts := opts
		reqOpts.SeekSeconds = request.seek
		reqOpts.DurationSeconds = request.duration
		reqOpts.DisableBackgroundWarm = true
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		_, err := cache.ServeExtractWithResult(rec, req, reqOpts, func(context.Context, StreamExtractOpts) error {
			t.Errorf("window %.0f+%.0f was re-extracted instead of served from the prefetch", request.seek, request.duration)
			return nil
		})
		if err != nil {
			t.Fatalf("serve prefetched window %.0f+%.0f: %v", request.seek, request.duration, err)
		}
		if !strings.Contains(rec.Body.String(), "prefetched") {
			t.Fatalf("serve prefetched window body = %q", rec.Body.String())
		}
	}
	extractMu.Lock()
	defer extractMu.Unlock()
	if len(extracts) != 2 {
		t.Fatalf("extracts after cached serves = %d, want 2", len(extracts))
	}
	if cache.HasCommittedTextEntry(source, "", 0, "subrip", "") {
		t.Fatal("window prefetch committed a whole-track artifact")
	}
}

// A prefetched tail window must never be published as the complete track: the
// whole-track path still extracts from source zero, and nothing is committed
// under the artifact key.
func TestPrefetchWindowsNeverPublishesTailAsWholeTrack(t *testing.T) {
	cache, source := newTestCache(t)
	var calls atomic.Int32
	extract := func(_ context.Context, opts StreamExtractOpts) error {
		calls.Add(1)
		body := prefetchWindowVTT
		if !opts.windowIntent() {
			body = "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nwhole\n"
		}
		_, err := io.WriteString(opts.Writer, body)
		return err
	}
	opts := StreamExtractOpts{
		InputPath:       source,
		TrackIndex:      0,
		SourceCodec:     "subrip",
		SeekSeconds:     0,
		DurationSeconds: 120,
		WindowRequested: true,
	}
	select {
	case <-cache.PrefetchWindowsInBackground(opts, []SubtitlePrefetchWindow{{StartSeconds: 240, DurationSeconds: 120}}, extract, "prefetch-artifact"):
	case <-time.After(5 * time.Second):
		t.Fatal("window prefetch did not settle")
	}
	if cache.HasCommittedTextEntry(source, "", 0, "subrip", "") {
		t.Fatal("window prefetch committed a whole-track artifact")
	}

	// A whole-track request after the prefetch must extract the complete track,
	// not replay the prefetched tail slice as if it covered source zero.
	whole := opts
	whole.SeekSeconds = 0
	whole.DurationSeconds = 0
	whole.WindowRequested = false
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if _, err := cache.ServeExtractWithResult(rec, req, whole, extract); err != nil {
		t.Fatalf("serve whole track: %v", err)
	}
	if body := rec.Body.String(); strings.Contains(body, "prefetched") || !strings.Contains(body, "whole") {
		t.Fatalf("whole-track serve reused a prefetched tail slice: body = %q", body)
	}
	if calls.Load() != 2 {
		t.Fatalf("extract calls = %d, want 1 prefetch + 1 whole track", calls.Load())
	}
}

// While request-path admission is shedding, a prefetch must not add a demux to
// the same relay pipe. The next window miss re-attempts it once shedding stops.
func TestPrefetchWindowsSkipsWhileRequestPathShedding(t *testing.T) {
	guard := newRelayDemuxGuardWithDetached(1, 1, 5*time.Millisecond)
	swapRelayDemuxGuardForTest(t, guard)
	const remote = "http://relay-prefetch-shed.test/source/tok/movie.mkv"

	release, ok := guard.acquire(context.Background(), remote, relayDemuxRequestPath)
	if !ok {
		t.Fatal("first request-path read was not admitted")
	}
	if _, ok := guard.acquire(context.Background(), remote, relayDemuxRequestPath); ok {
		t.Fatal("request-path read was admitted to a saturated source")
	}
	release()

	cache := NewSubtitleCache(func() string { return t.TempDir() })
	var calls atomic.Int32
	opts := StreamExtractOpts{
		InputPath:     remote,
		CacheIdentity: "prefetch-shed",
		TrackIndex:    0,
		SourceCodec:   "subrip",
	}
	select {
	case <-cache.PrefetchWindowsInBackground(opts, []SubtitlePrefetchWindow{{StartSeconds: 240, DurationSeconds: 120}}, func(context.Context, StreamExtractOpts) error {
		calls.Add(1)
		return nil
	}, "prefetch-shed"):
	case <-time.After(time.Second):
		t.Fatal("window prefetch did not settle while request-path admission was shedding")
	}
	if calls.Load() != 0 {
		t.Fatalf("window prefetch extracted %d times while request-path admission was shedding, want 0", calls.Load())
	}
}

// A prefetch never queues behind a taken detached budget: it skips, and the
// next window miss re-attempts it.
func TestPrefetchWindowsSkipsWhenDetachedBudgetTaken(t *testing.T) {
	swapRelayDemuxGuardForTest(t, newRelayDemuxGuardWithDetached(2, 1, 5*time.Millisecond))
	const remote = "http://relay-prefetch-saturated.test/source/tok/movie.mkv"
	release := holdDetachedRelaySlot(t, remote)
	defer release()

	cache := NewSubtitleCache(func() string { return t.TempDir() })
	var calls atomic.Int32
	opts := StreamExtractOpts{
		InputPath:     remote,
		CacheIdentity: "prefetch-saturated",
		TrackIndex:    0,
		SourceCodec:   "subrip",
	}
	select {
	case <-cache.PrefetchWindowsInBackground(opts, []SubtitlePrefetchWindow{{StartSeconds: 240, DurationSeconds: 120}}, func(context.Context, StreamExtractOpts) error {
		calls.Add(1)
		return nil
	}, "prefetch-saturated"):
	case <-time.After(2 * time.Second):
		t.Fatal("window prefetch queued behind a taken detached budget")
	}
	if calls.Load() != 0 {
		t.Fatalf("window prefetch extracted %d times with no detached capacity, want 0", calls.Load())
	}
}

// A prefetch kick launched while the request path is already at its slot
// capacity must not start at all. A shed is only recorded after a client read
// has waited out its whole admission window, so the shed gate alone let a kick
// slip in during exactly that window: the client's own read then timed out on a
// pipe the prefetch had just joined (production: one 503 at the full 753ms slot
// wait, then five shed-skipped kicks).
func TestPrefetchWindowsSkipsWhileRequestPathSaturated(t *testing.T) {
	guard := newRelayDemuxGuardWithDetached(2, 1, 5*time.Millisecond)
	swapRelayDemuxGuardForTest(t, guard)
	const remote = "http://relay-prefetch-full.test/source/tok/movie.mkv"

	// Hold every request-path slot without shedding once: this is the state the
	// prefetch used to miss.
	var releases []func()
	for i := 0; i < 2; i++ {
		release, ok := guard.acquire(context.Background(), remote, relayDemuxRequestPath)
		if !ok {
			t.Fatalf("request-path read %d was not admitted to an unsaturated source", i+1)
		}
		releases = append(releases, release)
	}
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	if !relayDemuxRequestPathSaturated(remote) {
		t.Fatal("request path is not saturated after taking every slot")
	}

	cache := NewSubtitleCache(func() string { return t.TempDir() })
	var calls atomic.Int32
	opts := StreamExtractOpts{
		InputPath:     remote,
		CacheIdentity: "prefetch-saturated-request-path",
		TrackIndex:    0,
		SourceCodec:   "subrip",
	}
	select {
	case <-cache.PrefetchWindowsInBackground(opts, []SubtitlePrefetchWindow{{StartSeconds: 240, DurationSeconds: 120}}, func(context.Context, StreamExtractOpts) error {
		calls.Add(1)
		return nil
	}, "prefetch-saturated-request-path"):
	case <-time.After(time.Second):
		t.Fatal("window prefetch did not settle against a saturated request path")
	}
	if calls.Load() != 0 {
		t.Fatalf("window prefetch extracted %d times against a saturated request path, want 0", calls.Load())
	}
}

// A prefetch that is already running must stop adding windows once the request
// path fills: the saturation it must yield to can appear after its kick, and
// each window is another demux on the pipe a client read is now waiting on.
func TestPrefetchWindowsStopsWhenRequestPathFills(t *testing.T) {
	guard := newRelayDemuxGuardWithDetached(2, 1, 5*time.Millisecond)
	swapRelayDemuxGuardForTest(t, guard)
	const remote = "http://relay-prefetch-fills.test/source/tok/movie.mkv"

	cache := NewSubtitleCache(func() string { return t.TempDir() })
	var calls atomic.Int32
	var held []func()
	opts := StreamExtractOpts{
		InputPath:     remote,
		CacheIdentity: "prefetch-fills",
		TrackIndex:    0,
		SourceCodec:   "subrip",
	}
	extract := func(_ context.Context, windowOpts StreamExtractOpts) error {
		calls.Add(1)
		// Two client reads arrive during this window and take every
		// request-path slot.
		for i := 0; i < 2; i++ {
			release, ok := guard.acquire(context.Background(), remote, relayDemuxRequestPath)
			if !ok {
				return nil
			}
			held = append(held, release)
		}
		_, err := io.WriteString(windowOpts.Writer, prefetchWindowVTT)
		return err
	}
	defer func() {
		for _, release := range held {
			release()
		}
	}()

	select {
	case <-cache.PrefetchWindowsInBackground(opts, []SubtitlePrefetchWindow{
		{StartSeconds: 240, DurationSeconds: 120},
		{StartSeconds: 360, DurationSeconds: 120},
	}, extract, "prefetch-fills"):
	case <-time.After(5 * time.Second):
		t.Fatal("window prefetch did not settle")
	}
	if calls.Load() != 1 {
		t.Fatalf("window prefetch extracts = %d, want the first window only", calls.Load())
	}
}

// A prefetch kick must leave a line even when every window it would fetch is
// already covered: the per-window lines are written only once a window settles,
// so before this a kick that skipped its windows (the common case for a client
// that keeps re-asking inside one page) and a kick that never ran looked
// identical in the log.
func TestPrefetchLogsStartAndSettleWhenWindowsAreCached(t *testing.T) {
	cache, source := newTestCache(t)
	var logs strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	opts := StreamExtractOpts{
		InputPath:       source,
		TrackIndex:      0,
		SourceCodec:     "subrip",
		WindowRequested: true,
		DurationSeconds: 120,
	}
	// Cover both windows the prefetch would ask for, so it has nothing to fetch.
	for _, start := range []float64{240, 360} {
		windowOpts := opts
		windowOpts.SeekSeconds = start
		key, ok := cache.windowResultKey(windowOpts, SubtitleFormatVTTV3)
		if !ok {
			t.Fatalf("window key for start %v", start)
		}
		cache.storeWindowResult(key, windowOpts, []byte(prefetchWindowVTT))
	}
	extract := func(context.Context, StreamExtractOpts) error {
		t.Error("prefetch extracted a window it reported as covered")
		return nil
	}
	windows := []SubtitlePrefetchWindow{
		{StartSeconds: 240, DurationSeconds: 120},
		{StartSeconds: 360, DurationSeconds: 120},
	}
	select {
	case <-cache.PrefetchWindowsInBackground(opts, windows, extract, "prefetch-log"):
	case <-time.After(5 * time.Second):
		t.Fatal("window prefetch did not settle")
	}
	output := logs.String()
	for _, want := range []string{"subtitle window prefetch starting", "subtitle window prefetch settled"} {
		if !strings.Contains(output, want) {
			t.Fatalf("prefetch log is missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "prefetched=") && !strings.Contains(output, "prefetched=0") {
		t.Fatalf("a fully covered kick reported a prefetch:\n%s", output)
	}
}

// A playback start warms the source's embedded-subtitle index once for the
// session: the first text track's start window is read through the source and
// kept, the file's text rendition is read through the same index, a bitmap
// track is left to its own page path, and a repeated start for the same
// session reads nothing again.
func TestPrefetchEmbeddedTextAtStartWarmsOncePerSession(t *testing.T) {
	cache, source := newTestCache(t)
	src := &fakeEmbeddedSource{}
	cache.SetEmbeddedSource(src)

	var mu sync.Mutex
	var tracks []int
	extract := func(_ context.Context, opts StreamExtractOpts) error {
		mu.Lock()
		tracks = append(tracks, opts.TrackIndex)
		mu.Unlock()
		_, err := io.WriteString(opts.Writer, prefetchWindowVTT)
		return err
	}
	// The bitmap ref is first to prove the gate is on the codec, not on order.
	bitmap := EmbeddedSubtitleRef{MediaFileID: 7, StreamIndex: 3, Codec: "hdmv_pgs_subtitle", Ordinal: 1}
	text := *testEmbeddedRef
	req := EmbeddedStartPrefetch{
		SessionID:    "session-1",
		InputPath:    source,
		Tracks:       []EmbeddedSubtitleRef{bitmap, text},
		StartSeconds: 0,
		// Every rendition the index can't read is skipped at a session start, so
		// a missing binary here is the normal "index can't read it" outcome.
		FFmpegPath: "false",
		Extract:    extract,
	}
	select {
	case <-cache.PrefetchEmbeddedTextAtStart(req):
	case <-time.After(10 * time.Second):
		t.Fatal("start prefetch did not settle")
	}

	src.mu.Lock()
	windows := append([][2]time.Duration(nil), src.windows...)
	wholeCalls := src.wholeCalls
	src.mu.Unlock()
	if len(windows) != subtitlePrefetchMaxWindows {
		t.Fatalf("index reads at start = %d, want %d", len(windows), subtitlePrefetchMaxWindows)
	}
	// An open start reads from the beginning of the track; the kept window is
	// still the 0-120 s the first request asks for.
	if windows[0][1] != 120*time.Second || windows[1] != [2]time.Duration{30 * time.Second, 150 * time.Second} {
		t.Fatalf("warmed windows = %v, want the start window 0-120s and the next grid cell", windows)
	}
	if wholeCalls != 1 {
		t.Fatalf("whole-track index reads = %d, want the one text rendition", wholeCalls)
	}
	mu.Lock()
	for _, track := range tracks {
		if track != text.Ordinal {
			mu.Unlock()
			t.Fatalf("warmed track %d, want only the text track %d", track, text.Ordinal)
		}
	}
	if len(tracks) == 0 {
		mu.Unlock()
		t.Fatal("the start prefetch extracted no window")
	}
	mu.Unlock()

	// The kept window is what the first enable asks for: serving it must not
	// read the source or run ffmpeg again.
	serveOpts := StreamExtractOpts{
		InputPath:             source,
		TrackIndex:            text.Ordinal,
		SourceCodec:           text.Codec,
		Embedded:              &text,
		DurationSeconds:       120,
		WindowRequested:       true,
		DisableBackgroundWarm: true,
	}
	rec := httptest.NewRecorder()
	_, err := cache.ServeExtractWithResult(rec, httptest.NewRequest(http.MethodGet, "/", nil), serveOpts,
		func(context.Context, StreamExtractOpts) error {
			t.Error("the warmed start window was extracted again")
			return nil
		})
	if err != nil {
		t.Fatalf("serve warmed window: %v", err)
	}
	if rec.Body.String() != prefetchWindowVTT {
		t.Fatalf("served body = %q", rec.Body.String())
	}

	// A repeated start for the same session is a no-op.
	select {
	case <-cache.PrefetchEmbeddedTextAtStart(req):
	case <-time.After(5 * time.Second):
		t.Fatal("repeated start prefetch did not settle")
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if len(src.windows) != len(windows) || src.wholeCalls != wholeCalls {
		t.Fatalf("a repeated start read the index again: windows %d -> %d, whole %d -> %d",
			len(windows), len(src.windows), wholeCalls, src.wholeCalls)
	}
}

// A start whose warm finds no capacity is dropped, not queued, and the request
// path still serves the same window inline. The prefetch is opportunistic; the
// viewer's request must never depend on it.
func TestPrefetchEmbeddedTextAtStartBlockedLeavesRequestPathServing(t *testing.T) {
	cache, source := newTestCache(t)
	src := &fakeEmbeddedSource{}
	cache.SetEmbeddedSource(src)
	for len(cache.warmSem) < cap(cache.warmSem) {
		cache.warmSem <- struct{}{}
	}
	t.Cleanup(func() {
		for len(cache.warmSem) > 0 {
			<-cache.warmSem
		}
	})
	req := EmbeddedStartPrefetch{
		SessionID:    "session-blocked",
		InputPath:    source,
		Tracks:       []EmbeddedSubtitleRef{*testEmbeddedRef},
		StartSeconds: 0,
		FFmpegPath:   "false",
	}
	select {
	case <-cache.PrefetchEmbeddedTextAtStart(req):
	case <-time.After(5 * time.Second):
		t.Fatal("blocked start prefetch did not settle")
	}
	src.mu.Lock()
	if len(src.windows) != 0 || src.wholeCalls != 0 {
		windows, whole := len(src.windows), src.wholeCalls
		src.mu.Unlock()
		t.Fatalf("a warm with no free slot read the source: windows %d, whole %d", windows, whole)
	}
	src.mu.Unlock()

	// The request path is unchanged: it reads the window through the index and
	// serves it, with every warm slot still taken.
	opts := StreamExtractOpts{
		InputPath:       source,
		TrackIndex:      testEmbeddedRef.Ordinal,
		SourceCodec:     testEmbeddedRef.Codec,
		Embedded:        testEmbeddedRef,
		DurationSeconds: 120,
		WindowRequested: true,
	}
	rec := httptest.NewRecorder()
	if _, err := cache.ServeExtractWithResult(rec, httptest.NewRequest(http.MethodGet, "/", nil), opts,
		func(_ context.Context, extractOpts StreamExtractOpts) error {
			_, err := io.WriteString(extractOpts.Writer, prefetchWindowVTT)
			return err
		}); err != nil {
		t.Fatalf("serve window with the warm blocked: %v", err)
	}
	if rec.Body.String() != prefetchWindowVTT {
		t.Fatalf("served body = %q", rec.Body.String())
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if len(src.windows) != 1 {
		t.Fatalf("request-path index reads = %d, want the request's own read", len(src.windows))
	}
}
