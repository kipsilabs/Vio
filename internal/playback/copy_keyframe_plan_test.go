package playback

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/playback/keyframes"
)

func stubKeyframeIndex(t *testing.T, idx keyframes.Index, err error) {
	t.Helper()
	previous := loadKeyframeIndex
	loadKeyframeIndex = func(string) (keyframes.Index, error) { return idx, err }
	t.Cleanup(func() { loadKeyframeIndex = previous })
}

func stubHTTPKeyframeIndex(t *testing.T, idx keyframes.Index, err error) {
	t.Helper()
	previous := loadHTTPKeyframeIndex
	loadHTTPKeyframeIndex = func(context.Context, *http.Client, string) (keyframes.Index, error) { return idx, err }
	t.Cleanup(func() { loadHTTPKeyframeIndex = previous })
}

func plannedOpts() TranscodeOpts {
	return TranscodeOpts{
		InputPath:        "/media/episode.mkv",
		SessionID:        "planned",
		TargetCodecVideo: "copy",
		TargetCodecAudio: "copy",
		SegmentDuration:  2,
		TotalDuration:    10,
		KeyframePlaylist: true,
	}
}

func TestPlanCopySegments(t *testing.T) {
	// The container runs to 12s, but FFmpeg's last segment ends with the
	// video at 10s.
	stubKeyframeIndex(t, keyframes.Index{Keyframes: []float64{0, 1, 2.6, 7.0, 7.4, 9.0}, Duration: 12, VideoEnd: 10}, nil)

	plan, err := planCopySegments(t.Context(), plannedOpts())
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil {
		t.Fatal("no plan for an eligible session")
	}
	// Starts 0, 2.6, 7.0, 7.4 (catching up after the long gap), 9.0; the
	// last segment runs to the video's end.
	want := []float64{2.6, 4.4, 0.4, 1.6, 1.0}
	if len(plan.durations) != len(want) {
		t.Fatalf("durations = %v, want %v", plan.durations, want)
	}
	for i := range want {
		if math.Abs(plan.durations[i]-want[i]) > 1e-9 {
			t.Fatalf("durations = %v, want %v", plan.durations, want)
		}
	}
}

// Replace the inode while preserving both the size and modification time.
func replaceCopyFixture(t *testing.T) func(string) {
	stamp := time.Unix(1770000000, 0)
	return func(path string) {
		t.Helper()
		next := path + ".next"
		if err := os.WriteFile(next, []byte("stub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(next, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, path); err != nil {
			t.Fatal(err)
		}
	}
}

// A failed probe of the source's start (its timeout, a storage error, the
// caller going away) says nothing about the file, so it records nothing. A
// rebuild fails, and the next one plans; a first start serves FFmpeg's
// playlist, which a later rebuild that plans still matches.
func TestResolveCopyPlanLeavesNoRecordWhenTheProbeFails(t *testing.T) {
	stubKeyframeIndex(t, keyframes.Index{Keyframes: []float64{0, 1, 2.6, 7.0, 7.4, 9.0}, VideoEnd: 10}, nil)
	stubInputStart(t, 0, errors.New("ffprobe failed"))
	noRecord := func(t *testing.T, opts TranscodeOpts) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(opts.OutputDir, copyPlanRecordFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("an unprobed start left a plan record: %v", err)
		}
	}
}

func TestPlanCopySegmentsKeepsFFmpegPlaylist(t *testing.T) {
	stubKeyframeIndex(t, keyframes.Index{Keyframes: []float64{0, 2, 4, 6, 8}, VideoEnd: 10}, nil)
	for name, change := range map[string]func(*TranscodeOpts){
		"setting off":      func(o *TranscodeOpts) { o.KeyframePlaylist = false },
		"encoded video":    func(o *TranscodeOpts) { o.TargetCodecVideo = "h264" },
		"unknown duration": func(o *TranscodeOpts) { o.TotalDuration = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			opts := plannedOpts()
			change(&opts)
			if plan, _ := planCopySegments(t.Context(), opts); plan != nil {
				t.Fatalf("plan = %v, want none", plan.durations)
			}
		})
	}

	// A start at a seek or mid-stream still plans the whole file: the served
	// playlist begins at segment zero and FFmpeg starts at the requested
	// segment, so a complete timeline is exactly what makes the seek native.
	for name, change := range map[string]func(*TranscodeOpts){
		"starts at a seek":  func(o *TranscodeOpts) { o.SeekSeconds = 4 },
		"starts mid-stream": func(o *TranscodeOpts) { o.StartSegmentNumber = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			opts := plannedOpts()
			change(&opts)
			plan, err := planCopySegments(t.Context(), opts)
			if err != nil || plan == nil || len(plan.durations) != 5 {
				t.Fatalf("plan = %+v, %v; want the full five-segment plan", plan, err)
			}
		})
	}

	t.Run("unknown video end falls back to the container duration", func(t *testing.T) {
		stubKeyframeIndex(t, keyframes.Index{Keyframes: []float64{0, 2, 4, 6, 8}, Duration: 10}, nil)
		plan, err := planCopySegments(t.Context(), plannedOpts())
		if err != nil || plan == nil || !slices.Equal(plan.durations, []float64{2, 2, 2, 2, 2}) {
			t.Fatalf("plan = %+v, %v; want the container-bounded plan", plan, err)
		}
	})
	t.Run("no index", func(t *testing.T) {
		stubKeyframeIndex(t, keyframes.Index{}, keyframes.ErrNoIndex)
		if plan, _ := planCopySegments(t.Context(), plannedOpts()); plan != nil {
			t.Fatalf("plan = %v, want none", plan.durations)
		}
	})
	t.Run("unreadable source", func(t *testing.T) {
		stubKeyframeIndex(t, keyframes.Index{}, errors.New("permission denied"))
		if plan, _ := planCopySegments(t.Context(), plannedOpts()); plan != nil {
			t.Fatalf("plan = %v, want none", plan.durations)
		}
	})
	t.Run("transient remote read is retryable", func(t *testing.T) {
		stubHTTPKeyframeIndex(t, keyframes.Index{}, fmt.Errorf("%w: relay 503", keyframes.ErrTransient))
		opts := plannedOpts()
		opts.InputPath = "http://127.0.0.1:1234/source/token/stream"
		plan, err := planCopySegments(t.Context(), opts)
		if plan != nil || !errors.Is(err, keyframes.ErrTransient) {
			t.Fatalf("plan = %+v, err = %v; want a retryable transient error", plan, err)
		}
	})
}

// A remote relay source is read through the HTTP range reader, and its quick
// index has no VideoEnd, so the plan is bounded by the container duration.
func TestPlanCopySegmentsReadsRemoteRelay(t *testing.T) {
	stubHTTPKeyframeIndex(t, keyframes.Index{Keyframes: []float64{0, 2.6, 7.0, 9.0}, Duration: 10}, nil)
	opts := plannedOpts()
	opts.InputPath = "http://127.0.0.1:1234/source/token/stream"
	plan, err := planCopySegments(t.Context(), opts)
	if err != nil || plan == nil {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if !slices.Equal(plan.durations, []float64{2.6, 4.4, 2.0, 1.0}) {
		t.Fatalf("durations = %v, want the keyframe plan bounded by the container", plan.durations)
	}
}

// A session rebuilt from its recipe serves the playlist its player has, even
// if the file's index became available since it started.
func TestResolveCopyPlanFollowsTheRecordedDecision(t *testing.T) {
	opts := plannedOpts()
	opts.OutputDir = t.TempDir()

	stubKeyframeIndex(t, keyframes.Index{}, keyframes.ErrUnverified)
	if plan := resolveCopyPlan(t.Context(), opts); plan != nil {
		t.Fatal("planned while the index is being checked")
	}
	verified := keyframes.Index{Keyframes: []float64{0, 1, 2.6, 7.0, 7.4, 9.0}, VideoEnd: 10}
	stubKeyframeIndex(t, verified, nil)
	if plan := resolveCopyPlan(t.Context(), opts); plan != nil {
		t.Fatal("a rebuilt session switched to a keyframe playlist")
	}

	planned := plannedOpts()
	planned.OutputDir = t.TempDir()
	first := resolveCopyPlan(t.Context(), planned)
	if first == nil {
		t.Fatal("no plan with a verified index")
	}
	// The record stands in for the index, which a cold process may not have
	// verified yet.
	stubKeyframeIndex(t, keyframes.Index{}, keyframes.ErrUnverified)
	again := resolveCopyPlan(t.Context(), planned)
	if again == nil || !slices.Equal(again.durations, first.durations) {
		t.Fatalf("rebuilt plan = %+v, want the recorded %+v", again, first)
	}
}

// A clean shutdown removes the output directory and its plan record. The
// rebuilt session plans again from the verified index, waiting for the check
// a cold process hasn't run yet, and gets the same plan.
func TestResolveCopyPlanReplansAfterTheRecordIsGone(t *testing.T) {
	verified := keyframes.Index{Keyframes: []float64{0, 1, 2.6, 7.0, 7.4, 9.0}, VideoEnd: 10}
	stubKeyframeIndex(t, verified, nil)
	first := plannedOpts()
	first.OutputDir = t.TempDir()
	original := resolveCopyPlan(t.Context(), first)
	if original == nil {
		t.Fatal("no plan with a verified index")
	}

	// A cold process: the cache has no result yet, and the full check gives
	// the same index.
	stubKeyframeIndex(t, keyframes.Index{}, keyframes.ErrUnverified)
	previous := loadVerifiedKeyframeIndex
	verifiedLoads := 0
	loadVerifiedKeyframeIndex = func(context.Context, string) (keyframes.Index, error) { verifiedLoads++; return verified, nil }
	t.Cleanup(func() { loadVerifiedKeyframeIndex = previous })

	rebuilt := plannedOpts()
	rebuilt.OutputDir = t.TempDir()
	rebuilt.Reconstructed = true
	again := resolveCopyPlan(t.Context(), rebuilt)
	if again == nil || !slices.Equal(again.durations, original.durations) || verifiedLoads != 1 {
		t.Fatalf("rebuilt plan = %+v after %d verified loads, want the original %+v", again, verifiedLoads, original)
	}

	// A first start still doesn't wait for the check.
	fresh := plannedOpts()
	fresh.OutputDir = t.TempDir()
	if plan := resolveCopyPlan(t.Context(), fresh); plan != nil || verifiedLoads != 1 {
		t.Fatalf("a first start planned (%v) or waited for the check (%d loads)", plan != nil, verifiedLoads)
	}
}

// A rebuild whose request goes away during the keyframe check records nothing,
// so the next rebuild plans instead of following a fallback.
func TestResolveCopyPlanLeavesNoRecordWhenTheRebuildIsCanceled(t *testing.T) {
	verified := keyframes.Index{Keyframes: []float64{0, 1, 2.6, 7.0, 7.4, 9.0}, VideoEnd: 10}
	stubKeyframeIndex(t, keyframes.Index{}, keyframes.ErrUnverified)
	previous := loadVerifiedKeyframeIndex
	loadVerifiedKeyframeIndex = func(ctx context.Context, _ string) (keyframes.Index, error) {
		if err := ctx.Err(); err != nil {
			return keyframes.Index{}, err
		}
		return verified, nil
	}
	t.Cleanup(func() { loadVerifiedKeyframeIndex = previous })

	rebuilt := plannedOpts()
	rebuilt.OutputDir = t.TempDir()
	rebuilt.Reconstructed = true
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if plan := resolveCopyPlan(gone, rebuilt); plan != nil {
		t.Fatal("planned without the keyframe check")
	}
	if _, err := os.Stat(filepath.Join(rebuilt.OutputDir, copyPlanRecordFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a canceled rebuild left a plan record: %v", err)
	}
	if plan := resolveCopyPlan(t.Context(), rebuilt); plan == nil {
		t.Fatal("the next rebuild didn't plan")
	}
}

func mustResolveCopyPlan(t *testing.T, ctx context.Context, opts TranscodeOpts) *copySegmentPlan {
	t.Helper()
	plan, err := resolveCopyPlan(ctx, opts)
	if err != nil {
		t.Fatalf("resolve plan: %v", err)
	}
	return plan
}

func TestPlannedSegmentRecoveryDecision(t *testing.T) {
	s := &TranscodeSession{opts: plannedOpts(), copyPlan: &copySegmentPlan{durations: []float64{2}}, lastRequestedSegment: 3}
	decide := func(segNum int, progress SegmentProgress) SegmentRecoveryDecision {
		return s.plannedSegmentRecoveryDecision(segNum, SegmentRecoveryDecision{RestartOnTimeout: true, Progress: progress})
	}

	// A segment inside the client's read-ahead window is sequential playback,
	// not a seek: wait for it and record the request so the throttler lets
	// FFmpeg reach it.
	near := decide(20+plannedSegmentPrefetchSegments, SegmentProgress{Running: true, ProducedHead: 20})
	if !near.Wait || near.RestartOnTimeout || near.WaitTimeout != plannedSegmentWait {
		t.Fatalf("segment near the head: %+v, want a %s wait without restart", near, plannedSegmentWait)
	}
	if got := s.LastRequestedSegment(); got != 20+plannedSegmentPrefetchSegments {
		t.Fatalf("last requested segment = %d, want %d", got, 20+plannedSegmentPrefetchSegments)
	}

	// A far segment is a native seek: restart the copy process at the plan's
	// boundary now instead of waiting for it to copy the whole prefix.
	far := decide(20+plannedSegmentPrefetchSegments+1, SegmentProgress{Running: true, ProducedHead: 20})
	if far.Wait || !far.RestartOnTimeout || far.Reason != "planned_segment_seek" {
		t.Fatalf("segment far ahead: %+v, want an immediate planned restart", far)
	}

	for name, progress := range map[string]SegmentProgress{
		"pruned behind the head": {Running: true, ProducedHead: 500},
		"FFmpeg stopped":         {Running: false, ProducedHead: 20},
	} {
		got := decide(10, progress)
		if got.Wait || !got.RestartOnTimeout {
			t.Fatalf("%s: %+v, want a restart", name, got)
		}
	}

	// A segment assembled between the request finding it missing and the
	// decision is served, though the head has passed it.
	dir := t.TempDir()
	plan := &copySegmentPlan{durations: make([]float64, 500), keyframes: make([]float64, 500), firstKey: make([]int, 500)}
	s.copyGroups = newCopyGroupAssembler(dir, plan)
	s.copyGroups.assembled[15] = true
	if err := os.WriteFile(filepath.Join(dir, plannedSegmentName(15)), []byte("segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := decide(15, SegmentProgress{Running: true, StartSegmentNumber: 10, ProducedHead: 20}); !got.Wait {
		t.Fatalf("assembled behind the head: %+v, want a wait", got)
	}
	s.copyGroups = nil

	restarting := decide(10, SegmentProgress{Restarting: true})
	if !restarting.Wait || restarting.RestartOnTimeout {
		t.Fatalf("restarting: %+v, want a wait", restarting)
	}

	// A backward request during a forward plan restart is the viewer's newer
	// position: the plan replacement only copies forward, so waiting for it
	// would leave playback at the forward target and revert the seek.
	backward := s.plannedSegmentRecoveryDecision(10, SegmentRecoveryDecision{
		RestartOnTimeout:     true,
		RestartSuperseded:    true,
		Progress:             SegmentProgress{Restarting: true, ProducedHead: 40, StartSegmentNumber: 40},
		RestartTargetSegment: 40,
	})
	if !backward.SeekTarget || backward.Wait || !backward.RestartOnTimeout || backward.Reason != "planned_segment_seek" {
		t.Fatalf("backward seek during a forward restart: %+v, want an immediate planned restart", backward)
	}

	// The request the plan restart itself produces still waits for it.
	ownTarget := s.plannedSegmentRecoveryDecision(40, SegmentRecoveryDecision{
		RestartOnTimeout:     true,
		RestartSuperseded:    true,
		Progress:             SegmentProgress{Restarting: true, ProducedHead: 40, StartSegmentNumber: 40},
		RestartTargetSegment: 40,
	})
	if ownTarget.SeekTarget || !ownTarget.Wait || ownTarget.RestartOnTimeout {
		t.Fatalf("the restart's own segment: %+v, want a wait", ownTarget)
	}
}

// keyframes 0..9 at 1s apart, segments of 2s: {0,1} {2,3} ... {8,9}.
func evenPlan() *copySegmentPlan {
	keys := []float64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	return &copySegmentPlan{
		durations: []float64{2, 2, 2, 2, 2},
		keyframes: keys,
		firstKey:  []int{0, 2, 4, 6, 8},
	}
	s := &TranscodeSession{opts: plannedOpts(), copyPlan: &copySegmentPlan{durations: durations, origin: 1, seekBias: biases}}
	target, ok, err := s.ResolveSegmentRecoveryTarget(context.Background(), 40)
	if err != nil || !ok {
		t.Fatalf("ResolveSegmentRecoveryTarget = %v, %v", ok, err)
	}
	// Segment 40 starts at origin 1 + 40×2s and keeps its playlist number;
	// the client's complete VOD playlist does not change. The seek request
	// carries the bias that lands the demuxer on that boundary keyframe.
	if target.SeekSeconds != 81.5 || target.StreamOriginSeconds != 81 || target.StartSegmentNumber != 40 || !target.CopySeekAnchorResolved {
		t.Fatalf("target = %+v, want segment 40 at 81s (+0.5s seek bias)", target)
	}

	// A segment outside the plan cannot be placed on the timeline. Reporting
	// it unresolved makes the handler answer 404 instead of restarting FFmpeg
	// at a fabricated position for every retry.
	if _, ok, err := s.ResolveSegmentRecoveryTarget(context.Background(), len(durations)); err != nil || ok {
		t.Fatalf("out-of-plan segment = ok %v, err %v; want unresolved without error", ok, err)
	}
}

// A planned session's segments must match its playlist, from the start and
// after FFmpeg restarts in the middle of the stream.
func TestPlannedCopySessionMatchesFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("real FFmpeg integration test")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	dir := t.TempDir()
	// The first keyframes are closer together than FFmpeg's B-frame shift,
	// so the first group's time is past the second and third keyframes. A
	// second audio track the session doesn't select runs 10s past the video, so
	// the container's duration does too.
	closeKeys := filepath.Join(dir, "close-keyframes.mkv")
	if out, err := exec.CommandContext(ctx, ffmpeg, "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=96x54:rate=25:duration=20",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=20",
		"-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000:duration=30",
		"-map", "0", "-map", "1", "-map", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "1000", "-bf", "2",
		"-sc_threshold", "0", "-force_key_frames", "0,0.04,0.12,2.2,2.6,5.2,7.2,7.6,8.9,12.6,13,15,17.6,18.5",
		"-c:a", "aac", closeKeys).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg can't make the test file (%v): %s", err, out)
	}
	// Open-GOP keyframes, as on Blu-ray remuxes: B-frames after a keyframe
	// in decode order show before it (#4664).
	openGOP := filepath.Join(dir, "open-gop.mkv")
	if out, err := exec.CommandContext(ctx, ffmpeg, "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=96x54:rate=25:duration=20",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=20",
		"-map", "0", "-map", "1",
		"-c:v", "libx264", "-preset", "ultrafast", "-bf", "3", "-forced-idr", "0",
		"-x264-params", "open-gop=1:keyint=1000:scenecut=0:b-pyramid=normal:aud=1",
		"-force_key_frames", "0,0.9,2.2,2.6,5.2,7.2,7.6,8.9,12.6,13,15,17.6,18.5",
		"-c:a", "aac", openGOP).CombinedOutput(); err != nil {
		t.Fatalf("make the open-GOP file: %v: %s", err, out)
	}
	for _, tc := range []struct {
		name, source string
		mpegts       bool
	}{{"fmp4", closeKeys, false}, {"mpegts", openGOP, true}} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlannedCopySession(t, ctx, ffmpeg, tc.source, tc.mpegts)
		})
	}
}

//nolint:funlen,gocyclo // One end-to-end walk through a planned session; its steps share the running FFmpeg's state.
func checkPlannedCopySession(t *testing.T, ctx context.Context, ffmpeg, source string, mpegts bool) {
	dir := t.TempDir()
	if _, err := keyframes.Load(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	opts := TranscodeOpts{
		InputPath:        source,
		OutputDir:        filepath.Join(dir, "out"),
		SessionID:        "planned-integration",
		SourceVideoCodec: "h264",
		TargetCodecVideo: "copy",
		TargetCodecAudio: "copy",
		CopyVideoMPEGTS:  mpegts,
		SegmentDuration:  2,
		TotalDuration:    30,
		KeyframePlaylist: true,
		FFmpegPath:       ffmpeg,
		HWAccel:          HWAccelNone,
	}
	s, err := StartTranscode(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if s.copyPlan == nil {
		t.Fatal("no plan for a Matroska source with Cues")
	}
	manifest, err := s.BuildPlaybackManifest("", "")
	if err != nil {
		t.Fatal(err)
	}
	// The plan is served as complete VOD: every segment boundary is known
	// before FFmpeg produces anything, so the client can seek by requesting
	// the target segment instead of following a growing live edge.
	if !bytes.Contains(manifest, []byte("#EXT-X-PLAYLIST-TYPE:VOD")) ||
		!bytes.Contains(manifest, []byte("#EXT-X-ENDLIST")) {
		t.Fatalf("a planned playlist must be complete VOD for native seeking:\n%s", manifest)
	}
	planned := extinfDurations(t, manifest)
	if len(planned) != len(s.copyPlan.durations) {
		t.Fatalf("playlist lists %d segments, plan has %d", len(planned), len(s.copyPlan.durations))
	}
	if plan.mpegts != mpegts {
		t.Fatalf("plan packages MPEG-TS %v, want %v", plan.mpegts, mpegts)
	}
	segments := len(plan.durations)
	format := plan.groupFormat()
	segmentPath := func(n int) string { return filepath.Join(opts.OutputDir, format.segmentName(n)) }

	// FFmpeg must write exactly the segments the playlist lists, so a client
	// that asks for segment N gets the planned N. from is the plan's first
	// segment after a seek restart.
	checkWritten := func(label string, from int) {
		t.Helper()
		select {
		case <-s.Done():
		case <-ctx.Done():
			t.Fatalf("%s: FFmpeg didn't finish", label)
		}
		// Done closes only after the final groups are assembled.
		for n := from; n < segments; n++ {
			if _, err := os.Stat(segmentPath(n)); err != nil {
				t.Fatalf("%s: segment %d of %d was never assembled", label, n, segments)
			}
		}
	}
	waitAssembled("from the start", 0)
	// An MPEG-TS segment carries its own program tables; fMP4 segments
	// follow the session's init.mp4.
	var init []byte
	if !mpegts {
		if init, err = os.ReadFile(filepath.Join(opts.OutputDir, "init.mp4")); err != nil {
			t.Fatal(err)
		}
	}
	starts := func() []float64 {
		t.Helper()
		reader := format.newReader(opts.OutputDir)
		out := make([]float64, segments)
		for n := range segments {
			data, err := os.ReadFile(segmentPath(n))
			if err != nil {
				t.Fatal(err)
			}
			if out[n], err = reader.start(data); err != nil {
				t.Fatalf("segment %d: %v", n, err)
			}
		}
		return out
	}
	// Within a run, consecutive segments start the planned duration apart.
	checkRun := func(label string, got []float64, from, to int) {
		t.Helper()
		for n := from; n < to-1; n++ {
			if d := got[n+1] - got[n]; math.Abs(d-plan.durations[n]) > 0.002 {
				t.Fatalf("%s: segment %d spans %.3fs, the playlist says %.3fs", label, n, d, plan.durations[n])
			}
		}
	}
	// The playlist ends with the video at 20s, not with the unselected audio
	// track at 30s.
	var total float64
	for _, d := range plan.durations {
		total += d
	}
	if math.Abs(total-20) > 0.041 {
		t.Fatalf("playlist runs %.3fs, want the video's 20s", total)
	}
	stream := filepath.Join(dir, "assembled"+format.ext)
	ffprobe := mediaprobe.FFprobePathFromFFmpeg(ffmpeg)
	// The assembled output's video, measured by ffprobe, runs as long as the
	// playlist says, in all and in its last segment, which the spacing of
	// segment starts doesn't cover.
	checkOutput := func(label string, got []float64) {
		t.Helper()
		joined := slices.Clone(init)
		for n := range segments {
			data, err := os.ReadFile(segmentPath(n))
			if err != nil {
				t.Fatal(err)
			}
			joined = append(joined, data...)
		}
		if mpegts {
			checkTransportContinuity(t, joined)
		}
		if err := os.WriteFile(stream, joined, 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.CommandContext(ctx, ffprobe, "-v", "error",
			"-show_entries", "packet=stream_index,pts_time,dts_time,duration_time", "-of", "csv=p=0", stream).Output()
		if err != nil {
			t.Fatalf("%s: ffprobe: %v", label, err)
		}
		firstPTS, end := math.Inf(1), math.Inf(-1)
		lastDTS := map[string]float64{}
		for line := range strings.FieldsSeq(string(out)) {
			fields := strings.Split(strings.TrimSuffix(line, ","), ",")
			if len(fields) != 4 {
				t.Fatalf("%s: ffprobe packet %q", label, line)
			}
			dts, err := strconv.ParseFloat(fields[2], 64)
			if err != nil {
				t.Fatalf("%s: ffprobe packet %q", label, line)
			}
			// Each stream's decode times rise through every join, the ones
			// between runs included.
			if last, ok := lastDTS[fields[0]]; ok && dts <= last {
				t.Fatalf("%s: stream %s decode time goes from %.4fs to %.4fs", label, fields[0], last, dts)
			}
			lastDTS[fields[0]] = dts
			if fields[0] != "0" {
				continue
			}
			p, err1 := strconv.ParseFloat(fields[1], 64)
			d, err2 := strconv.ParseFloat(fields[3], 64)
			if err1 != nil || err2 != nil {
				t.Fatalf("%s: ffprobe packet %q", label, line)
			}
			firstPTS, end = min(firstPTS, p), max(end, p+d)
		}
		if measured := end - firstPTS; math.Abs(measured-total) > 0.041 {
			t.Fatalf("%s: the video runs %.3fs, the playlist %.3fs", label, measured, total)
		}
		last := segments - 1
		if measured := end - firstPTS - (got[last] - got[0]); math.Abs(measured-plan.durations[last]) > 0.041 {
			t.Fatalf("%s: the last segment runs %.3fs, the playlist says %.3fs", label, measured, plan.durations[last])
		}
	}
	first := starts()
	checkRun("from the start", first, 0, segments)
	checkOutput("from the start", first)

	// A permission change invalidates cached timings, but it must
	// not end playback when a restart still produces the same cuts.
	checkMode := func() {
		t.Helper()
		if runtime.GOOS == "windows" {
			return
		}
		info, err := os.Stat(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(source, info.Mode().Perm()^0o200); err != nil {
			t.Fatal(err)
		}
		rebuild := opts
		rebuild.Reconstructed, rebuild.KeyframePlanned = true, true
		if restored, err := resolveCopyPlan(ctx, rebuild); err != nil || restored == nil || !slices.Equal(restored.durations, plan.durations) {
			t.Errorf("rebuild after changing mode: %v", err)
		}
	}
	checkMode()

	// Drop the second half, as if pruned, and restart mid-stream.
	const restartAt = 5
	for n := restartAt; n < segments; n++ {
		if err := os.Remove(segmentPath(n)); err != nil {
			t.Fatal(err)
		}
		got := extinfDurations(t, written)
		if len(got) != len(planned)-from {
			t.Fatalf("%s: FFmpeg wrote %d segments %v, playlist lists %d from segment %d", label, len(got), got, len(planned)-from, from)
		}
		for i := range got {
			tolerance := 0.002
			if from+i == len(planned)-1 {
				// FFmpeg measures the last segment to a late packet,
				// within a frame of the video's end.
				tolerance = 0.041
			}
			if math.Abs(got[i]-planned[from+i]) > tolerance {
				t.Fatalf("%s: segment %d is %.3fs, playlist says %.3fs", label, from+i, got[i], planned[from+i])
			}
		}
		// Per-segment tolerances could hide drift that adds up.
		var wrote, listed float64
		for i := range got {
			wrote += got[i]
			listed += planned[from+i]
		}
		if math.Abs(wrote-listed) > 0.041 {
			t.Fatalf("%s: FFmpeg wrote %.3fs in all, the playlist lists %.3fs", label, wrote, listed)
		}
	}
	checkWritten("from the start", 0)

	// A seek to segment 9 is a planned boundary: FFmpeg restarts there under
	// segment 9's own number, while the VOD playlist the player holds keeps
	// listing every segment.
	if _, ok, err := s.RestartSegment(ctx, 9); err != nil || !ok {
		t.Fatalf("RestartSegment = %v, %v", ok, err)
	}
	wantSeek, ok := s.copyPlan.segmentStart(9)
	if !ok {
		t.Fatal("plan has no segment 9")
	}
	wantRequest, ok := s.copyPlan.segmentSeekPosition(9)
	if !ok || wantRequest <= wantSeek {
		t.Fatalf("segment 9 seek position = %v, want a request past the boundary %v", wantRequest, wantSeek)
	}
	if o := s.Opts(); math.Abs(o.SeekSeconds-wantRequest) > 1e-9 || o.StartSegmentNumber != 9 || math.Abs(o.StreamOriginSeconds-wantSeek) > 1e-9 {
		t.Fatalf("restart request %.3f from origin %.3f at segment %d, want %.3f from %.3f at segment 9", o.SeekSeconds, o.StreamOriginSeconds, o.StartSegmentNumber, wantRequest, wantSeek)
	}
	if got := s.LastRequestedSegment(); got != 9 {
		t.Fatalf("last requested segment after restart = %d, want 9", got)
	}
	checkWritten("after a seek restart", 9)
}

func extinfDurations(t *testing.T, playlist []byte) []float64 {
	t.Helper()
	var durations []float64
	scanner := bufio.NewScanner(bytes.NewReader(playlist))
	for scanner.Scan() {
		if v, ok := strings.CutPrefix(scanner.Text(), "#EXTINF:"); ok {
			d, err := strconv.ParseFloat(strings.TrimSuffix(v, ","), 64)
			if err != nil {
				t.Fatal(err)
			}
			durations = append(durations, d)
		}
	}
	checkRun("after a restart", again, restartAt, segments)
	checkOutput("after a restart", again)
	// Segments from the two runs line up on one timeline.
	if seam := (again[restartAt] - again[restartAt-1]) - plan.durations[restartAt-1]; math.Abs(seam) > 0.002 {
		t.Fatalf("timeline steps %.3fs where the runs meet", seam)
	}
	// FFmpeg's seek for segment 1 aims at the keyframe before it. Where the
	// keyframes are closer together than the run's shift (close-keyframes),
	// it lands on an earlier one, and the run must still place its groups.
	// Restore the permissions before seeking again. This must compare
	// with the last accepted mode on disk and in the active session.
	checkMode()
	if err := os.Remove(segmentPath(1)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.RestartSegment(ctx, 1); err != nil || !ok {
		t.Fatalf("RestartSegment(1) = %v, %v", ok, err)
	}
	waitAssembled("after an early restart", 1)
	if mpegts {
		checkOutput("after an early restart", again)
	}
	if early := starts(); !slices.Equal(early, again) {
		t.Fatalf("segments after an early restart start at %v, want %v", early, again)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(opts.OutputDir, "gop*")); len(leftovers) != 0 {
		t.Fatalf("groups left after assembly: %v", leftovers)
	}

	// Decode across the restart, including FFmpeg's corrupt packet checks.
	decode := []string{"-v", "error", "-xerror", "-i", stream, "-f", "null", "-"}
	if out, err := exec.CommandContext(ctx, ffmpeg, decode...).CombinedOutput(); err != nil || len(out) > 0 {
		t.Fatalf("assembled stream doesn't decode cleanly (%v): %s", err, out)
	}
	if !mpegts {
		return
	}
	// A player can start at any MPEG-TS segment, which must then carry the
	// parameter sets its first keyframe needs: H.264 open-GOP keyframes get
	// them only from dump_extra. An access unit delimiter, which the
	// open-GOP source carries, must still come first.
	for n := range segments {
		out, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-i", segmentPath(n), "-map", "0:v", "-f", "null", "-").CombinedOutput()
		if err != nil || bytes.Contains(out, []byte("PPS")) || bytes.Contains(out, []byte("SPS")) {
			t.Fatalf("segment %d doesn't decode on its own (%v): %s", n, err, out)
		}
		data, err := os.ReadFile(segmentPath(n))
		if err != nil {
			t.Fatal(err)
		}
		if nals := firstH264NALTypes(t, data); len(nals) < 3 || nals[0] != 9 || nals[1] != 7 || nals[2] != 8 {
			t.Fatalf("segment %d starts with NAL units %v, want AUD, SPS, PPS", n, nals)
		}
	}
}

// firstH264NALTypes returns the NAL unit types that start the first video PES
// of an MPEG-TS segment, from its first packet.
func firstH264NALTypes(t *testing.T, data []byte) []int {
	t.Helper()
	pmts := map[uint16]bool{}
	video := -1
	var payload []byte
	err := mpegtsPackets(data, func(pkt mpegtsPacket) (bool, error) {
		switch {
		case !pkt.pusi:
		case pkt.pid == 0:
			pids, err := mpegtsPATPrograms(pkt.payload)
			for _, pid := range pids {
				pmts[pid] = true
			}
			return false, err
		case pmts[pkt.pid] && video < 0:
			pid, err := mpegtsPMTVideoPID(pkt.payload)
			video = pid
			return false, err
		case int(pkt.pid) == video:
			header, _ := mpegtsPESHeader(pkt.payload)
			payload = pkt.payload[len(header):]
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var types []int
	for i := 0; i+3 < len(payload) && len(types) < 6; i++ {
		if payload[i] == 0 && payload[i+1] == 0 && payload[i+2] == 1 {
			types = append(types, int(payload[i+3]&0x1F))
			i += 3
		}
	}
	return types
}

func indexOfFirstGreater(values []float64, pivot float64) int {
	for i, v := range values {
		if v > pivot+1e-6 {
			return i
		}
	}
	return len(values) - 1
}

// A remount, SMB or FUSE can renumber an unchanged file, and chown or a backup
// touches only its ctime. A seek must survive all of them, and must still
// refuse other bytes under the same size and modification time.
func TestPlannedRestartFollowsTheSourceBytes(t *testing.T) {
	stamp := time.Unix(1770000000, 0)
	path := filepath.Join(t.TempDir(), "movie.mkv")
	replace := func(data string) {
		t.Helper()
		next := path + ".next"
		if err := os.WriteFile(next, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(next, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, path); err != nil {
			t.Fatal(err)
		}
	}
	replace("original")
	if copyTestVersion(t, path).Revision == "" {
		t.Skip("this filesystem has no file revision")
	}
	stubKeyframeIndex(t, keyframes.Index{Keyframes: []float64{0, 2, 4, 6}}, nil)
	loadKeyframeIndex = func(_ context.Context, path string) (keyframes.Index, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return keyframes.Index{}, err
		}
		return keyframes.Index{Keyframes: []float64{0, 2, 4, 6}, VideoEnd: 8, File: copyTestVersion(t, path), Sample: data}, nil
	}
	opts := plannedOpts()
	opts.InputPath = path
	plan := planOrNil(t, opts)
	if plan == nil {
		t.Fatal("no plan")
	}
	before := copyTestVersion(t, path).Revision
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if copyTestVersion(t, path).Revision == before {
		t.Log("the filesystem did not advance ctime")
	}
	if err := plan.checkSource(t.Context(), path); err != nil {
		t.Errorf("ctime alone ended the session: %v", err)
	}
	replace("original")
	if err := plan.checkSource(t.Context(), path); err != nil {
		t.Errorf("a new inode ended the session: %v", err)
	}
	// A mount that reports a wrong ctime for a moment changes it back while
	// the restart is still probing the file.
	probeInputStart = func(context.Context, TranscodeOpts) (float64, error) {
		probeInputStart = func(context.Context, TranscodeOpts) (float64, error) { return 0, nil }
		replace("original")
		return 0, nil
	}
	replace("original")
	if err := plan.checkSource(t.Context(), path); err != nil {
		t.Errorf("a change during the recheck ended the session: %v", err)
	}
	// FFmpeg may have opened the other file, so the original coming back
	// before another read must not hide it.
	readIndex := loadKeyframeIndex
	loadKeyframeIndex = func(context.Context, string) (keyframes.Index, error) {
		loadKeyframeIndex = readIndex
		replace("original")
		return keyframes.Index{}, keyframes.ErrNoIndex
	}
	replace("no index")
	if err := plan.checkSource(t.Context(), path); !errors.Is(err, ErrKeyframePlanChanged) {
		t.Errorf("accepted a file without an index: %v", err)
	}
	replace("replaced")
	if err := plan.checkSource(t.Context(), path); !errors.Is(err, ErrKeyframePlanChanged) {
		t.Errorf("accepted other bytes: %v", err)
	}
}
