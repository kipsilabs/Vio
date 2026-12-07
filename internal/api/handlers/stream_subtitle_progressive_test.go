package handlers

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// A deep bounded bitmap page is extracted, not refused. The request carries its
// own window, and the extract seeks to it: a 120 s page at 3000 s of a 102 MB
// cued MKV read 13.0 MB in total, where the prefix scan the old gate priced read
// 93.9 MB. Production answered such requests `subtitle_page_too_costly` in
// 6-12 ms, 27 times over six minutes, without reading a byte.
func TestVirtualDeepBitmapPageSeeksItsWindowInsteadOfBeingRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "ffmpeg.args")
	handler, session, file, _ := newVirtualSubtitleWindowFixture(t, dir,
		pgsWindowStubScript(argsLog))
	// An 18 GB release that runs two hours reads ~2.5 MB/s: the page at 3600 s
	// would discard about 9 GB of container if it could not seek, and its own
	// window is 300 MB.
	file.FileSize = 18 << 30
	file.Duration = 7200
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "fr"}}
	session.VirtualSubtitleTracks = file.SubtitleTracks
	session.IsPaused = false
	session.Position = 3600
	writeSubtitleLayoutProbe(t, dir, file.SubtitleTracks...)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/subtitle?windowed=1&position=3600&duration=120", nil)
	handler.streamEmbeddedSubtitle(rec, req, file, 0, session, false)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the page (body %q)", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		t.Fatal("the page produced no bytes")
	}
	// The extract that produced it seeks to the page and keeps the window on the
	// source timeline, which is the behavior the cost gate now prices.
	if got := countArgsMatching(t, argsLog, "-ss 3600.000", "-copyts"); got != 1 {
		t.Fatalf("windowed extracts with the page seek = %d, want 1", got)
	}
	if _, warm := ffmpegLogLines(t, argsLog); warm != 0 {
		t.Fatalf("full-track fills = %d, want none: the page did not need the artifact", warm)
	}
}

// A live layout that differs from the plan only in metadata is not a rotation.
// The provider listing says French and the container carries no language tag
// (`und`). Extraction addresses the ordinal, so the page at that ordinal is still
// the subtitles the plan promised, and a successful extract must not be thrown
// away because a later probe compares tags.
func TestVirtualMetadataOnlyLayoutDriftDoesNotWithholdTheTrack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "ffmpeg.args")
	gate := filepath.Join(dir, "warm-gate")
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	handler, session, file, _ := newVirtualSubtitleWindowFixture(t, dir, warmArgsLogScript(argsLog, gate))
	file.FileSize = 18 << 30
	file.Duration = 7200
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "subrip", Language: "fr"}}
	session.VirtualSubtitleTracks = file.SubtitleTracks
	session.Position = 3600
	writeSubtitleLayoutProbe(t, dir, models.SubtitleTrack{Index: 0, Codec: "subrip", Language: "und"})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/subtitle?windowed=1&position=3600&duration=120", nil)
	handler.streamEmbeddedSubtitle(rec, req, file, 0, session, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("page after metadata drift = %d %q, want the track served", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		t.Fatal("the page produced no bytes")
	}
	// The successful extract left no rotation verdict behind: the same track's
	// next page is not answered as if the plan were stale.
	if action := handler.claimSubtitleLayoutMiss(&playback.StreamExtractOpts{
		CacheIdentity: virtualSubtitleCacheIdentity(file, session.VirtualSourceURI, 0),
		TrackIndex:    0,
	}, time.Now()); action != subtitleLayoutNoMiss {
		t.Fatalf("a metadata-only difference left a rotation verdict behind: action=%d", action)
	}
}

// planOrdinalStillCarries is the narrow fallback: it carries a same-class track
// at the plan ordinal when the live layout cannot contradict the plan, and
// refuses everything that is a real rotation.
func TestPlanOrdinalFallbackCarriesOnlyMetadataDrift(t *testing.T) {
	plan := models.SubtitleTrack{Index: 0, Codec: "subrip", Language: "fr"}
	cases := []struct {
		name    string
		live    []models.SubtitleTrack
		ordinal int
		want    bool
	}{
		{"no language tag in the container", []models.SubtitleTrack{{Index: 0, Codec: "subrip", Language: "und"}}, 0, true},
		{"language absent from the container", []models.SubtitleTrack{{Index: 0, Codec: "subrip"}}, 0, true},
		{"a different named language", []models.SubtitleTrack{{Index: 0, Codec: "subrip", Language: "en"}}, 0, false},
		{"a different class", []models.SubtitleTrack{{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "und"}}, 0, false},
		{"the plan ordinal is gone", []models.SubtitleTrack{{Index: 0, Codec: "subrip", Language: "und"}}, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := planOrdinalStillCarries(plan, tc.live, tc.ordinal, ""); ok != tc.want {
				t.Fatalf("carried = %v, want %v", ok, tc.want)
			}
		})
	}
}

// A warm that positively finds no carryable track for the plan ordinal answers
// the next page retryably, never with the 409 that tells the client to replan.
// The verdict is our background fill's opinion; production turned it into seven
// 409s after a successful page and left the viewer with subtitles off and no way
// back, because the replan re-derived the same plan.
func TestWarmLayoutVerdictAnswersRetryablyNotReplanned(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "ffmpeg.args")
	handler, session, file, _ := newVirtualSubtitleWindowFixture(t, dir,
		pgsWindowStubScript(argsLog))
	file.FileSize = 18 << 30
	file.Duration = 7200
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "fr"}}
	session.VirtualSubtitleTracks = file.SubtitleTracks
	session.IsPaused = true
	session.Position = 3600
	// The live release carries a different class entirely: no plan track can be
	// carried, so the warm records a positive rotation verdict.
	writeSubtitleLayoutProbe(t, dir, models.SubtitleTrack{Index: 3, Codec: "subrip", Language: "en"})

	opts := playback.StreamExtractOpts{
		InputPath:       "unused",
		CacheIdentity:   virtualSubtitleCacheIdentity(file, session.VirtualSourceURI, 0),
		TrackIndex:      0,
		SourceCodec:     "hdmv_pgs_subtitle",
		SeekSeconds:     3600,
		DurationSeconds: 120,
		AllowWindow:     true,
		WindowRequested: true,
		FFmpegPath:      filepath.Join(dir, "ffmpeg"),
	}
	handler.warmVirtualSubtitleForWaitingPage(file, file.SubtitleTracks[0], session, opts, nil, true, "")
	handler.waitForBackgroundSubtitleWarms()
	// The state transition the test reads: the fill recorded the verdict.
	if action := handler.claimSubtitleLayoutMiss(&opts, time.Now()); action != subtitleLayoutRecoverOnce {
		t.Fatalf("the warm recorded no layout verdict for the page to answer from: action=%d", action)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/subtitle?windowed=1&position=3600&duration=120", nil)
	handler.streamEmbeddedSubtitle(rec, req, file, 0, session, false)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("page from the warm verdict = %d %q, want the retryable 503", rec.Code, rec.Body.String())
	}
	if rec.Code == http.StatusConflict {
		t.Fatal("a background verdict answered the client's plan as stale")
	}
	if got := rec.Header().Get("Retry-After"); got == "" {
		t.Fatal("the retryable refusal carries no Retry-After")
	}
	if !strings.Contains(rec.Body.String(), `"error":"subtitle_source_unavailable"`) {
		t.Fatalf("body = %q, want the source-unavailable problem code", rec.Body.String())
	}
	if window, warm := ffmpegLogLines(t, argsLog); window != 0 || warm != 0 {
		t.Fatalf("extractions = %d windowed, %d whole-track, want none", window, warm)
	}
}

// A live release that carries the planned language under a different text class
// is a remappable drift, not a source failure. The catalog row advertises
// subrip, the live relay input has no webvtt-class track at all, but the German
// track is there as ASS: both classes extract through the WebVTT muxer for a
// .vtt URL, so the page must be read from that ASS ordinal and converted, not
// answered `subtitle_source_changed`/`subtitle_source_unavailable` forever.
func TestVirtualCrossClassTextDriftRemapsAndServes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "ffmpeg.args")
	gate := filepath.Join(dir, "warm-gate")
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	handler, session, file, _ := newVirtualSubtitleWindowFixture(t, dir, warmArgsLogScript(argsLog, gate))
	file.FileSize = 18 << 30
	file.Duration = 7200
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "subrip", Language: "de"}}
	session.VirtualSubtitleTracks = file.SubtitleTracks
	session.Position = 3600
	// The live input exposes no webvtt-class track: the German track sits at
	// ordinal 1 as ASS, between bitmap tracks.
	writeSubtitleLayoutProbe(t, dir,
		models.SubtitleTrack{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "en"},
		models.SubtitleTrack{Index: 1, Codec: "ass", Language: "de"},
		models.SubtitleTrack{Index: 2, Codec: "hdmv_pgs_subtitle", Language: "fr"},
	)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/subtitle?windowed=1&position=3600&duration=120", nil)
	handler.streamEmbeddedSubtitle(rec, req, file, 0, session, true, "vtt")
	if rec.Code != http.StatusOK {
		t.Fatalf("page = %d %q, want the cross-class remap served", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		t.Fatal("the page produced no bytes")
	}
	// The extract maps the live ASS ordinal, not the plan's subrip ordinal 0,
	// and still asks ffmpeg for WebVTT.
	if got := countArgsMatching(t, argsLog, "-map 0:s:1", "-c:s webvtt"); got == 0 {
		t.Fatalf("no extract mapped the live ASS ordinal as WebVTT")
	}
	if got := countArgsMatching(t, argsLog, "-map 0:s:0"); got != 0 {
		t.Fatalf("extractions mapped the plan ordinal = %d, want the remapped live ordinal", got)
	}
}

// The cross-class fallback must not turn a genuine miss into a serve. A live
// layout that exposes the language only as PGS keeps the retryable 503 and
// spawns no extraction.
func TestVirtualCrossClassTextDriftStillRefusesABitmapOnlyLayout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "ffmpeg.args")
	handler, session, file, _ := newVirtualSubtitleWindowFixture(t, dir, pgsWindowStubScript(argsLog))
	file.FileSize = 18 << 30
	file.Duration = 7200
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "subrip", Language: "de"}}
	session.VirtualSubtitleTracks = file.SubtitleTracks
	session.Position = 3600
	writeSubtitleLayoutProbe(t, dir,
		models.SubtitleTrack{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "de"},
		models.SubtitleTrack{Index: 1, Codec: "dvd_subtitle", Language: "de"},
	)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/subtitle?windowed=1&position=3600&duration=120", nil)
	handler.streamEmbeddedSubtitle(rec, req, file, 0, session, true, "vtt")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("bitmap-only page = %d %q, want the retryable 503", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"error":"subtitle_source_unavailable"`) {
		t.Fatalf("body = %q, want the source-unavailable problem code", rec.Body.String())
	}
	if window, warm := ffmpegLogLines(t, argsLog); window != 0 || warm != 0 {
		t.Fatalf("extractions = %d windowed, %d whole-track, want none", window, warm)
	}
}

// A probe that fails (provider timeout, relay error) says nothing about the
// release. It must not leave a rotation verdict behind: the next page is still
// served, because a failed probe is not evidence about the bytes.
func TestVirtualBitmapLayoutProbeErrorRecordsNoRotationVerdict(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "ffmpeg.args")
	handler, session, file, _ := newVirtualSubtitleWindowFixture(t, dir,
		pgsWindowStubScript(argsLog))
	file.FileSize = 18 << 30
	file.Duration = 7200
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "fr"}}
	session.VirtualSubtitleTracks = file.SubtitleTracks
	session.IsPaused = true
	session.Position = 3600
	// The probe itself fails rather than reporting a layout.
	writeExecutableScript(t, filepath.Join(dir, "ffprobe"), "#!/bin/sh\nexit 1\n")

	opts := playback.StreamExtractOpts{
		InputPath:       "unused",
		CacheIdentity:   virtualSubtitleCacheIdentity(file, session.VirtualSourceURI, 0),
		TrackIndex:      0,
		SourceCodec:     "hdmv_pgs_subtitle",
		SeekSeconds:     3600,
		DurationSeconds: 120,
		AllowWindow:     true,
		WindowRequested: true,
		FFmpegPath:      filepath.Join(dir, "ffmpeg"),
	}
	handler.warmVirtualSubtitleForWaitingPage(file, file.SubtitleTracks[0], session, opts, nil, true, "")
	handler.waitForBackgroundSubtitleWarms()
	if action := handler.claimSubtitleLayoutMiss(&opts, time.Now()); action != subtitleLayoutNoMiss {
		t.Fatalf("a failed probe left a rotation verdict behind: action=%d", action)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/subtitle?windowed=1&position=3600&duration=120", nil)
	handler.streamEmbeddedSubtitle(rec, req, file, 0, session, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("page after a failed probe = %d %q, want the page", rec.Code, rec.Body.String())
	}
}

// A bitmap page that could not be cut from the source at an affordable read cost
// is waiting for the track's progressive artifact, and that artifact only exists
// if the whole-track fill runs. This is the one case where a bitmap fill is
// started while the viewer is playing: the bounded page prefetch would re-read
// the same source for pages the fill is already publishing.
func TestVirtualWaitingBitmapPageWarmsWholeTrackWhilePlaying(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "ffmpeg.args")
	handler, session, file, virtualURI := newVirtualSubtitleWindowFixture(t, dir,
		"#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+argsLog+"'\nprintf 'PG'\n")
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "hdmv_pgs_subtitle"}}
	session.VirtualSubtitleTracks = file.SubtitleTracks
	session.IsPaused = false
	// A known, large container is what a page cannot be extracted from
	// cheaply; the whole-track fill is the page path for it.
	file.FileSize = virtualSubtitleImplicitWindowMinSourceBytes
	writeSubtitleLayoutProbe(t, dir, file.SubtitleTracks...)
	identity := virtualSubtitleCacheIdentity(file, virtualURI, 0)

	handler.warmVirtualSubtitleForWaitingPage(file, file.SubtitleTracks[0], session, playback.StreamExtractOpts{
		InputPath:       "unused",
		CacheIdentity:   identity,
		SourceSizeBytes: file.FileSize,
		TrackIndex:      0,
		SourceCodec:     "hdmv_pgs_subtitle",
		SeekSeconds:     600,
		DurationSeconds: 120,
		FFmpegPath:      filepath.Join(dir, "ffmpeg"),
	}, nil, true, "")

	waitForWarmInvocation(t, argsLog)
	window, warm := ffmpegLogLines(t, argsLog)
	if warm != 1 {
		t.Fatalf("full-track fills = %d, want exactly 1", warm)
	}
	if window != 0 {
		t.Fatalf("bounded page extracts = %d, want none: the fill is the page path", window)
	}
	waitForCommittedEntry(t, handler.SubtitleCache, identity, 0, "hdmv_pgs_subtitle")
}

// A warm's rotation verdict may be stale: the release can rotate back, and the
// verdict names the warm's relay registration, not the one a later page would
// use. The first page inside the TTL must be allowed exactly one probe of a
// fresh registration; every other page keeps the fast refusal so the loop the
// verdict exists to stop cannot come back.
func TestSubtitleLayoutMissAllowsOneRecoveryProbe(t *testing.T) {
	handler := &StreamHandler{}
	opts := &playback.StreamExtractOpts{CacheIdentity: "identity", TrackIndex: 3}
	key := virtualSubtitleLayoutKey(opts.CacheIdentity, opts.TrackIndex)
	now := time.Now()

	if action := handler.claimSubtitleLayoutMiss(opts, now); action != subtitleLayoutNoMiss {
		t.Fatalf("claim without a verdict = %d, want %d", action, subtitleLayoutNoMiss)
	}

	handler.rememberVirtualSubtitleLayoutMiss(key, now, false)
	if action := handler.claimSubtitleLayoutMiss(opts, now.Add(time.Second)); action != subtitleLayoutRecoverOnce {
		t.Fatalf("first claim = %d, want %d", action, subtitleLayoutRecoverOnce)
	}
	if action := handler.claimSubtitleLayoutMiss(opts, now.Add(2*time.Second)); action != subtitleLayoutFastRefuse {
		t.Fatalf("second claim = %d, want %d", action, subtitleLayoutFastRefuse)
	}

	// A probe that re-found the rotation must not re-arm another probe.
	handler.rememberVirtualSubtitleLayoutMiss(key, now.Add(3*time.Second), true)
	if action := handler.claimSubtitleLayoutMiss(opts, now.Add(4*time.Second)); action != subtitleLayoutFastRefuse {
		t.Fatalf("claim after a renewed verdict = %d, want %d", action, subtitleLayoutFastRefuse)
	}

	// A successful probe clears the verdict, so later pages are not refused.
	handler.rememberVirtualSubtitleLayout(key, *opts, now.Add(5*time.Second))
	if action := handler.claimSubtitleLayoutMiss(opts, now.Add(6*time.Second)); action != subtitleLayoutNoMiss {
		t.Fatalf("claim after a match = %d, want %d", action, subtitleLayoutNoMiss)
	}

	// An expired verdict frees the next page to probe.
	handler.rememberVirtualSubtitleLayoutMiss(key, now, false)
	if action := handler.claimSubtitleLayoutMiss(opts, now.Add(virtualSubtitleLayoutMissTTL+time.Second)); action != subtitleLayoutNoMiss {
		t.Fatalf("claim after the TTL = %d, want %d", action, subtitleLayoutNoMiss)
	}
}

// Concurrent pages must not each spend a recovery probe on the same verdict.
func TestSubtitleLayoutMissRecoveryIsSingleFlight(t *testing.T) {
	handler := &StreamHandler{}
	opts := &playback.StreamExtractOpts{CacheIdentity: "identity", TrackIndex: 1}
	handler.rememberVirtualSubtitleLayoutMiss(
		virtualSubtitleLayoutKey(opts.CacheIdentity, opts.TrackIndex), time.Now(), false)

	const pages = 16
	actions := make(chan subtitleLayoutMissAction, pages)
	var wg sync.WaitGroup
	for i := 0; i < pages; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			actions <- handler.claimSubtitleLayoutMiss(opts, time.Now())
		}()
	}
	wg.Wait()
	close(actions)

	recoveries, refusals := 0, 0
	for action := range actions {
		switch action {
		case subtitleLayoutRecoverOnce:
			recoveries++
		case subtitleLayoutFastRefuse:
			refusals++
		default:
			t.Fatalf("concurrent claim returned %d", action)
		}
	}
	if recoveries != 1 || refusals != pages-1 {
		t.Fatalf("recoveries=%d refusals=%d, want 1/%d", recoveries, refusals, pages-1)
	}
}
