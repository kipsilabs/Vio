package playback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/Silo-Server/silo-server/internal/embeddedsub"
)

const keepFormatMP4 = "mp4"

// fakeEmbeddedSource stands in for keptsub.Store.
type fakeEmbeddedSource struct {
	mu          sync.Mutex
	whole       error // WholeTrack's error; nil returns a stream input
	window      error
	format      string
	wholeCalls  int
	windows     [][2]time.Duration
	keptCopy    chan string
	keptCopyErr error
}

func (f *fakeEmbeddedSource) WholeTrack(context.Context, string, EmbeddedSubtitleRef) (*SubtitlePacketInput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wholeCalls++
	if f.whole != nil {
		return nil, f.whole
	}
	return &SubtitlePacketInput{StreamFormat: "matroska", Stream: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("kept")), nil
	}}, nil
}

func (f *fakeEmbeddedSource) Window(_ context.Context, _ string, _ EmbeddedSubtitleRef, from, to time.Duration) (*SubtitlePacketInput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.windows = append(f.windows, [2]time.Duration{from, to})
	if f.window != nil {
		return nil, f.window
	}
	return &SubtitlePacketInput{StreamFormat: "matroska", Stream: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("window")), nil
	}}, nil
}

func (f *fakeEmbeddedSource) DemuxCopy(context.Context, string, EmbeddedSubtitleRef) (DemuxCopy, error) {
	if f.format == "" {
		return DemuxCopy{}, errors.New("not kept")
	}
	return DemuxCopy{Format: f.format, StartTime: time.Second}, nil
}

func (f *fakeEmbeddedSource) KeepDemuxed(_ context.Context, _ string, _ EmbeddedSubtitleRef, demuxCopy DemuxCopy, _ int64, _ time.Time) error {
	data, err := os.ReadFile(demuxCopy.Path)
	if err != nil {
		return err
	}
	if f.keptCopy != nil {
		f.keptCopy <- string(data)
	}
	return f.keptCopyErr
}

var testEmbeddedRef = &EmbeddedSubtitleRef{MediaFileID: 7, StreamIndex: 2, ContainerTrackID: "3", Codec: "subrip"}

// fakeConvert is an extract that writes "<source>:<what it read>": what a
// stream input holds, or "demux" for the source file, and copies "copy" to
// KeepPath when asked. failPackets fails a conversion of packets before it
// writes anything.
func fakeConvert(calls *[]StreamExtractOpts, mu *sync.Mutex, failPackets bool) SUPExtractFunc {
	return func(ctx context.Context, opts StreamExtractOpts) error {
		mu.Lock()
		*calls = append(*calls, opts)
		mu.Unlock()
		if opts.Packets != nil {
			if failPackets {
				return errors.New("conversion failed")
			}
			r, err := opts.Packets.Stream(ctx)
			if err != nil {
				return err
			}
			data, _ := io.ReadAll(r)
			_, err = io.WriteString(opts.Writer, "converted:"+string(data))
			return err
		}
		if opts.KeepPath != "" {
			if err := os.WriteFile(opts.KeepPath, []byte("copy"), 0o600); err != nil {
				return err
			}
		}
		_, err := io.WriteString(opts.Writer, "demuxed")
		return err
	}
}

func serveText(t *testing.T, c *SubtitleCache, opts StreamExtractOpts, extract SUPExtractFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := c.ServeExtract(rec, httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts, extract); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestServeExtractReadsWholeTracksThroughTheSource(t *testing.T) {
	for _, tc := range []struct {
		name        string
		whole       error
		failPackets bool
		format      string
		// want is the body; demuxes counts extracts of the source, and
		// keptCopy what the demux copied for keeping ("" for none).
		want     string
		demuxes  int
		keptCopy string
	}{
		{name: "whole text track, no room to read", source: readsBusy, opts: StreamExtractOpts{SourceCodec: "subrip"}},
		{name: "whole track without a source, no room to demux", opts: StreamExtractOpts{SourceCodec: "hdmv_pgs_subtitle"}, demuxesBusy: true},
		{name: "text window, no room to demux", source: &fakeEmbeddedSource{window: embeddedsub.ErrNoCues},
			opts: StreamExtractOpts{SourceCodec: "subrip", SeekSeconds: 60, DurationSeconds: 60}, demuxesBusy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, source := newTestCache(t)
			src := &fakeEmbeddedSource{whole: tc.whole, format: tc.format, keptCopy: make(chan string, 1)}
			c.SetEmbeddedSource(src)
			var mu sync.Mutex
			var calls []StreamExtractOpts
			rec := httptest.NewRecorder()
			response := middleware.NewWrapResponseWriter(rec, 1)
			opts := tc.opts
			opts.InputPath, opts.Embedded = source, testEmbeddedRef
			err := c.ServeExtract(response, httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts, fakeConvert(&calls, &mu, false))
			mu.Lock()
			defer mu.Unlock()
			demuxes := 0
			for _, call := range calls {
				if call.Packets == nil {
					demuxes++
					if (call.KeepPath != "") != (tc.keptCopy != "") {
						t.Errorf("demux KeepPath = %q, want a copy: %v", call.KeepPath, tc.keptCopy != "")
					}
				}
			}
			// The second request is a cache hit.
			if demuxes != tc.demuxes || src.wholeCalls != 1 {
				t.Fatalf("%d demuxes and %d source reads, want %d and 1", demuxes, src.wholeCalls, tc.demuxes)
			}
			if tc.keptCopy != "" {
				select {
				case got := <-src.keptCopy:
					if got != tc.keptCopy {
						t.Fatalf("kept copy %q", got)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("the demuxed copy was never kept")
				}
			}
		})
	}
}

// A node with no room for another whole read answers the request busy
// before writing anything, instead of demuxing the source.
func TestServeExtractAnswersBusyWithoutADemux(t *testing.T) {
	for _, codec := range []string{"subrip", "hdmv_pgs_subtitle"} {
		t.Run(codec, func(t *testing.T) {
			c, source := newTestCache(t)
			c.SetEmbeddedSource(&fakeEmbeddedSource{whole: ErrSubtitleReadsBusy, format: "matroska"})
			var mu sync.Mutex
			var calls []StreamExtractOpts
			rec := httptest.NewRecorder()
			response := middleware.NewWrapResponseWriter(rec, 1)
			err := c.ServeExtract(response, httptest.NewRequest(http.MethodGet, "/subtitle", nil),
				StreamExtractOpts{InputPath: source, SourceCodec: codec, Embedded: testEmbeddedRef}, fakeConvert(&calls, &mu, false))
			if !errors.Is(err, ErrSubtitleReadsBusy) || len(calls) != 0 || rec.Body.Len() != 0 || response.Status() != 0 {
				t.Fatalf("err %v, %d extracts, status %d, body %q", err, len(calls), response.Status(), rec.Body.String())
			}
		})
	}
}

// FFmpeg can't demux an index-only track from the source, so a failed index
// read is the answer: no fallback demuxes it, with or without a source to
// read through.
func TestServeExtractNeverDemuxesAnIndexOnlyTrack(t *testing.T) {
	ref := *testEmbeddedRef
	ref.Codec, ref.IndexOnly = "webvtt", true
	for _, tc := range []struct {
		name   string
		source EmbeddedSubtitleSource
		opts   StreamExtractOpts
	}{
		{"whole track", &fakeEmbeddedSource{whole: embeddedsub.ErrNoCues, format: "matroska"}, StreamExtractOpts{}},
		{"window", &fakeEmbeddedSource{window: embeddedsub.ErrNoCues}, StreamExtractOpts{SeekSeconds: 30, DurationSeconds: 60}},
		{"no source", nil, StreamExtractOpts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, source := newTestCache(t)
			if tc.source != nil {
				c.SetEmbeddedSource(tc.source)
			}
			opts := tc.opts
			opts.InputPath, opts.SourceCodec, opts.Embedded, opts.FFmpegPath = source, "webvtt", &ref, "ffmpeg-must-not-run"
			err := c.ServeExtract(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts, StreamExtractSubtitle)
			if !errors.Is(err, ErrSubtitleIndexOnly) {
				t.Fatalf("err = %v, want ErrSubtitleIndexOnly", err)
			}
		})
	}
}

// A demux whose kept copy fails runs again without it and doesn't send the
// viewer what it already has.
func TestServeExtractRetriesADemuxWhoseCopyFailed(t *testing.T) {
	c, source := newTestCache(t)
	c.SetEmbeddedSource(&fakeEmbeddedSource{whole: errors.New("no cues"), format: "matroska"})
	var keeps, plain int
	extract := func(_ context.Context, opts StreamExtractOpts) error {
		if _, err := io.WriteString(opts.Writer, "first cues, "); err != nil {
			return err
		}
		if opts.KeepPath != "" {
			keeps++
			return errors.New("kept copy: no space left on device")
		}
		plain++
		_, err := io.WriteString(opts.Writer, "rest")
		return err
	}
	rec := serveText(t, c, StreamExtractOpts{InputPath: source, SourceCodec: "subrip", Embedded: testEmbeddedRef}, extract)
	if rec.Body.String() != "first cues, rest" || keeps != 1 || plain != 1 {
		t.Fatalf("body %q after %d demuxes with a copy and %d without", rec.Body.String(), keeps, plain)
	}
}

func TestPrefixKeepalive(t *testing.T) {
	var out strings.Builder
	// The test sends the keepalive bytes itself.
	k := newPrefixKeepalive(&out, "WEBVTT\n", time.Hour, time.Hour)
	defer k.stop()
	for range 3 {
		k.tick()
	}
	if out.String() != "WEB" {
		t.Fatalf("sent ahead %q", out.String())
	}
	const converted = "WEBVTT\n\n00:00.500 --> 00:02.000\nAt the top\n"
	for _, part := range []string{"WE", "BVTT\n\n00:00.500", " --> 00:02.000\nAt the top\n"} {
		if _, err := k.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if k.tick(); out.String() != converted {
		t.Fatalf("output %q, want %q", out.String(), converted)
	}
	// A wait past the whole header goes on with blank lines, also while the
	// output has repeated only the header, as a demux of a sparse track does
	// before its first cue; the cues follow unchanged.
	out.Reset()
	k = newPrefixKeepalive(&out, "WEBVTT\n", time.Hour, time.Hour)
	defer k.stop()
	for range len("WEBVTT\n") + 1 {
		k.tick()
	}
	if _, err := k.Write([]byte("WEBVTT\n")); err != nil {
		t.Fatal(err)
	}
	k.tick()
	if _, err := k.Write([]byte(converted[len("WEBVTT\n"):])); err != nil {
		t.Fatal(err)
	}
	if k.tick(); out.String() != "WEBVTT\n\n\n"+converted[len("WEBVTT\n"):] {
		t.Fatalf("output after a long wait %q", out.String())
	}
	// Output that doesn't start with what went ahead fails.
	out.Reset()
	k = newPrefixKeepalive(&out, "WEBVTT\n", time.Hour, time.Hour)
	defer k.stop()
	k.tick()
	if _, err := k.Write([]byte("1\n00:00")); !errors.Is(err, errKeepalivePrefix) {
		t.Fatalf("mismatched output: %v", err)
	}
}

// A conversion of a track with packets that yields no cue, as FFmpeg does
// when it can't read its input yet exits cleanly, isn't served or cached.
func TestServeExtractRejectsAnEmptyConversionOfATrackWithPackets(t *testing.T) {
	c, source := newTestCache(t)
	c.SetEmbeddedSource(&cuesExpectedSource{fakeEmbeddedSource: &fakeEmbeddedSource{format: "matroska"}})
	extract := func(_ context.Context, opts StreamExtractOpts) error {
		if opts.Packets != nil {
			_, err := io.WriteString(opts.Writer, "WEBVTT\n")
			return err
		}
		_, err := io.WriteString(opts.Writer, "WEBVTT\n\n00:01.000 --> 00:02.000\ndemuxed\n")
		return err
	}
	opts := StreamExtractOpts{InputPath: source, SourceCodec: "subrip", Embedded: testEmbeddedRef}
	for range 2 {
		if body := serveText(t, c, opts, extract).Body.String(); !strings.Contains(body, "demuxed") {
			t.Fatalf("body %q", body)
		}
	}
	if _, ok, err := c.ExtractSourcedText(t.Context(), source, testEmbeddedRef, 1, "srt", "/bin/false"); ok || err != nil {
		t.Fatalf("an empty sourced text was used: ok %v, %v", ok, err)
	}
}

// cuesExpectedSource returns whole tracks known to hold packets.
type cuesExpectedSource struct{ *fakeEmbeddedSource }

func (s *cuesExpectedSource) WholeTrack(ctx context.Context, path string, ref EmbeddedSubtitleRef) (*SubtitlePacketInput, error) {
	in, err := s.fakeEmbeddedSource.WholeTrack(ctx, path, ref)
	if in != nil {
		in.ExpectCues = true
	}
	return in, err
}

// An open-ended PGS window comes from a cached .sup before the source, which
// would read the track whole; a bounded one from the source, which also
// warms the .sup when it isn't cached.
func TestServeSUPWindowOrder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cached     bool
		duration   float64
		wantSource bool
		wantWarm   bool
	}{
		{name: "open-ended, cached", cached: true},
		{name: "bounded, cached", cached: true, duration: 30, wantSource: true},
		{name: "bounded, not cached", duration: 30, wantSource: true, wantWarm: true},
		{name: "open-ended, not cached", wantSource: true, wantWarm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, source := newTestCache(t)
			if tc.cached {
				fillEntry(t, c, source, 0, "PG cached")
			}
			src := &fakeEmbeddedSource{}
			c.SetEmbeddedSource(src)
			warmed := make(chan struct{}, 1)
			extract := func(_ context.Context, opts StreamExtractOpts) error {
				if !opts.AllowWindow && opts.Packets != nil {
					warmed <- struct{}{}
				}
				_, err := io.WriteString(opts.Writer, "PG")
				return err
			}
			opts := StreamExtractOpts{InputPath: source, SourceCodec: "hdmv_pgs_subtitle", AllowWindow: true, SeekSeconds: 60, DurationSeconds: tc.duration, Embedded: testEmbeddedRef}
			rec := httptest.NewRecorder()
			if err := c.ServeSUPExtract(rec, httptest.NewRequest(http.MethodGet, "/sub.sup", nil), opts, extract); err != nil {
				t.Fatal(err)
			}
			src.mu.Lock()
			fromSource := len(src.windows) == 1
			src.mu.Unlock()
			if fromSource != tc.wantSource {
				t.Fatalf("served from the source: %v, want %v", fromSource, tc.wantSource)
			}
			if tc.wantWarm {
				select {
				case <-warmed:
				case <-time.After(5 * time.Second):
					t.Fatal("no warm after a window from the source")
				}
				// The warm still writes the .sup into the test's directory;
				// it frees its slot once it has finished.
				waitForCondition(t, func() bool { return len(c.warmSem) == 0 }, func() {})
			}
		})
	}
}

// The warm demuxes the tracks the source can't read in the slot it holds.
func TestWarmEmbeddedTextTracksKeepsItsSlotForTheBatch(t *testing.T) {
	c, source := newTestCache(t)
	c.SetEmbeddedSource(&fakeEmbeddedSource{whole: errors.New("no cues")})
	// Every other slot is busy.
	for len(c.warmSem) < cap(c.warmSem)-1 {
		c.warmSem <- struct{}{}
	}
	batched := make(chan []TextSubtitleOutput, 1)
	c.WarmEmbeddedTextTracks(source, []TextSubtitleTrack{{Ordinal: 0, Format: "srt"}}, func(int) *EmbeddedSubtitleRef { return testEmbeddedRef },
		func(_ context.Context, _ string, outputs []TextSubtitleOutput) error {
			if len(c.warmSem) != cap(c.warmSem) {
				t.Error("the batch ran without the warm's slot")
			}
			for _, o := range outputs {
				if err := os.WriteFile(o.Path, []byte("1\n00:00:01,000 --> 00:00:02,000\nx\n"), 0o600); err != nil {
					return err
				}
			}
			batched <- outputs
			return nil
		}, "ffmpeg")
	select {
	case outputs := <-batched:
		if len(outputs) != 1 {
			t.Fatalf("batch outputs %+v", outputs)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the batch never ran")
	}
	// The batch hands back before the warm publishes its files; wait for it
	// to free its slot so no write lands after the test's temp dir is torn
	// down. Every other slot stays busy, so this leaves capacity minus one.
	waitForCondition(t, func() bool { return len(c.warmSem) == cap(c.warmSem)-1 }, func() {})
}

type timedFallbackSource struct{ *fakeEmbeddedSource }

func (s *timedFallbackSource) WholeTrack(context.Context, string, EmbeddedSubtitleRef) (*SubtitlePacketInput, error) {
	time.Sleep(90 * time.Second) //nolint:forbidigo // synctest advances virtual time through the foreground wait
	return nil, errors.New("whole track still being read")
}

type progressWriter struct {
	last       time.Time
	longestGap time.Duration
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.longestGap = max(w.longestGap, time.Since(w.last))
	w.last = time.Now()
	return len(p), nil
}

// The source's foreground wait can expire before a demux finishes. A
// client with a 30-second read timeout still needs progress in that gap.
func TestKeepaliveCoversSlowWholeReadAndFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, source := newTestCache(t)
		c.SetEmbeddedSource(&timedFallbackSource{fakeEmbeddedSource: &fakeEmbeddedSource{}})
		writer := &progressWriter{last: time.Now()}
		extract := func(_ context.Context, opts StreamExtractOpts) error {
			time.Sleep(40 * time.Second) //nolint:forbidigo // synctest models fallback latency beyond the read timeout
			_, err := io.WriteString(opts.Writer, "WEBVTT\n\n00:01.000 --> 00:02.000\nvisible\n")
			return err
		}
		err := c.sourced(extract)(t.Context(), StreamExtractOpts{
			InputPath: source, SourceCodec: "subrip", Embedded: testEmbeddedRef, Writer: writer,
		})
		if err != nil {
			t.Fatal(err)
		}
		if writer.longestGap > 30*time.Second {
			t.Fatalf("valid extraction left the viewer without bytes for %v; a 30-second read timeout expires", writer.longestGap)
		}
	})
}

// A WebVTT or SubRip cue counts only with text after its timing line.
func TestHasCueNeedsText(t *testing.T) {
	for doc, want := range map[string]bool{
		"WEBVTT\n":                                     false,
		"WEBVTT\n\n00:01.000 --> 00:02.000\n":          false,
		"WEBVTT\n\n00:01.000 --> 00:02.000\n\n":        false,
		"WEBVTT\n\n00:01.000 --> 00:02.000\n  \n":      false,
		"WEBVTT\n\n00:01.000 --> 00:02.000\nHello\n":   true,
		"1\r\n00:00:01,000 --> 00:00:02,000\r\nHi\r\n": true,
	} {
		if got := hasCue(subtitleMuxerWebVTT, []byte(doc)); got != want {
			t.Errorf("hasCue(%q) = %v, want %v", doc, got, want)
		}
	}
}
