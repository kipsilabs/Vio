package playback

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Silo-Server/silo-server/internal/fspath"
	"github.com/Silo-Server/silo-server/internal/mediaprobe"
	"github.com/Silo-Server/silo-server/internal/playback/keyframes"
)

// copySegmentPlan is a copy-video session's complete segment list, worked out
// from the source's keyframe index before FFmpeg starts (#1466). The session
// serves it as a VOD playlist instead of FFmpeg's growing one, so a player
// never sees a partial playlist: Safari's native HLS can fall back to one and
// stop mid-stream.
//
// FFmpeg's HLS muxer, run from the start of the file, cuts copied video at
// the planned keyframes (keyframes.PlanSegments), so its seg_NNNNN files are
// the planned segments. A seek restart begins at the same planned boundary
// (see ResolveSegmentRecoveryTarget), so it keeps cutting the same segments
// under the same numbers and the VOD playlist the player holds stays valid.
type copySegmentPlan struct {
	durations []float64
	// origin is the source-timeline start of segment 0. A container whose
	// first video keyframe is later than zero begins there; the served VOD
	// playlist's player time zero is this source instant.
	origin float64
	// seekBias is added to a segment's start when FFmpeg is asked to seek
	// there. FFmpeg's Matroska demuxer resolves a request less than roughly
	// 130 ms into a cluster to the previous cluster, so seeking exactly at a
	// keyframe can leave the replacement generation cutting segments from an
	// earlier keyframe. Requesting a position a little past the boundary keeps
	// the request inside the boundary keyframe's interval; see copySeekBias.
	seekBias []float64
}

// copySeekBiasSeconds is the largest offset added to a planned boundary when
// asking FFmpeg to seek to it. The offset is clamped to half the gap to the
// next keyframe so the request can never cross into the next interval.
const copySeekBiasSeconds = 0.5

// copySeekBias returns the offset to add to the seek request for a segment
// starting at start. A keyframe immediately after the boundary leaves little
// room, so the request moves to the midpoint between the two; the demuxer
// resolves it to the boundary whenever the request lands inside its interval.
// copySeekBiases only calls this with a keyframe after start (or +Inf for the
// final boundary), so the gap is always positive.
func copySeekBias(nextKeyframe, start float64) float64 {
	gap := nextKeyframe - start
	return min(copySeekBiasSeconds, gap/2)
}

// CopyVODPlan is the seekable extent of a planned copy stream. The plan lists
// the whole media as a VOD playlist, so a client may seek anywhere inside
// [Origin, Origin+Duration] and request that segment directly.
type CopyVODPlan struct {
	Origin   float64
	Duration float64
	Segments int
}

// totalDuration is the planned playlist length in source seconds.
func (p *copySegmentPlan) totalDuration() float64 {
	if p == nil {
		return 0
	}
	var total float64
	for _, duration := range p.durations {
		total += duration
	}
	return total
}

// segmentStart returns the source-timeline start of segment segNum.
func (p *copySegmentPlan) segmentStart(segNum int) (float64, bool) {
	if p == nil || segNum < 0 || segNum >= len(p.durations) {
		return 0, false
	}
	start := p.origin
	for i := 0; i < segNum; i++ {
		start += p.durations[i]
	}
	return start, true
}

// seekTarget maps a requested source position to the planned segment that
// contains it. A position before the first segment starts segment 0; one at or
// after the end keeps the last segment so a player seeking to the very end
// still gets bytes.
func (p *copySegmentPlan) seekTarget(position float64) (float64, int, bool) {
	if p == nil || len(p.durations) == 0 {
		return 0, 0, false
	}
	if position <= p.origin {
		return p.origin, 0, true
	}
	start := p.origin
	for i, duration := range p.durations {
		next := start + duration
		if position < next || i == len(p.durations)-1 {
			return start, i, true
		}
		start = next
	}
	return start, len(p.durations) - 1, true
}

// segmentSeekPosition returns the position to pass FFmpeg's -ss to begin
// producing segment segNum. It is the segment's planned start plus its seek
// bias, so the demuxer lands on the boundary keyframe rather than an earlier
// cluster (see copySeekBias). Segment 0 needs no seek: FFmpeg's first keyframe
// is the plan's origin.
func (p *copySegmentPlan) segmentSeekPosition(segNum int) (float64, bool) {
	start, ok := p.segmentStart(segNum)
	if !ok {
		return 0, false
	}
	if segNum == 0 || start <= 0 {
		return 0, true
	}
	if segNum < len(p.seekBias) {
		start += p.seekBias[segNum]
	}
	return start, true
}

// loadKeyframeIndex reads a source's keyframe index, and
// loadVerifiedKeyframeIndex waits for its full check, stopping when ctx is
// done; tests replace both. loadHTTPKeyframeIndex reads a remote relay's
// Matroska index over HTTP Range without downloading the media; its quick
// check leaves VideoEnd unknown, so the planner falls back to the container
// duration for the final segment.
var (
	loadKeyframeIndex         = keyframes.Load
	loadVerifiedKeyframeIndex = keyframes.LoadVerified
	loadHTTPKeyframeIndex     = keyframes.ReadHTTP
)

// httpKeyframeTimeout bounds one remote index read. A relay that cannot
// answer the small metadata ranges inside this budget falls back to FFmpeg's
// growing playlist rather than delaying playback indefinitely.
const httpKeyframeTimeout = 20 * time.Second

var httpKeyframeClient = &http.Client{Timeout: httpKeyframeTimeout}

func isHTTPSource(path string) bool {
	lower := strings.ToLower(strings.TrimSpace(path))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// loadCopyKeyframeIndex reads the index the plan is built from. A remote
// source is read through its range-capable relay; local sources keep the
// on-disk reader, and a rebuild waits for the full check so it reproduces the
// playlist the player already holds.
func loadCopyKeyframeIndex(ctx context.Context, opts TranscodeOpts) (keyframes.Index, error) {
	if isHTTPSource(opts.InputPath) {
		readCtx, cancel := context.WithTimeout(ctx, httpKeyframeTimeout)
		defer cancel()
		return loadHTTPKeyframeIndex(readCtx, httpKeyframeClient, opts.InputPath)
	}
	if opts.Reconstructed {
		return loadVerifiedKeyframeIndex(ctx, opts.InputPath)
	}
	return loadKeyframeIndex(opts.InputPath)
}

// planCopySegments returns the segment plan for a session, or nil when the
// session keeps FFmpeg's real playlist: the setting is off, the video isn't
// copied, or the source has no usable keyframe index. A non-nil error means
// the index read failed transiently and the decision must not be recorded, so
// a later playback can retry.
func planCopySegments(ctx context.Context, opts TranscodeOpts) (*copySegmentPlan, error) {
	if !opts.KeyframePlaylist ||
		!strings.EqualFold(opts.TargetCodecVideo, "copy") ||
		!CanGenerateSyntheticManifest(opts.TotalDuration, opts.SegmentDuration) {
		return nil, nil
	}
	return planFromKeyframeIndex(ctx, opts)
}

const (
	// plannedCopyWait is how long a start waits to learn whether its source
	// can be planned. An index usually reads in well under a second.
	plannedCopyWait = 5 * time.Second
	// maxPlannedCopyReads bounds the reads a stalled mount can hold, since a
	// blocked file system call outlives its context.
	maxPlannedCopyReads = 8
)

var (
	plannedCopyReads singleflight.Group
	plannedCopySlots = make(chan struct{}, maxPlannedCopyReads)
)

// PlannedCopySeconds is how long the planned playlist of a copy with opts
// would run, or 0 when it would serve none. An index that cannot be read, or
// not soon enough, counts as none.
func PlannedCopySeconds(ctx context.Context, opts TranscodeOpts) float64 {
	return plannedCopySeconds(ctx, opts, plannedCopyWait, planCopySegments)
}

func plannedCopySeconds(ctx context.Context, opts TranscodeOpts, wait time.Duration, plan func(context.Context, TranscodeOpts) (*copySegmentPlan, error)) float64 {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	key := fmt.Sprintf("%s\x00%s\x00%t\x00%g", opts.InputPath, opts.SourceVideoCodec, opts.CopyVideoMPEGTS, opts.TotalDuration)
	answer := plannedCopyReads.DoChan(key, func() (any, error) {
		select {
		case plannedCopySlots <- struct{}{}:
			defer func() { <-plannedCopySlots }()
		default:
			return 0.0, nil
		}
		// Shared by every start waiting on this source, so one leaving does
		// not end the read for the others.
		readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), wait)
		defer cancelRead()
		planned, err := plan(readCtx, opts)
		if err != nil || planned == nil {
			return 0.0, nil
		}
		return planned.seconds(), nil
	})
	select {
	case result := <-answer:
		seconds, _ := result.Val.(float64)
		return seconds
	case <-ctx.Done():
		return 0
	}
}

// copyContainerPlannable reports whether a copy's packaging can be assembled
// from keyframe groups: fMP4, or MPEG-TS carrying H.264 or HEVC. An MPEG-2
// copy, which is always MPEG-TS, keeps FFmpeg's playlist. Which copies ask for
// a plan at all is the caller's choice (KeyframePlaylist).
func copyContainerPlannable(opts TranscodeOpts) bool {
	if copyVideoUsesFMP4(opts) {
		return true
	}
	switch normalizeCodecV3(opts.SourceVideoCodec) {
	case transcodeCodecH264, transcodeCodecHEVC:
		return true
	}
	return false
}

// resumesAtAnchor reports a session that starts past the beginning at a
// resolved copy seek anchor: a resume the planner can start at its origin.
func resumesAtAnchor(opts TranscodeOpts) bool {
	return opts.CopySeekAnchorResolved && opts.StreamOriginSeconds > 0
}

// resumeKeyframeTolerance is how far a resume's resolved origin may sit
// after the keyframe its plan starts at. The resolver reports the first
// packet FFmpeg emits, which can trail the keyframe's container time by the
// source's B-frame delay, never lead it.
const resumeKeyframeTolerance = 0.1

// resumeKeyframe returns the keyframe a resume's plan starts at: the one at
// or before its origin, on the source's timeline less the start
// -start_at_zero subtracts, within resumeKeyframeTolerance. A later keyframe
// closer to the origin is never it, since the origin can't lead its keyframe.
// When two keyframes fit, keyframes closer together than the B-frame delay,
// the origin doesn't say which one the stream starts at, so there is none.
func resumeKeyframe(keys []float64, origin, inputStart float64) (int, bool) {
	at := origin + inputStart
	i := sort.SearchFloat64s(keys, at+groupTimeTolerance) - 1
	if i < 0 || at-keys[i] > resumeKeyframeTolerance {
		return 0, false
	}
	if i > 0 && at-keys[i-1] <= resumeKeyframeTolerance {
		return 0, false
	}
	return i, true
}

// planFromKeyframeIndex plans a session's segments from its source's keyframe
// index. A failed read or probe leaves the decision open for the next try.
func planFromKeyframeIndex(ctx context.Context, opts TranscodeOpts) (*copySegmentPlan, error) {
	idx, err := loadKeyframeIndex(ctx, opts.InputPath)
	if err != nil {
		if errors.Is(err, keyframes.ErrTransient) {
			return nil, err
		}
		if !errors.Is(err, keyframes.ErrNoIndex) {
			log.Printf("playback: read keyframe index for %s: %v; using FFmpeg's playlist", opts.SessionID, err)
		}
		return nil, nil
	}
	segmentSeconds := float64(opts.SegmentDuration)
	if segmentSeconds <= 0 {
		segmentSeconds = defaultSegmentDuration
	}
	starts := keyframes.PlanSegments(idx.Keyframes, segmentSeconds)
	if len(starts) == 0 || len(starts) > maxSyntheticManifestSegments {
		return nil, nil
	}
	// FFmpeg's last segment ends with the copied video, even when an audio
	// or subtitle track runs on: the container's duration can be longer. A
	// remote quick read cannot see the video's end, so it uses the container
	// duration; the final playlist entry may then cover a trailing audio
	// tail that FFmpeg's last fragment does not.
	end := idx.VideoEnd
	if end <= idx.Keyframes[len(idx.Keyframes)-1] {
		end = idx.Duration
	}
	if end <= starts[len(starts)-1] {
		return nil, nil
	}
	return &copySegmentPlan{
		durations: keyframes.SegmentDurations(starts, end),
		origin:    starts[0],
		seekBias:  copySeekBiases(idx.Keyframes, starts),
	}, nil
}

// copySeekBiases returns each planned segment's seek bias: half the gap from
// the segment start to the next source keyframe, capped at copySeekBiasSeconds.
// A boundary with no later keyframe gets the full bias.
func copySeekBiases(sourceKeyframes, starts []float64) []float64 {
	biases := make([]float64, len(starts))
	next := 0
	for i, start := range starts {
		for next < len(sourceKeyframes) && sourceKeyframes[next] <= start+1e-6 {
			next++
		}
		nextKeyframe := math.Inf(1)
		if next < len(sourceKeyframes) {
			nextKeyframe = sourceKeyframes[next]
		}
		biases[i] = copySeekBias(nextKeyframe, start)
	}
	return biases
}

// copyPlanRecordFile keeps a session's planning decision in its output
// directory, which a session rebuilt from its recipe reuses.
const copyPlanRecordFile = "keyframe-plan.json"

type copyPlanRecord struct {
	Planned   bool      `json:"planned"`
	Durations []float64 `json:"durations,omitempty"`
	Origin    float64   `json:"origin,omitempty"`
	SeekBias  []float64 `json:"seek_bias,omitempty"`
}

// resolveCopyPlan returns the plan a session serves. The first start decides
// and records the decision; a rebuilt session follows the record, so it
// serves the playlist its player already has. Deciding afresh could differ:
// a file's index that was still being checked may be verified by then.
//
// The record lives in the output directory, which a clean shutdown removes.
// A rebuilt session without one plans again from the verified index (see
// planCopySegments), which gives the same plan as the first start. If that
// start had fallen back to FFmpeg's playlist, the rebuilt session now plans:
// the complete playlist is the same whether FFmpeg started at its first
// segment or at the seek target, because every segment is cut on the same
// planned keyframe boundary.
func resolveCopyPlan(ctx context.Context, opts TranscodeOpts) *copySegmentPlan {
	if !opts.KeyframePlaylist || opts.OutputDir == "" {
		plan, _ := planCopySegments(ctx, opts)
		return plan
	}
	path := filepath.Join(opts.OutputDir, copyPlanRecordFile)
	//nolint:nestif // upstream resolveCopyPlan in copy_keyframe_plan.go exceeds Vio's nestif complexity-4 limit; refactor tracked separately
	if data, err := os.ReadFile(path); err == nil { //nolint:gosec // Path is the transcode output directory's own plan record.
		var rec copyPlanRecord
		if err := json.Unmarshal(data, &rec); err == nil {
			if !rec.Planned {
				return nil
			}
			if plan := rec.plan(); plan != nil {
				return plan
			}
		}
		log.Printf("playback: session %s has an unreadable keyframe plan record; using FFmpeg's playlist", opts.SessionID)
		return nil
	}

	// Record the decision whatever the start's fate: StartTranscode launches
	// FFmpeg even if its caller has gone, and that session serves this
	// playlist.
	plan, planErr := planCopySegments(ctx, opts)
	if planErr != nil {
		// A transient range read is not a verdict about the source. Leave no
		// record so the next playback retries instead of permanently falling
		// back to FFmpeg's growing playlist.
		log.Printf("playback: read keyframe index for %s: %v; retrying on the next playback", opts.SessionID, planErr)
		return nil
	}
	if plan == nil && opts.Reconstructed && ctx.Err() != nil {
		// The rebuild's request went away during the keyframe check. Its
		// outcome says nothing about the file, so don't record it:
		// StartTranscode abandons this rebuild, and the next one plans.
		return nil
	}
	rec := copyPlanRecord{Planned: plan != nil}
	if plan != nil {
		rec.Durations = plan.durations
		rec.Origin = plan.origin
		rec.SeekBias = plan.seekBias
	}
	data, err := json.Marshal(rec)
	if err == nil {
		tmp := path + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, path)
		}
	}
	if err != nil {
		// Without a record a rebuilt session can't promise the same
		// playlist, so don't serve a planned one.
		log.Printf("playback: record keyframe plan for %s: %v; using FFmpeg's playlist", opts.SessionID, err)
		return nil
	}
	return plan
}

// plan rebuilds a recorded plan, or nil if the record is inconsistent.
func (r copyPlanRecord) plan() *copySegmentPlan {
	if len(r.Durations) == 0 {
		return nil
	}
	for _, d := range r.Durations {
		if !(d > 0) || math.IsInf(d, 0) {
			return nil
		}
	}
	// A record written before seek biases existed has none; the boundary
	// itself still works, with the demuxer's own cluster rounding.
	biases := r.SeekBias
	if len(biases) != len(r.Durations) {
		biases = nil
	}
	return &copySegmentPlan{durations: r.Durations, origin: r.Origin, seekBias: biases}
}

// plannedSegmentWait is how long a request for the next segment FFmpeg has
// not produced yet waits. Sequential playback asks for these constantly; a
// copy stream produces them far faster than real time, so a short wait avoids
// killing a healthy copy for a fragment that is about to appear.
const plannedSegmentWait = 12 * time.Second

// plannedSegmentPrefetchSegments is how far past the produced head a request
// is still read-ahead rather than a seek. Players buffer several segments while
// playing in order; a request beyond that window names a position FFmpeg would
// have to copy the whole prefix to reach, so the session restarts at it instead
// of waiting.
const plannedSegmentPrefetchSegments = 4

// plannedSegmentRecoveryDecision handles a missing segment in a planned
// session. A segment just past the produced head is waited for and recorded
// as the player's position so the throttler runs FFmpeg on to it. Anything
// further away, or behind the produced window, is a real seek: FFmpeg is
// restarted in place at the plan's segment boundary, and the complete VOD
// playlist the client already holds stays valid. The transport is not rebuilt.
func (s *TranscodeSession) plannedSegmentRecoveryDecision(segNum int, decision SegmentRecoveryDecision) SegmentRecoveryDecision {
	progress := decision.Progress
	switch {
	case progress.Restarting:
		// A request outside the restart in flight's own production that arrived
		// after it is a newer seek the restart will not satisfy. It joins that
		// restart's coalescing instead of waiting out the head budget and
		// leaving the generation at the older target. A plan-level restart has
		// no originating request, so its own target is the reference.
		forwardSeek := segNum > progress.ProducedHead+plannedSegmentPrefetchSegments
		// The plan's replacement only copies forward from its start, so a
		// request behind it is a backward seek, not media the restart produces.
		behindRestart := decision.RestartTargetSegment > 0 && segNum < decision.RestartTargetSegment
		newerThanRestart := decision.RestartSuperseded ||
			(decision.RestartPlanLevel &&
				(behindRestart || segNum > decision.RestartTargetSegment+plannedSegmentPrefetchSegments))
		if newerThanRestart && (forwardSeek || behindRestart) {
			decision.BeyondWaitReach = forwardSeek
			decision.SeekTarget = true
			decision.Wait = false
			decision.RestartOnTimeout = true
			decision.Reason = "planned_segment_seek"
			break
		}
		decision.SeekTarget = false
		decision.Wait = true
		decision.WaitTimeout = activeSegmentWait
		decision.RestartOnTimeout = false
		decision.Reason = segmentReasonRestarting
	case progress.Running && segNum > progress.ProducedHead &&
		segNum <= progress.ProducedHead+plannedSegmentPrefetchSegments:
		s.notePlannedSegmentRequest(segNum)
		decision.Wait = true
		decision.WaitTimeout = plannedSegmentWait
		decision.RestartOnTimeout = false
		decision.Reason = "planned_segment_ahead"
	default:
		// A far forward target, a pruned segment behind the player, or a
		// stopped producer: restart at the plan's exact segment start. Either
		// direction names a viewer target, so it supersedes an older wait.
		decision.BeyondWaitReach = segNum > progress.ProducedHead
		decision.SeekTarget = true
		decision.Wait = false
		decision.RestartOnTimeout = true
		decision.Reason = "planned_segment_seek"
	}
	return decision
}

// plannedRunCoversSince reports whether a planned session's FFmpeg was
// replaced after seenGeneration and the current one makes a restart for
// segNum unneeded: the segment is assembled, or the run is about to write it,
// as plannedSegmentRecoveryDecision waits for.
func (s *TranscodeSession) plannedRunCoversSince(segNum int, seenGeneration time.Time) bool {
	if s.copyPlan == nil || s.copyGroups == nil {
		return false
	}
	progress := s.plannedSegmentProgress()
	if progress.GenerationStartedAt.Equal(seenGeneration) {
		return false
	}
	if s.copyGroups.segmentOnDisk(segNum) {
		return true
	}
	// A missing segment at or behind the head was pruned after the run
	// passed it, and the run won't write it again.
	return progress.Running && segNum > progress.ProducedHead && segNum >= progress.StartSegmentNumber &&
		segNum <= progress.ProducedHead+plannedWaitSegments
}

// plannedSegmentRestartable reports whether segNum is a segment of a
// keyframe-planned copy's plan that some generation may still produce: its
// video request restarts FFmpeg there even after FFmpeg exited
// (plannedSegmentRecoveryDecision), unless the session is closing.
func (s *TranscodeSession) plannedSegmentRestartable(segNum int) bool {
	if s.copyPlan == nil || segNum < 0 || segNum >= len(s.copyPlan.durations) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closing
}

// retentionFloor is the first segment the pruner keeps when the player has
// downloaded through downloadedThrough: enough planned media behind that
// segment, not counting it, to cover retentionSeconds. It counts as
// copyManifestDurationIndex.retentionFloor does for FFmpeg's playlist.
func (p *copySegmentPlan) retentionFloor(downloadedThrough, retentionSeconds int) int {
	floor := min(downloadedThrough, len(p.durations)-1)
	covered := 0.0
	for floor > 0 {
		floor--
		covered += p.durations[floor]
		if covered >= float64(retentionSeconds) {
			break
		}
	}
	return max(floor, 0)
}

// plannedSegmentProgress reports a planned session's progress from its
// assembled segments: the current run's start segment and the highest
// segment assembled contiguously from it.
func (s *TranscodeSession) plannedSegmentProgress() SegmentProgress {
	s.mu.Lock()
	progress := SegmentProgress{
		Running:              s.running,
		Restarting:           s.restarting != nil,
		SegmentDuration:      s.opts.SegmentDuration,
		LastRequestedSegment: s.lastRequestedSegment,
		LastCompletedSegment: s.lastCompletedSegment,
		Failed:               !s.running && s.waitErr != nil,
		GenerationStartedAt:  s.generationStartedAt,
		HasManifest:          true,
	}
	s.mu.Unlock()
	if progress.SegmentDuration <= 0 {
		progress.SegmentDuration = defaultSegmentDuration
	}
	progress.StartSegmentNumber, progress.ProducedHead, _, progress.LastProducedAt = s.copyGroups.progress()
	// The throttler reads output older than the current FFmpeg as left over
	// from an earlier one. The current run's last group is its output.
	progress.ManifestModTime = progress.LastProducedAt
	return progress
}

// plannedManifestWhenReady returns the planned playlist once the current
// run has assembled its first segments, the readiness FFmpeg's own playlist
// gives other sessions, with the same errors while it isn't.
func (s *TranscodeSession) plannedManifestWhenReady() ([]byte, error) {
	s.mu.Lock()
	opts, running, restarting, waitErr := s.opts, s.running, s.restarting != nil, s.waitErr
	stderr := ""
	if s.stderr != nil {
		stderr = truncateStderr(s.stderr.String())
	}
	s.mu.Unlock()

	// A playable prefix cannot vouch for a plan the assembler has since
	// rejected. Wait for the monitor to report the failure.
	start, head, _, _ := s.copyGroups.progress()
	if !s.copyGroups.refused() && head >= min(start+startupSegmentRequirement(opts)-1, len(s.copyPlan.durations)-1) &&
		s.copyGroups.firstSegmentReady() == nil && s.copyGroups.segmentFileReady(start) {
		return s.copyPlan.manifest(opts, "", "")
	}
	if !running && !restarting && waitErr != nil {
		if stderr != "" {
			return nil, fmt.Errorf("%w: %w (stderr: %s)", ErrTranscodeFailed, waitErr, stderr)
		}
		return nil, fmt.Errorf("%w: %w", ErrTranscodeFailed, waitErr)
	}
	return nil, ErrManifestNotReady
}

// audioRecipeKey identifies the audio bytes a run emits. Segments assembled
// from another audio recipe can't be served with this one.
func audioRecipeKey(opts TranscodeOpts) string {
	return fmt.Sprintf("%d/%d/%s/%d/%d", opts.AudioTrackIndex, opts.SourceAudioChannels,
		strings.ToLower(opts.TargetCodecAudio), opts.TargetAudioChannels, opts.TargetAudioBitrateKbps)
}

// KeyframePlanTimeline returns a planned session's timeline once a run has
// set it (TranscodeOpts.KeyframePlanTimeline), or nil.
func (s *TranscodeSession) KeyframePlanTimeline() *float64 {
	if s.copyGroups == nil {
		return nil
	}
	timeline, ok := s.copyGroups.timelineOffset()
	if !ok {
		return nil
	}
	return &timeline
}

// KeyframePlanSeconds returns how long a planned session's playlist runs, or
// 0 when it keeps FFmpeg's.
func (s *TranscodeSession) KeyframePlanSeconds() float64 {
	if s.copyPlan == nil {
		return 0
	}
	return s.copyPlan.seconds()
}

// seconds is how long the plan's playlist runs.
func (p *copySegmentPlan) seconds() float64 {
	var total float64
	for _, d := range p.durations {
		total += d
	}
	return total
}

// notePlannedSegmentRequest records a request for planned segment segNum,
// which FFmpeg hasn't reached, as the player's position, so the throttler
// lets FFmpeg run on to it rather than hold the request until it times out.
func (s *TranscodeSession) notePlannedSegmentRequest(segNum int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if segNum > s.lastRequestedSegment {
		s.lastRequestedSegment = segNum
	}
}

// manifest returns the plan as a complete VOD playlist for the session's
// segment files, in the same shape as GenerateFullManifest.
func (p *copySegmentPlan) manifest(opts TranscodeOpts, segPrefix, rawQuery string) []byte {
	queryDefinition, suffix, queryVersion := syntheticManifestQuery(len(p.durations), rawQuery)
	segExt := hlsSegmentExtension(opts)
	fmp4 := videoUsesFMP4(opts)
	hlsVersion := 3
	if fmp4 {
		hlsVersion = 7
	}
	hlsVersion = max(hlsVersion, queryVersion)

	// EXT-X-TARGETDURATION must cover every segment's rounded duration. A
	// keyframe gap longer than the segment length makes a longer segment.
	target := 1
	for _, d := range p.durations {
		target = max(target, int(math.Round(d)))
	}

	var buf bytes.Buffer
	buf.WriteString("#EXTM3U\n")
	fmt.Fprintf(&buf, "#EXT-X-VERSION:%d\n", hlsVersion)
	buf.WriteString(queryDefinition)
	fmt.Fprintf(&buf, "#EXT-X-TARGETDURATION:%d\n", target)
	buf.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n")
	buf.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")
	if fmp4 {
		fmt.Fprintf(&buf, "#EXT-X-MAP:URI=\"%sinit.mp4%s\"\n", segPrefix, suffix)
	}
	for i, d := range p.durations {
		fmt.Fprintf(&buf, "#EXTINF:%.6f,\n", d)
		fmt.Fprintf(&buf, "%sseg_%05d%s%s\n", segPrefix, i, segExt, suffix)
	}
	buf.WriteString("#EXT-X-ENDLIST\n")
	return buf.Bytes()
}
