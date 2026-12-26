package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

func TestServeExtractConcurrentViewersShareOneFill(t *testing.T) {
	for _, tc := range []struct {
		track int
		codec string
	}{
		{0, "subrip"},
		{1, "ass"},
		{2, "hdmv_pgs_subtitle"},
	} {
		if !c.HasCommittedEntry(source, "", tc.track, tc.codec, "") {
			t.Fatalf("committed %s track %d not visible", tc.codec, tc.track)
		}
	}
	if c.HasCommittedEntry(source, "", 0, "hdmv_pgs_subtitle", "") {
		t.Fatal("PGS must not read the VTT entry at the same ordinal")
	}
	var nilCache *SubtitleCache
	if nilCache.HasCommittedEntry(source, "", 0, "subrip", "") {
		t.Fatal("nil cache must read as a miss")
	}
}

// HasCommittedTextEntry is identity-keyed for a virtual source: the same
// generation bucket and identity that a warm commits under is what the serve
// path queries, so a handler can trust a hit to be the artifact it will read.
// The cache identity carries the row's probed subtitle layout, so an artifact
// committed against one inventory is not served under another. An unchanged
// layout keeps the same identity (the cache survives ordinary re-probing);
// a changed one re-keys it.

func TestHasCommittedTextEntryVirtualIdentity(t *testing.T) {
	c, source := newTestCache(t)
	const identity = "virtual-result-window-1"
	fill := c.beginFill(source, identity, 0, subtitleFormatASS)
	if fill == nil {
		t.Fatal("failed to reserve identity-keyed fill")
	}
	if _, err := fill.Tee(io.Discard).Write([]byte("[Script Info]\n")); err != nil {
		t.Fatal(err)
	}
	if err := fill.Commit(); err != nil {
		t.Fatal(err)
	}

	if !c.HasCommittedTextEntry(source, identity, 0, "ass", "") {
		t.Fatal("committed ass entry must be visible under its virtual identity")
	}
	if c.HasCommittedTextEntry(source, "virtual-result-other", 0, "ass", "") {
		t.Fatal("a different virtual identity must not read the entry")
	}
}

// A duplicate request that joins an in-flight fill which outlives its bounded
// wait must answer retryable instead of holding the connection open and then
// stacking a second full extract for the same key. This is the production
// shape: a 16 s remote demux and a client that refetches the same track.
func TestServeExtractTextBusyFillAnswersRetryableWithoutStacking(t *testing.T) {
	c, source := newTestCache(t)
	c.fillWaitTimeout = 30 * time.Millisecond
	opts := StreamExtractOpts{InputPath: source, SourceCodec: "subrip"}

	held := c.beginFill(source, "", 0, SubtitleFormatVTTV3)
	if held == nil {
		t.Fatal("failed to hold the in-flight fill")
	}
	defer held.Discard()

	extracted := false
	err := c.ServeExtract(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts,
		func(context.Context, StreamExtractOpts) error {
			extracted = true
			return nil
		})
	var retry *SubtitleExtractionRetryError
	if !errors.As(err, &retry) {
		t.Fatalf("duplicate extract error = %v, want the retryable busy answer", err)
	}
	if retry.RetryAfter != subtitleFillBusyRetryAfter {
		t.Fatalf("Retry-After = %s, want %s", retry.RetryAfter, subtitleFillBusyRetryAfter)
	}
	if extracted {
		t.Fatal("the duplicate request ran its own extraction while another fill was in flight")
	}
	select {
	case <-held.done:
		t.Fatal("the duplicate request settled the fill it was waiting on")
	default:
	}
}

// The cached VTT is served without running ffmpeg again: the identity that
// committed the artifact is the identity the next request resolves.
func TestServeExtractTextCachedArtifactSkipsExtract(t *testing.T) {
	c, source := newTestCache(t)
	opts := StreamExtractOpts{InputPath: source, SourceCodec: "subrip"}
	const payload = "WEBVTT\n\n00:00.000 --> 00:01.000\ncached\n"

	calls := 0
	first := httptest.NewRecorder()
	if err := c.ServeExtract(first, httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts,
		func(_ context.Context, o StreamExtractOpts) error {
			calls++
			_, err := io.WriteString(o.Writer, payload)
			return err
		}); err != nil {
		t.Fatal(err)
	}

	second := httptest.NewRecorder()
	if err := c.ServeExtract(second, httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts,
		func(context.Context, StreamExtractOpts) error {
			calls++
			return errors.New("the cached artifact must be served without a re-extract")
		}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("extract calls = %d, want 1 (the fill)", calls)
	}
	if got := second.Body.String(); got != payload {
		t.Fatalf("cached body = %q, want %q", got, payload)
	}
}

// A fill that misses the cache while another fill for the same key is in flight
// must wait for that fill and serve its committed bytes — a plan-time warm is
// not duplicated by the first client fetch. Exactly one extract (the warm)
// runs.
func TestServeExtractTextWaitsForInFlightFillAndServesCommitted(t *testing.T) {
	c, source := newTestCache(t)
	opts := StreamExtractOpts{InputPath: source, SourceCodec: "subrip"}

	var (
		mu    sync.Mutex
		calls int
	)
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseFn)
	done := c.WarmTrackInBackground(opts, func(ctx context.Context, o StreamExtractOpts) error {
		mu.Lock()
		calls++
		mu.Unlock()
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		_, err := io.WriteString(o.Writer, "WARM TRACK")
		return err
	}, "")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background warm did not start")
	}

	clientDone := make(chan error, 1)
	rec := httptest.NewRecorder()
	go func() {
		clientDone <- c.ServeExtract(rec, httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts, func(_ context.Context, o StreamExtractOpts) error {
			mu.Lock()
			calls++
			mu.Unlock()
			_, err := io.WriteString(o.Writer, "CLIENT TRACK")
			return err
		})
	}()

	// The client must be waiting on the warm, not running its own demux.
	select {
	case err := <-clientDone:
		t.Fatalf("client returned before the warm committed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	releaseFn()
	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("background warm did not finish")
	}

	if got := rec.Body.String(); got != "WARM TRACK" {
		t.Fatalf("client body = %q, want the warm's committed bytes", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("extract ran %d times, want exactly 1 (the warm)", calls)
	}
}

// With no in-flight fill the cold path streams from its own extract unchanged.
func TestServeExtractTextColdPathStreamsImmediately(t *testing.T) {
	c, source := newTestCache(t)
	opts := StreamExtractOpts{InputPath: source, SourceCodec: "subrip"}
	calls := 0
	rec := httptest.NewRecorder()
	if err := c.ServeExtract(rec, httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts, func(_ context.Context, o StreamExtractOpts) error {
		calls++
		_, err := io.WriteString(o.Writer, "COLD TRACK")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("cold path extract calls = %d, want 1", calls)
	}
	if got := rec.Body.String(); got != "COLD TRACK" {
		t.Fatalf("cold body = %q", got)
	}
}

// When the fill a request is waiting on fails without committing, the waiter
// must take over the reservation and extract its own response rather than
// hanging or dereferencing a nil fill.
func TestServeExtractTextInFlightFillFailureRetries(t *testing.T) {
	c, source := newTestCache(t)
	opts := StreamExtractOpts{InputPath: source, SourceCodec: "subrip"}

	held := c.beginFill(source, "", 0, SubtitleFormatVTTV3)
	if held == nil {
		t.Fatal("failed to hold the in-flight fill")
	}

	clientDone := make(chan error, 1)
	rec := httptest.NewRecorder()
	go func() {
		clientDone <- c.ServeExtract(rec, httptest.NewRequest(http.MethodGet, "/subtitle", nil), opts, func(_ context.Context, o StreamExtractOpts) error {
			_, err := io.WriteString(o.Writer, "CLIENT TRACK")
			return err
		})
	}()

	select {
	case err := <-clientDone:
		t.Fatalf("client returned before the held fill settled: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// The holder fails: no entry lands, so the waiter re-attempts the fill.
	held.Discard()

	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.String(); got != "CLIENT TRACK" {
		t.Fatalf("body = %q", got)
	}
	f, _, ok := c.lookup(source, "", 0, SubtitleFormatVTTV3)
	if !ok {
		t.Fatal("waiter's takeover extract was not committed")
	}
	_ = f.Close()
}

// A canceled waiter returns its context error instead of blocking until the
// in-flight fill finishes, and must not touch the holder's fill.
func TestServeExtractTextWaitHonorsContextCancel(t *testing.T) {
	c, source := newTestCache(t)
	opts := StreamExtractOpts{InputPath: source, SourceCodec: "subrip"}

	held := c.beginFill(source, "", 0, SubtitleFormatVTTV3)
	if held == nil {
		t.Fatal("failed to hold the in-flight fill")
	}
	defer held.Discard()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	extracted := false
	err := c.ServeExtract(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/subtitle", nil), opts, func(context.Context, StreamExtractOpts) error {
		extracted = true
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline", err)
	}
	if extracted {
		t.Fatal("canceled waiter must not extract")
	}
}

// The SUP full-track path gets the same treatment: a request arriving while a
// fill is in flight waits and serves the committed .sup instead of running a
// duplicate full demux.
func TestServeSUPExtractWaitsForInFlightFill(t *testing.T) {
	c, source := newTestCache(t)
	opts := supExtractOpts(source, 0)

	held := c.beginFill(source, "", 0, subtitleFormatSUP)
	if held == nil {
		t.Fatal("failed to hold the in-flight fill")
	}

	extracted := false
	clientDone := make(chan error, 1)
	rec := httptest.NewRecorder()
	go func() {
		clientDone <- c.ServeSUPExtract(rec, httptest.NewRequest(http.MethodGet, "/sub.sup", nil), opts, func(_ context.Context, o StreamExtractOpts) error {
			extracted = true
			_, err := o.Writer.Write([]byte("CLIENT SUP"))
			return err
		})
	}()

	select {
	case err := <-clientDone:
		t.Fatalf("client returned before the fill committed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// The holder commits: the waiter must serve these bytes from cache.
	if _, err := held.Tee(io.Discard).Write([]byte("SUP PAYLOAD")); err != nil {
		t.Fatal(err)
	}
	if err := held.Commit(); err != nil {
		t.Fatal(err)
	}

	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.String(); got != "SUP PAYLOAD" {
		t.Fatalf("client body = %q, want the committed .sup", got)
	}
	// A committed entry is served with Last-Modified, never a streamed 200.
	if rec.Header().Get("Last-Modified") == "" {
		t.Fatal("waited serve must be a cached ServeContent response")
	}
	if extracted {
		t.Fatal("waited request must not run its own extract")
	}
}

// newTestCache builds a cache rooted under a temp transcode dir and returns
// it with the path of a fake source media file.
func newTestCache(t *testing.T) (*SubtitleCache, string) {
	t.Helper()
	base := t.TempDir()
	source := filepath.Join(base, "movie.mkv")
	if err := os.WriteFile(source, []byte("fake mkv contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	return NewSubtitleCache(func() string { return base }), source
}

// fillEntry populates the cache for source+track with the given payload via
// the real BeginFill → Tee → Commit path.
func fillEntry(t *testing.T, c *SubtitleCache, source string, track int, payload string) {
	t.Helper()
	fill := c.BeginFill(source, track)
	if fill == nil {
		t.Fatalf("BeginFill returned nil for track %d", track)
	}
	if _, err := fill.Tee(io.Discard).Write([]byte(payload)); err != nil {
		t.Fatalf("tee write: %v", err)
	}
	if err := fill.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// supExtractOpts builds the base extract options a handler would pass to
// ServeSUPExtract for a PGS track.
func supExtractOpts(source string, track int) StreamExtractOpts {
	return StreamExtractOpts{
		InputPath:   source,
		TrackIndex:  track,
		SourceCodec: "hdmv_pgs_subtitle",
	}
}

// windowedSupOpts builds options for a windowed (?windowed=1) PGS request.
func windowedSupOpts(source string, track int, seek, duration float64) StreamExtractOpts {
	opts := supExtractOpts(source, track)
	opts.AllowWindow = true
	opts.SeekSeconds = seek
	opts.DurationSeconds = duration
	return opts
}

func readAllAndClose(t *testing.T, f *os.File) string {
	t.Helper()
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSubtitleCacheInvalidatedBySourceMtime(t *testing.T) {
	c, source := newTestCache(t)
	fillEntry(t, c, source, 0, "old extract")

	newTime := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(source, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := c.Lookup(source, 0); ok {
		t.Fatal("expected miss after source mtime changed")
	}

	// Re-filling under the new source identity overwrites, and the stale
	// sibling entry is cleaned up.
	fillEntry(t, c, source, 0, "new extract")
	f, _, ok := c.Lookup(source, 0)
	if !ok {
		t.Fatal("expected hit after refill")
	}
	if got := readAllAndClose(t, f); got != "new extract" {
		t.Fatalf("cached content = %q", got)
	}
	if n := countCacheEntries(t, c); n != 1 {
		t.Fatalf("stale sibling not removed: %d entries", n)
	}
}

func TestSubtitleCacheCommitRefusesChangedSource(t *testing.T) {
	c, source := newTestCache(t)
	fill := c.BeginFill(source, 0)
	if fill == nil {
		t.Fatal("BeginFill returned nil")
	}
	if _, err := fill.Tee(io.Discard).Write([]byte("extract from old source")); err != nil {
		t.Fatal(err)
	}
	// Source replaced mid-extract.
	newTime := time.Now().Add(time.Hour)
	if err := os.Chtimes(source, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if err := fill.Commit(); err == nil {
		t.Fatal("Commit must refuse when source changed mid-fill")
	}
	if n := countCacheFiles(t, c); n != 0 {
		t.Fatalf("refused commit left %d files", n)
	}
}

func TestSubtitleCacheEvictionUnderCap(t *testing.T) {
	c, source := newTestCache(t)
	c.maxBytes = 25 // each payload below is 10 bytes

	base := time.Now().Add(-time.Hour)
	for track := 0; track < 3; track++ {
		fillEntry(t, c, source, track, fmt.Sprintf("0123456%03d", track))
		// Pin distinct LRU mtimes: track 0 oldest.
		path := entryPath(t, c, source, track)
		mt := base.Add(time.Duration(track) * time.Minute)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	// 4th commit (10 bytes) pushes the total to 40 > 25; eviction must
	// remove the two oldest entries (tracks 0 and 1) to get back to 20.
	fillEntry(t, c, source, 3, "0123456003")

	for track, want := range map[int]bool{0: false, 1: false, 2: true, 3: true} {
		_, _, ok := c.Lookup(source, track)
		if ok != want {
			t.Errorf("track %d cached = %v, want %v", track, ok, want)
		}
	}
}

// A window cut from the cached track must start at the last display set a PGS
// decoder can start from, or the screen up at the seek point can't be drawn
// (#2459), and still end where the client asked.
func TestServeSUPExtractWindowedStartsAtDecoderReset(t *testing.T) {
	// Epochs start at 100 s and 1000 s; every other set is a normal one.
	var cues []float64
	for at := 100.0; at <= 1100; at += 20 {
		cues = append(cues, at)
	}
	track := testSupStream(cues, 0)
	for offset, n := 0, 0; offset < len(track); offset += 13 + int(binary.BigEndian.Uint16(track[offset+11:])) {
		if track[offset+10] == 0x16 {
			if at := cues[n]; at != 100 && at != 1000 {
				track[offset+13+7] = 0
			}
			n++
		}
	}
	for _, tc := range []struct {
		name                       string
		position, duration         float64
		wantPosition, wantDuration float64
	}{
		{"inside an epoch", 1090, 600, 1000, 690},
		{"open to the end", 1090, 0, 1000, 0},
		{"too far into an epoch", 990, 600, 990, 600},
		{"before the first set", 50, 600, 0, 650},
		{"past a cut-off last header", 1200, 600, 1000, 800},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, source := newTestCache(t)
			fillEntry(t, c, source, 0, string(track)+"PG\x00")
			req := httptest.NewRequest(http.MethodGet, "/sub.sup", nil)
			var got StreamExtractOpts
			err := c.ServeSUPExtract(httptest.NewRecorder(), req, windowedSupOpts(source, 0, tc.position, tc.duration), func(_ context.Context, opts StreamExtractOpts) error {
				got = opts
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got.SeekSeconds != tc.wantPosition || got.DurationSeconds != tc.wantDuration {
				t.Fatalf("window at %gs for %gs read from %gs for %gs, want %gs for %gs", tc.position, tc.duration,
					got.SeekSeconds, got.DurationSeconds, tc.wantPosition, tc.wantDuration)
			}
		})
	}
}

func TestServeSUPExtractNilCacheStreams(t *testing.T) {
	var c *SubtitleCache
	extract := func(_ context.Context, opts StreamExtractOpts) error {
		_, err := opts.Writer.Write([]byte("UNCACHED"))
		return err
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/sub.sup", nil)
	if err := c.ServeSUPExtract(rec, req, supExtractOpts("/nonexistent.mkv", 0), extract); err != nil {
		t.Fatal(err)
	}
	if rec.Body.String() != "UNCACHED" {
		t.Fatalf("body = %q", rec.Body.String())
	}

	// Windowed requests on a nil cache stream too (no lookup, no warm).
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/sub.sup?windowed=1&position=10", nil)
	if err := c.ServeSUPExtract(rec, req, windowedSupOpts("/nonexistent.mkv", 0, 10, 3600), extract); err != nil {
		t.Fatal(err)
	}
	if rec.Body.String() != "UNCACHED" {
		t.Fatalf("windowed body = %q", rec.Body.String())
	}
}

// entryPath computes the committed entry path for source+track.
func entryPath(t *testing.T, c *SubtitleCache, source string, track int) string {
	t.Helper()
	src, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(c.dir(), subtitleCacheFormatKey(source, track, src.ModTime(), src.Size(), "sup"))
}

// countCacheEntries counts committed .sup entries in the cache dir.
func countCacheEntries(t *testing.T, c *SubtitleCache) int {
	t.Helper()
	return countMatching(t, c, func(name string) bool {
		return strings.HasSuffix(name, ".sup") && !strings.Contains(name, ".part-")
	})
}

// countCacheFiles counts every file in the cache dir, temp files included.
func countCacheFiles(t *testing.T, c *SubtitleCache) int {
	t.Helper()
	return countMatching(t, c, func(string) bool { return true })
}

func countMatching(t *testing.T, c *SubtitleCache, match func(string) bool) int {
	t.Helper()
	entries, err := os.ReadDir(c.dir())
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if match(e.Name()) {
			n++
		}
	}
	return n
}
