package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Silo-Server/silo-server/internal/fspath"
)

const (
	maxConcurrentCopySeekProbes = 4
	// CopySeekProbeTimeout is the per-attempt cap for one copy-video seek-anchor
	// probe. It is exported so the replan retry can decide whether another
	// attempt fits the caller's remaining budget; the probe itself is capped at
	// the smaller of this and the caller's remaining deadline.
	CopySeekProbeTimeout = 15 * time.Second

	// copySeekAnchorCacheTTL bounds how long a resolved anchor is reused. The
	// anchor is a property of the source bytes at a seek position, not of the
	// transport URL used to reach them: a virtual source resolves to the same
	// underlying release for the lifetime of a session's candidate. The probe
	// costs roughly 1.9s of session startup, so a short in-process TTL removes
	// that cost from resume starts, replans, seeks into an already-probed GOP,
	// and concurrent starts without risking a stale anchor.
	copySeekAnchorCacheTTL = 10 * time.Minute
	// copySeekAnchorCacheMax bounds the cache. Entries are tiny and the live
	// working set is the distinct (source, GOP) observations being resumed.
	copySeekAnchorCacheMax = 256
	// copySeekAnchorProbeLatencyScale multiplies the slowest recent cost this
	// source's own anchor probe paid into the next attempt's budget. A probe
	// pays the provider open plus the byte seek plus the frame read, so twice
	// the observed cost covers the same work on a link that is no slower.
	copySeekAnchorProbeLatencyScale = 2
)

type copySeekAnchorCacheKey struct {
	ffmpegPath      string
	inputPath       string
	revision        string
	seekMillis      int64
	segmentDuration int
}

var (
	copySeekProbeGroup singleflight.Group
	copySeekProbeSlots = make(chan struct{}, maxConcurrentCopySeekProbes)
	// copySeekAnchorCallerHook, when non-nil, runs on every caller of
	// ResolveCopySeekAnchorForSource after it has registered with the probe
	// singleflight and before it waits for the shared result. It exists so a
	// test can hold a flight open until concurrent callers have coalesced onto
	// it rather than racing the first probe to completion. Production leaves it
	// nil; the hook never changes coalescing or probe behavior.
	copySeekAnchorCallerHook func()
	// copySeekAnchors is the process-wide resolved-anchor cache. Tests replace
	// it to inject a clock and probe runner.
	copySeekAnchors = &copySeekAnchorCache{
		entries:    make(map[string]copySeekAnchorCacheEntry),
		ttl:        copySeekAnchorCacheTTL,
		maxEntries: copySeekAnchorCacheMax,
		probe:      resolveCopySeekAnchor,
	}
)

type copySeekAnchor struct {
	seconds float64
	segment int
}

// A local file can be replaced without changing its size or mtime. Relays
// identify each granted revision by URL and expose its size and mtime,
// without a local file handle.
func copySeekRevision(ctx context.Context, path string) (string, error) {
	if !fspath.IsRelayed(path) {
		return fspath.CurrentFileRevision(ctx, path)
	}
	info, err := fspath.StatContext(ctx, path)
	if err != nil || info == nil {
		return "", err
	}
	return fmt.Sprintf("relay:%d:%d", info.Size(), info.ModTime().UnixNano()), nil
}

// ResolveCopySeekAnchor returns the keyframe timestamp FFmpeg's input seek will
// actually use for a copy-video restart. FFmpeg cannot discard the pre-roll
// between that keyframe and requestedSeekSeconds while preserving -c:v copy,
// so callers need both timestamps: requestedSeekSeconds remains the -ss input,
// while the returned anchor defines the stream's real timeline origin.
//
// The gap between the requested position and this anchor is a transport
// invariant, not an unresolved bug. Callers start the copy stream at the anchor
// and clients must not seek it away. See
// docs/architecture/playback-protocol-v3.md#copy-video-seek-anchor.
//
// The one-packet framecrc output is intentional. ffprobe read intervals discard
// Matroska pre-roll at an exact keyframe boundary, while FFmpeg stream copy
// emits that preceding packet. Running FFmpeg with the transport's real seek
// and timestamp policy observes the packet the HLS muxer will actually receive
// without decoding or writing media output. start_at_zero matches the transport
// and makes the returned origin relative to the source start, not raw input PTS.
func ResolveCopySeekAnchor(
	ctx context.Context,
	ffmpegPath string,
	inputPath string,
	requestedSeekSeconds float64,
	segmentDuration int,
) (float64, int, error) {
	return ResolveCopySeekAnchorForSource(
		ctx, ffmpegPath, inputPath, inputPath, requestedSeekSeconds, segmentDuration,
	)
}

// ResolveCopySeekAnchorForSource is ResolveCopySeekAnchor with a stable source
// identity for the cache and singleflight key. inputPath is the concrete probe
// target: for a virtual source it is the per-call pinned-IP relay URL.
// sourceIdentity is the provider-neutral URI or on-disk path that names the
// same source across calls, so concurrent resume starts that resolve to
// different relay URLs still share one probe. The anchor is a property of the
// source bytes, and the caller's candidate points at one underlying release for
// the session, so a short-TTL cache is safe.
//
// Anchors are cached by the GOP (resolved keyframe) they start, not by the
// exact requested position: a probe at T records T's keyframe and proves no
// keyframe lies between them, so a nearby seek into the interval the probe
// covered reuses the anchor — including an exact repeat of T, which FFmpeg
// observed to yield that keyframe — instead of spawning another ~1.9s FFmpeg
// probe. Only a request exactly on the anchor keyframe re-probes (Matroska
// pre-roll can emit the preceding packet). Reuse is bounded to that proven
// interval; a seek beyond it re-probes, because a single packet does not
// reveal where the GOP ends. The source identity and segment duration remain
// part of the key, so an anchor is never reused across sources or segment
// durations.
func ResolveCopySeekAnchorForSource(
	ctx context.Context,
	ffmpegPath string,
	sourceIdentity string,
	inputPath string,
	requestedSeekSeconds float64,
	segmentDuration int,
) (float64, int, error) {
	if requestedSeekSeconds <= 0 {
		return 0, 0, nil
	}
	if strings.TrimSpace(inputPath) == "" {
		return 0, 0, fmt.Errorf("resolve copy seek anchor: empty input path")
	}
	if segmentDuration <= 0 {
		segmentDuration = DefaultSegmentDuration
	}

	resolvedFFmpegPath := ResolveFFmpegPath(ffmpegPath)
	var cacheKey copySeekAnchorCacheKey
	revision, _ := copySeekRevision(ctx, inputPath)
	if revision != "" {
		cacheKey = copySeekAnchorCacheKey{
			ffmpegPath:      resolvedFFmpegPath,
			inputPath:       inputPath,
			revision:        revision,
			seekMillis:      int64(math.Round(requestedSeekSeconds * 1000)),
			segmentDuration: segmentDuration,
		}
		copySeekAnchorCacheMu.RLock()
		if cached, ok := copySeekAnchorCache[cacheKey]; ok {
			copySeekAnchorCacheMu.RUnlock()
			return cached.seconds, cached.segment, nil
		}
		copySeekAnchorCacheMu.RUnlock()
	}
	key := strings.Join([]string{
		resolvedFFmpegPath,
		inputPath,
		revision,
		strconv.FormatFloat(requestedSeekSeconds, 'f', 6, 64),
		strconv.Itoa(segmentDuration),
	}, "\x00")
	resultCh := copySeekProbeGroup.DoChan(key, func() (any, error) {
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copySeekProbeTimeout)
		defer cancel()
		select {
		case copySeekProbeSlots <- struct{}{}:
			defer func() { <-copySeekProbeSlots }()
		case <-probeCtx.Done():
			slog.WarnContext(ctx, "copy seek anchor probe skipped: caller budget expired before a probe slot",
				"component", "playback",
				"budget", budget,
			)
			return copySeekAnchor{}, probeCtx.Err()
		}
		anchor, err := rereadCopySource(func() (copySeekAnchor, error) {
			seconds, segment, err := resolveCopySeekAnchor(probeCtx, resolvedFFmpegPath, inputPath, requestedSeekSeconds, segmentDuration)
			anchor := copySeekAnchor{seconds: seconds, segment: segment}
			if err != nil || revision == "" {
				return anchor, err
			}
			// A replacement can finish while FFmpeg opens or reads the input.
			current, err := copySeekRevision(probeCtx, inputPath)
			if err != nil {
				return copySeekAnchor{}, fmt.Errorf("resolve copy seek anchor: recheck source: %w", err)
			}
			if current != cacheKey.revision {
				// Probe again against the revision now on disk and cache under it.
				cacheKey.revision = current
				return copySeekAnchor{}, fmt.Errorf("resolve copy seek anchor: %w during the probe", errCopySourceChanged)
			}
			return anchor, nil
		})
		if err == nil && revision != "" {
			copySeekAnchorCacheMu.Lock()
			if len(copySeekAnchorCache) >= maxCopySeekAnchorCacheEntries {
				clear(copySeekAnchorCache)
			}
			// Probe failures are not cached: a transient upstream timeout must
			// be retried by the next caller rather than pinned for the TTL.
			return copySeekAnchor{}, err
		}
		copySeekAnchorProbeNeeds.record(sourceKey, time.Since(probeStarted))
		anchor := copySeekAnchor{seconds: seconds, segment: segment}
		copySeekAnchors.store(sourceKey, requestedSeekSeconds, anchor)
		// A resolved anchor is the one line that makes a slow link's progress
		// visible: without it every probe in a log is a budget failure and the
		// release never reads as known good.
		slog.InfoContext(ctx, "copy seek anchor resolved",
			"component", "playback",
			"requested_seek_seconds", requestedSeekSeconds,
			"anchor_seconds", seconds,
			"start_segment_number", segment,
			"probe_ms", time.Since(probeStarted).Milliseconds(),
			"budget", budget,
		)
		return anchor, nil
	})

	// DoChan returns as soon as the caller is registered on the flight, for the
	// goroutine that leads the probe and for any that coalesce onto it. Reaching
	// this point therefore means the peer has joined this flight; a test uses the
	// hook to hold the probe open until both callers are here.
	if hook := copySeekAnchorCallerHook; hook != nil {
		hook()
	}

	select {
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	case result := <-resultCh:
		if result.Err != nil {
			return 0, 0, result.Err
		}
		anchor := result.Val.(copySeekAnchor) //nolint:errcheck,forcetypeassert // every DoChan closure under a copy-seek key returns a copySeekAnchor
		return anchor.seconds, anchor.segment, nil
	}
}

// LookupCachedCopySeekAnchor answers a copy-video seek from the shared anchor
// cache without resolving a probe input. It applies exactly the same
// proven-interval rules as ResolveCopySeekAnchorForSource's fast path: it
// returns true only when requestedSeekSeconds lies inside an interval a prior
// probe already covered (anchor < requested <= maxRequested); an exact repeat
// of the probed request reuses, while a request on the anchor keyframe or any
// unproven position still probes.
//
// It exists so a caller that would otherwise resolve a pinned relay URL before
// probing can skip that reopen entirely when the anchor is already proven: a
// cache hit needs no bytes to read. sourceIdentity is the same stable identity
// ResolveCopySeekAnchorForSource keys on; an empty identity cannot be answered
// without probing and returns false, so the caller falls through to a probe. The
// anchor is never resolved across a different source identity or segment
// duration.
func LookupCachedCopySeekAnchor(
	ffmpegPath string,
	sourceIdentity string,
	requestedSeekSeconds float64,
	segmentDuration int,
) (float64, int, bool) {
	if requestedSeekSeconds <= 0 {
		return 0, 0, false
	}
	identity := strings.TrimSpace(sourceIdentity)
	if identity == "" {
		return 0, 0, false
	}
	if segmentDuration <= 0 {
		segmentDuration = DefaultSegmentDuration
	}
	sourceKey := copySeekAnchorSourceKey(ResolveFFmpegPath(ffmpegPath), identity, segmentDuration)
	anchor, ok := copySeekAnchors.lookup(sourceKey, requestedSeekSeconds)
	if !ok {
		return 0, 0, false
	}
	return anchor.seconds, anchor.segment, true
}

// copySeekProbeTimeoutFor derives one probe's timeout from the caller's
// remaining deadline. The probe must not outlive the request by a full probe
// timeout: a resumed session's provider re-list can consume most of the replan
// budget, so a fixed 15s probe that ignored the caller's deadline was killed by
// our own timeout while the caller's budget was already gone. The returned
// budget is the smaller of CopySeekProbeTimeout and the remaining deadline;
// shortened reports that the caller's deadline, not the probe cap, set it. A
// non-positive budget means the caller had no time left and the probe must not
// run. A caller with no deadline keeps the full probe cap.
//
// The adaptive part lives one level up: a measured slow link gets its own probe
// context sized from its observed latency (see copySeekProbeContext), so the
// remaining budget this sees is already the probe's own window rather than the
// resolve leg's leftovers.
func copySeekProbeTimeoutFor(ctx context.Context) (time.Duration, bool) {
	if ctx == nil {
		return CopySeekProbeTimeout, false
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return CopySeekProbeTimeout, false
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 0, true
	}
	if remaining < CopySeekProbeTimeout {
		return remaining, true
	}
	return CopySeekProbeTimeout, false
}

func resolveCopySeekAnchor(
	ctx context.Context,
	ffmpegPath string,
	inputPath string,
	requestedSeekSeconds float64,
	segmentDuration int,
) (float64, int, error) {

	cmd := fspath.CommandContext(ctx, ffmpegPath,
		"-v", "error",
		"-fflags", "+genpts+fastseek",
		// The probe must observe the packet the remux transport will actually
		// copy, so its demuxer caps match the transport's (see
		// buildRemuxArgsWithLeadingPictureDropV3: probesize 5000000,
		// analyzeduration 3000000). A probe-scoped reduction was considered as a
		// #279 latency lever and rejected: a smaller probe can select a
		// different stream or seek point than the muxer, so the returned anchor
		// would no longer be the copied packet's timestamp and copy-seek
		// frame-exactness would be lost.
		"-analyzeduration", "3000000",
		"-probesize", "5000000",
		"-ss", fmt.Sprintf("%.3f", requestedSeekSeconds),
		"-i", inputPath,
		// Match the remux transport's 0:V:0 map. Uppercase V excludes attached
		// pictures, thumbnails, and cover art from the video stream ordinal.
		"-map", "0:V:0",
		"-c:v", "copy",
		"-copyts",
		"-start_at_zero",
		"-avoid_negative_ts", "disabled",
		"-frames:v", "1",
		"-f", "framecrc",
		"-",
	)
	var stdout bytes.Buffer
	stderr := newBoundedTailBuffer(stderrTailMaxBytes)
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		tail := truncateStderr(stderr.String())
		// Classify the full tail, not the truncated message: an upstream 5xx is
		// a transient provider failure a caller should back off and retry, while
		// a decoder/stream error is not. An external SIGKILL/SIGTERM is also
		// transient: the kill says nothing about the release, so the caller's
		// bounded retry covers it once. The probe's own context cancellation
		// stays distinct so it is never retried as a provider verdict.
		cause := classifyCopySeekProbeFailure(ctx, err, stderr.String())
		if tail != "" {
			return 0, 0, fmt.Errorf("resolve copy seek anchor: ffmpeg failed: %w (stderr: %s)", cause, tail)
		}
		return 0, 0, fmt.Errorf("resolve copy seek anchor: ffmpeg failed: %w", cause)
	}

	anchor, ok := firstFramecrcTimestamp(stdout.Bytes())
	if !ok {
		return 0, 0, errors.New("resolve copy seek anchor: ffmpeg returned no video packet timestamp")
	}
	anchor = math.Max(0, anchor)
	return anchor, int(anchor / float64(segmentDuration)), nil
}

// firstFramecrcTimestamp returns the presentation time, in seconds, of the
// first stream-0 packet a framecrc report lists (its decode time when the
// packet has none).
func firstFramecrcTimestamp(report []byte) (float64, bool) {
	timeBaseNumerator, timeBaseDenominator := int64(0), int64(0)
	for line := range bytes.SplitSeq(report, []byte("\n")) {
		trimmed := strings.TrimSpace(string(line))
		if strings.HasPrefix(trimmed, "#tb 0:") {
			parts := strings.Split(strings.TrimSpace(strings.TrimPrefix(trimmed, "#tb 0:")), "/")
			if len(parts) != 2 {
				continue
			}
			timeBaseNumerator, _ = strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
			timeBaseDenominator, _ = strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || timeBaseNumerator <= 0 || timeBaseDenominator <= 0 {
			continue
		}
		fields := strings.Split(trimmed, ",")
		if len(fields) < 3 || strings.TrimSpace(fields[0]) != "0" {
			continue
		}
		timestamp := strings.TrimSpace(fields[2])
		if timestamp == "" || strings.EqualFold(timestamp, "N/A") {
			timestamp = strings.TrimSpace(fields[1])
		}
		timestampTicks, err := strconv.ParseInt(timestamp, 10, 64)
		anchor := float64(timestampTicks) * float64(timeBaseNumerator) / float64(timeBaseDenominator)
		if err != nil || math.IsNaN(anchor) || math.IsInf(anchor, 0) {
			continue
		}
		return anchor, true
	}
	return 0, false
}
