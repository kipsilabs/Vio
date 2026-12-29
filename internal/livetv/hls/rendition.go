package hls

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Silo-Server/silo-server/internal/fspath"
	"github.com/Silo-Server/silo-server/internal/livetv"
	"github.com/Silo-Server/silo-server/internal/livetv/internal/mpegts"
	"github.com/Silo-Server/silo-server/internal/procgroup"
)

// checkedEpochPath is an epoch's directory path, refused unless it is the
// directory the scratch made, which the epoch holds as an os.Root.
func checkedEpochPath(ep *epochState) (string, []*os.File, error) {
	byPath, err := os.Lstat(ep.dir)
	if err != nil {
		return "", nil, err
	}
	held, err := ep.root.Stat(".")
	if err != nil {
		return "", nil, err
	}
	if !byPath.IsDir() || !os.SameFile(byPath, held) {
		return "", nil, fmt.Errorf("%s is no longer the directory the scratch made", ep.dir)
	}
	return ep.dir, nil, nil
}

// errStopRequested is the cause a Stop cancels with; the rendition then
// ends with no error.
var errStopRequested = errors.New("rendition stopped")

// A copy is cut at the stream's own keyframes, so its epoch's target
// duration is learned when its first segment is done, before any playlist
// of the epoch is served (learnCopyTarget). A later segment longer than the
// target ends the epoch, and the next epoch's target makes room for it.
//
// copyTargetMax is the longest segment validated for live playback.
// Longer segments need testing across clients before this limit changes.
// A copy that needs more once (a splice) gets a new epoch at the cap.
// One that needs more again within overCapSpan is
// planned again as a transcode, which cuts every two seconds.
const copyTargetMax = 6

const overCapSpan = 10 * time.Minute

// errKeyframesTooFar is a copy whose keyframes are too far apart to be cut
// into segments players follow live.
var errKeyframesTooFar = errors.New("keyframes too far apart to copy live")

// keyframeJitter is how far apart the gaps between a stream's keyframes may
// be and still count as even: a few frames.
const keyframeJitter = 0.15

// recentKeyframeGaps is how many of the latest gaps between keyframes a
// rendition remembers: a minute or two of a broadcast, so one wide gap long
// ago (a slate, a burst of loss) does not hold every later epoch's target up.
const recentKeyframeGaps = 32

// keyframeGaps are the latest gaps between a copied stream's keyframes, in
// seconds, over the rendition's epochs.
type keyframeGaps struct {
	gaps []float64 // oldest first, at most recentKeyframeGaps
}

func (k *keyframeGaps) add(gaps []float64) {
	k.gaps = append(k.gaps, gaps...)
	if over := len(k.gaps) - recentKeyframeGaps; over > 0 {
		k.gaps = slices.Delete(k.gaps, 0, over)
	}
}

// widest is the widest recent gap, 0 for none.
func (k *keyframeGaps) widest() float64 {
	if len(k.gaps) == 0 {
		return 0
	}
	return slices.Max(k.gaps)
}

func (k *keyframeGaps) uneven() bool {
	return len(k.gaps) > 1 && slices.Max(k.gaps)-slices.Min(k.gaps) > keyframeJitter
}

// room is a target duration no copy segment outgrows while no gap is wider
// than the widest recent one: a segment is that gap when no gap is shorter
// than copyCut, and otherwise shorter than copyCut plus it.
func (k *keyframeGaps) room() int {
	if len(k.gaps) == 0 {
		return copyCut
	}
	widest := slices.Max(k.gaps)
	if slices.Min(k.gaps) < copyCut-keyframeJitter {
		widest += copyCut
	}
	return int(math.Ceil(widest - 0.05))
}

// clone is a copy the caller may keep.
func (k *keyframeGaps) clone() keyframeGaps { return keyframeGaps{gaps: slices.Clone(k.gaps)} }

// learnCopyTarget is a copy epoch's target duration once its first segment, of
// first seconds, is done. With evenly spaced keyframes every segment is at
// most as long as the first (copyCut): then the first sets the target, as
// close to live as the segments allow. Uneven keyframes seen by then make
// room for the widest gap, which a later segment can otherwise outgrow and
// so end the epoch: one longer gap after the first segment still does.
func learnCopyTarget(first float64, keys keyframeGaps) int {
	target := max(copyCut, int(math.Ceil(min(first, copyTargetMax+1)-0.05)))
	if keys.uneven() {
		target = max(target, keys.room())
	}
	// A segment past the cap then ends the epoch (overCap).
	return min(target, copyTargetMax)
}

// leavingSegment is a segment out of the playlist and still on disk, until
// at.
type leavingSegment struct {
	segment
	at time.Time
}

// runDir is the directory of one run of FFmpeg. It goes once the run is over
// and nothing it wrote is served any more, which may be long after.
type runDir struct {
	number int64 // the directory's, one a run
	dir    string
	root   *os.Root
	// held counts its segments in a playlist or on their way out of one.
	held int
	over bool
	// dated is the wall clock at the run's first media (settleDates).
	dated time.Time
}

// epochState is one epoch, the address and the timeline a player follows,
// and the run that writes it now. An epoch begins with one run and goes on
// with the next when that one's segments fit it (goesOn), each run after a
// discontinuity in the same playlist.
type epochState struct {
	// n is the epoch's number, given once the run has a segment.
	n int64
	*runDir
	segs   []segment
	going  []leavingSegment // out of the playlist, fetchable until their time
	last   int64            // the newest segment's sequence number
	splice int64            // the newest segment's discontinuity sequence number
	target int              // target duration, seconds, fixed for the epoch; 0 until learned
	segmentFormat
	// read is the highest number FFmpeg's playlist gave a segment of this
	// run, and media the seconds this run has made.
	read  int64
	media float64
	// tracks follows this run's tracks, in an H.265 copy.
	tracks *runTracks
	// arrivals measure this run; gap is what they found, and hold the start
	// position its playlists give, in seconds from their end, 0 for none.
	arrivals arrivals
	gap      float64
	hold     int
	// version counts changes to segs; rendered holds the playlists rendered
	// at it, by window, which delivery reads on every segment fetch too.
	version, renderedAt int64
	rendered            map[time.Duration]livetv.Playlist
}

// rendition is livetv.Rendition: a run of epochs, one FFmpeg each, reading
// the ring through the request's Input.
type rendition struct {
	p        *Packager
	id       string
	number   int64 // counts the packager's renditions, in the order they began
	req      livetv.PackageRequest
	captions livetv.CaptionServices
	began    time.Time
	logger   *slog.Logger

	// pictureless is when the feed last found its input without pictures.
	pictureless atomic.Int64

	encoder        Encoder
	releaseEncoder func()
	software       atomic.Bool // the hardware encoder failed; encode on the CPU
	pace           *paceMeter  // whether a conversion keeps up with the channel
	toneMap        string      // the filter the plan's ToneMap is done with, set before the first run
	soundGone      int64       // how long the sound was gone when the last run ended, by the program's clock; the feed's
	sound          soundGap    // that of the last run; the feed's

	// ctx is the rendition's life (Packager.Start): it ends on Stop, on the
	// caller's context and on Packager.Close, with the reason as its cause.
	ctx    context.Context //nolint:containedctx // the rendition outlives the call that starts it; this is its life
	cancel context.CancelCauseFunc

	readyOnce sync.Once
	ready     chan struct{}
	done      chan struct{}

	mu         sync.Mutex
	cur        *epochState  // served
	pending    *epochState  // running, no segment yet
	dirs       []*runDir    // on disk
	nextRun    int64        // the last number given to a run, and to its directory
	firstEpoch int64        // the first epoch this rendition numbers; lower ones are an earlier rendition's
	copyTarget int          // the next copy epoch's target duration; 0 learns it
	keys       keyframeGaps // a copy's keyframe spacing, measured as the stream is fed
	jumps      jumpLog      // clock jumps ridden through, for the log
	loop       loopWatch    // the clock's jumps back, to explain a failure (loop.go)
	// carried is the clock sample before a seam an epoch ended at with no
	// sample of its own, -1 when none: the next epoch measures across it.
	carried   int64
	rides     []time.Time   // ride-throughs in the last restartWindow
	newSets   []time.Time   // runs begun for a changed parameter set, in the last restartWindow
	losses    []time.Time   // runs begun for lost pictures, in the last restartWindow
	returns   []time.Time   // runs begun for a sound that was back, in the last restartWindow
	lossy     bool          // no more runs are begun for those (takeLoss)
	overCaps  []overCapAt   // runs whose copy needed a target past the cap, in the last overCapSpan
	capWindow time.Duration // the sweeper's cut; 0 is none
	ended     bool
	err       error
	restarts  []time.Time
	stats     renditionStats
}

var _ livetv.Rendition = (*rendition)(nil)

func newRendition(ctx context.Context, p *Packager, req livetv.PackageRequest) *rendition {
	r := &rendition{p: p, id: newRenditionID(), req: req, began: time.Now(), firstEpoch: 1, carried: -1,
		pace:  newPaceMeter(req.Plan.VideoCopy),
		ready: make(chan struct{}), done: make(chan struct{})}
	r.ctx, r.cancel = context.WithCancelCause(ctx) //nolint:fatcontext // set once, when the rendition is made
	r.captions = req.Info.Captions
	r.logger = p.cfg.Logger.With("component", "tv", "ingest", req.IngestID, "rendition", r.id)
	r.decide()
	return r
}

// begin makes the first epoch's directory and starts the run. When it
// cannot, or the rendition was stopped meanwhile, the rendition is finished
// here and Start fails.
func (r *rendition) begin() error {
	if r.ctx.Err() != nil {
		err := r.stopCause()
		if err == nil {
			err = livetv.ErrNotAvailable
		}
		r.finish(err)
		return err
	}
	first, err := r.newEpoch()
	if err != nil {
		r.finish(err)
		return err
	}
	r.p.cfg.Scratch.register(r)
	go r.run(first)
	return nil
}

func (r *rendition) newEpoch() (*epochState, error) {
	r.mu.Lock()
	r.nextRun++
	n := r.nextRun
	// The room a segment that ended the last epoch asked for is the next
	// epoch's alone; a later one learns again, from the recent gaps.
	target := r.copyTarget
	r.copyTarget = 0
	r.mu.Unlock()
	if !r.req.Plan.VideoCopy {
		target = transcodeTarget
	}
	root, dir, err := r.p.cfg.Scratch.openEpoch(r.req.IngestID, r.id, n)
	if err != nil {
		if errors.Is(err, livetv.ErrInvalid) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", livetv.ErrScratchFull, err)
	}
	e := &epochState{runDir: &runDir{number: n, dir: dir, root: root}, target: target, arrivals: arrivals{known: r.req.Gap.Seconds()}}
	r.mu.Lock()
	r.pending = e
	r.dirs = append(r.dirs, e.runDir)
	r.mu.Unlock()
	return e, nil
}

// outcome is how an epoch ended.
type outcome uint8

const (
	outStopped outcome = iota
	outEOF
	outLapped
	outDiscontinuity
	outProgramChanged
	outNotTS
	outExited
	outStalled
	outDiskFull
	outReadFailed
	outTargetExceeded
	outCopyUnsafe
	outAudioChanged
	outSetsChanged
	outSoundReturned
	outPicturesLost
	outTooSlow
)

type epochResult struct {
	out      outcome
	rest     []byte // what starts the next epoch, read past the event
	err      error
	segments bool      // the epoch finished a segment
	starved  bool      // it stalled for want of pictures in its input
	fromFeed bool      // the feed's result was taken
	exited   bool      // the process's exit was taken
	jump     clockJump // for outDiscontinuity
	audio    adtsFacts
}

// run is the rendition's life: epochs until one ends it. Whatever ended an
// epoch, a rendition that has been stopped starts no other.
func (r *rendition) run(first *epochState) {
	var endErr error
	defer func() { r.finish(endErr) }()
	reader := r.req.Input()
	defer func() { reader.Close() }()
	ep := first
	var carry []byte
	for {
		res := r.runEpoch(ep, reader, carry)
		carry = nil
		r.retire(ep)
		if r.ctx.Err() != nil {
			endErr = r.stopCause()
			return
		}
		freshReader := false
		switch res.out {
		case outStopped:
			endErr = r.stopCause()
			return
		case outEOF:
			endErr = livetv.ErrIngestEnded
			return
		case outNotTS:
			endErr = fmt.Errorf("%w: its input is not a transport stream", livetv.ErrPackagerFailed)
			return
		case outDiskFull:
			endErr = livetv.ErrScratchFull
			return
		case outReadFailed:
			endErr = errors.Join(livetv.ErrPackagerFailed, res.err)
			return
		case outAudioChanged:
			// The audio a copy was planned for is not what may be passed
			// now: the hub plans again, and the planner now says why.
			a := res.audio
			r.p.cfg.Planner.AudioSeen(r.req.Info, a.profile, a.rate, a.channels)
			r.logger.InfoContext(r.ctx, "live channel's audio can no longer be copied; it is planned again",
				"audio_profile", a.profile, "audio_sample_rate", a.rate, "audio_channels", a.channels)
			info := r.req.Info
			info.AudioProfile, info.AudioCoreProfile = "", a.profile
			info.AudioSampleRate, info.AudioChannels = a.rate, a.channels
			endErr = &livetv.StreamChangeError{Info: info, Cause: livetv.ErrStreamChanged}
			return
		case outSetsChanged:
			// The init file players hold no longer fits: a new run writes one.
			// A stream that changes them all the time is no copy.
			if !r.setsMayChange() {
				res.err = errors.New(reasonSets)
				endErr = r.copyUnsafe(res.err)
				return
			}
			r.logger.InfoContext(r.ctx, "live channel's video parameters changed; restarting the packager")
			res.err = errors.New(reasonSets)
			freshReader = true
		case outCopyUnsafe:
			endErr = r.copyUnsafe(res.err)
			return
		case outTooSlow:
			r.logger.WarnContext(r.ctx, "this server cannot convert the live channel as fast as it comes", "run", ep.number, "error", res.err)
			endErr = livetv.ErrConversionTooSlow
			return
		case outProgramChanged:
			// Another program's keyframes are its own.
			r.mu.Lock()
			r.keys = keyframeGaps{}
			r.mu.Unlock()
			if res.err != nil {
				endErr = res.err
				return
			}
			r.logger.InfoContext(r.ctx, "live stream's program changed; restarting the packager")
			res.err = errors.New("the stream's program kept changing")
			carry = res.rest
		case outDiscontinuity:
			r.logger.InfoContext(r.ctx, "live stream's clock jumped; restarting the packager", res.jump.attrs()...)
			res.err = errors.New("the stream's clock kept jumping")
			carry = res.rest
			r.mu.Lock()
			r.carried = -1
			if res.jump.to < 0 {
				// A flag with no clock sample: the next epoch measures
				// across it.
				r.carried = res.jump.from
			}
			r.mu.Unlock()
		case outTargetExceeded:
			r.logger.InfoContext(r.ctx, "live segment longer than its playlist allows; restarting the packager", "error", res.err)
			freshReader = true
		case outSoundReturned:
			r.logger.InfoContext(r.ctx, "live channel's sound is back after a long time; restarting the packager")
			carry = res.rest
		case outPicturesLost:
			r.logger.InfoContext(r.ctx, "live channel's video lacks packets; restarting the packager")
			carry = res.rest
			r.mu.Lock()
			r.carried = res.jump.from
			r.mu.Unlock()
		case outLapped:
			r.logger.WarnContext(r.ctx, "live packager fell behind its ring; restarting it")
			res.err = errors.New("the packager fell behind its ring")
			freshReader = true
		case outExited, outStalled:
			r.logger.WarnContext(r.ctx, "live packager failed; starting it again", "run", ep.number, "error", res.err)
			switch enc := r.currentEncoder(); {
			case res.segments || res.starved:
			case !enc.hardware():
				// The CPU makes nothing of this input either.
				r.p.hardwareCleared(r.encoder, r.req.Info.ChannelID)
			default:
				r.software.Store(true)
				r.pace.again()
				r.p.hardwareFailed(enc, r.req.Info.ChannelID)
				// The device is not used from now on: its slot goes back.
				r.releaseEncoderOnce()
				r.logger.WarnContext(r.ctx, "live transcode on the hardware encoder failed; encoding on the CPU from now on",
					"backend", enc.Backend)
			}
			freshReader = true
		}
		var wait time.Duration
		if cause := epochCause(res.out); cause != "" {
			r.countEpoch(cause)
			var ok bool
			if wait, ok = r.recordRestart(); !ok {
				endErr = r.restartedTooOften(res.err)
				return
			}
		}
		if wait > 0 {
			select {
			case <-r.ctx.Done():
				endErr = r.stopCause()
				return
			case <-time.After(wait):
			}
		}
		if r.ctx.Err() != nil {
			endErr = r.stopCause()
			return
		}
		if freshReader {
			reader.Close()
			reader = r.req.Input()
			carry = nil
		}
		next, err := r.newEpoch()
		if err != nil {
			endErr = err
			return
		}
		ep = next
	}
}

// copyUnsafe ends a copy whose stream turned out not to be one a copy can
// pass: the hub plans again, and the planner now says so.
func (r *rendition) copyUnsafe(why error) error {
	r.p.cfg.Planner.UnsafeBecause(r.req.Info, unsafeCode(why))
	r.logger.WarnContext(r.ctx, "live channel's video cannot be copied; it is planned again", "error", why)
	return fmt.Errorf("%w: %w", livetv.ErrStreamChanged, why)
}

// maxNewSets is how many runs in restartWindow a copy may begin for changed
// parameter sets.
const maxNewSets = 3

func (r *rendition) setsMayChange() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.newSets = append(slices.DeleteFunc(r.newSets, func(t time.Time) bool { return now.Sub(t) > restartWindow }), now)
	return len(r.newSets) <= maxNewSets
}

// ridesThrough says whether the epoch may go on through a discontinuity,
// with FFmpeg given the stream as it comes, rather than a new epoch
// starting at it. A redialed upstream or a playout that restarted makes one.
//
// Only a transcode's, and only where FFmpeg keeps one timeline itself. It
// moves its own timestamps past a jump back, or ahead by more than ten
// seconds (its -dts_delta_threshold), and both streams run on with no
// hole. A smaller jump ahead it leaves as a hole, which a new run does not
// have. A copy's segment over the splice is as long as the keyframe gap
// across it. A flag whose clock did not move rides through too: an encoder
// takes in what changed under it (a size, a profile), which would reach the
// players of a copy unseen.
func (r *rendition) ridesThrough(j clockJump) bool {
	if r.req.Plan.VideoCopy {
		return false
	}
	return j.seconds < -rebasedBack || j.seconds > rebasedAhead ||
		(j.flagged && j.seconds >= 0 && j.seconds <= steadyClockStep)
}

// The jumps FFmpeg rebases, with a margin: it compares packet times, which
// the program clock leads by a little.
const (
	rebasedBack  = 0.5                   // seconds
	rebasedAhead = dtsDeltaThreshold + 2 // seconds
	// steadyClockStep is the most a clock that went on as before moves
	// between two samples.
	steadyClockStep = 0.5
)

// Ride-throughs are bounded. rideBudget in restartWindow, then each
// discontinuity starts a new epoch and counts against the restart budget,
// so a source that jumps without end still ends with ErrPackagerFailed.
// hiddenWallMax bounds the wall time an epoch hides: a segment is dated from
// when its run began plus the lengths before it, so an upstream that was
// silent before a jump leaves every later date behind by that silence; a new
// run is dated afresh.
const rideBudget = 6

var hiddenWallMax = 10 * time.Second

// overCap records that a run's copy needed a target past the cap, once a
// run however often its segments are read, and says whether that has
// happened in another run within overCapSpan.
func (r *rendition) overCap(run int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.overCaps = slices.DeleteFunc(r.overCaps, func(o overCapAt) bool { return now.Sub(o.at) > overCapSpan })
	if !slices.ContainsFunc(r.overCaps, func(o overCapAt) bool { return o.run == run }) {
		r.overCaps = append(r.overCaps, overCapAt{run: run, at: now})
	}
	return len(r.overCaps) > 1
}

type overCapAt struct {
	run int64
	at  time.Time
}

// maxLosses is how many runs in restartWindow a copy may begin because pictures
// were lost.
const maxLosses = 4

// maxReturns is how many runs in restartWindow a channel may begin because its sound
// was back: as many holes of soundGoneMax as fit in it. That is counted by the
// program's clock, and a source's can run faster than time.
const maxReturns = 13

func (r *rendition) takeReturn() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.returns = slices.DeleteFunc(r.returns, func(t time.Time) bool { return now.Sub(t) > restartWindow })
	if len(r.returns) >= maxReturns {
		return false
	}
	r.returns = append(r.returns, now)
	return true
}

// takeLoss counts a loss of pictures that a new run begins for. The pictures up
// to the next keyframe refer to them. Chrome's decoder can stop at those, of H.264
// as of H.265, and others show rubbish. Without a new run, a lost keyframe also
// makes a segment too long for the epoch, which costs viewers their place. A
// source with more losses is a bad one, or doesn't count its packets as it should.
// From then on the copy takes it as it comes.
func (r *rendition) takeLoss() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.losses = slices.DeleteFunc(r.losses, func(t time.Time) bool { return now.Sub(t) > restartWindow })
	r.lossy = r.lossy || len(r.losses) >= maxLosses
	if r.lossy {
		return false
	}
	r.losses = append(r.losses, now)
	return true
}

// takeRide counts a ride-through, or says the budget is spent.
func (r *rendition) takeRide() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.rides = slices.DeleteFunc(r.rides, func(t time.Time) bool { return now.Sub(t) > restartWindow })
	if len(r.rides) >= rideBudget {
		return false
	}
	r.rides = append(r.rides, now)
	return true
}

// rideThrough decides at a discontinuity the watcher stopped at: rode is
// true when the epoch goes on past its packet, and otherwise ev is what
// ends the epoch there. hidden is the wall time the epoch's ride-throughs
// have hidden so far, and silent how long the input was silent before the
// block, which a ride-through hides once: it is then 0 for the rest of the
// block.
func (r *rendition) rideThrough(w *tsWatcher, hidden, silent *time.Duration) (ev tsEvent, rode bool) {
	r.sawJump(w.jump)
	if !r.ridesThrough(w.jump) || *hidden+*silent > hiddenWallMax {
		return tsDiscontinuity, false
	}
	// The packet that jumped is read whole first: a change it carries ends
	// the epoch as it would anywhere.
	if found := w.pass(); found != tsNothing {
		return found, false
	}
	if !r.takeRide() {
		return tsDiscontinuity, false
	}
	if *silent > 0 {
		r.mu.Lock()
		if ep := cmp.Or(r.pending, r.cur); ep != nil {
			ep.outage()
		}
		r.mu.Unlock()
	}
	*hidden += *silent
	*silent = 0
	r.rodeThrough(w.jump)
	return tsNothing, true
}

// sawJump gives a jump of the clock to the loop watch, which only keeps
// it: nothing is ended for it.
func (r *rendition) sawJump(j clockJump) {
	r.mu.Lock()
	r.loop.saw(j)
	r.mu.Unlock()
}

// watchClock readies an epoch's watcher for the loop watch: the seam the
// epoch before ended at with no clock sample is measured across.
func (r *rendition) watchClock(w *tsWatcher) {
	r.mu.Lock()
	w.carried, r.carried = r.carried, -1
	r.mu.Unlock()
	w.onSeam = r.sawJump
}

// RepeatingClip says whether the clock's jumps so far look like a source
// sending a short clip in a loop (loop.go). It is asked of a rendition that
// failed, or of a start that timed out, to say why.
func (r *rendition) RepeatingClip() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.loop.clip()
	return ok
}

// restartedTooOften is the failure of a rendition whose restart budget is
// spent, the last restart for cause: the packager's, and a repeating clip
// too when the clock's jumps look like one.
func (r *rendition) restartedTooOften(cause error) error {
	r.mu.Lock()
	clip, looks := r.loop.clip()
	r.mu.Unlock()
	if looks {
		r.logger.ErrorContext(r.ctx, "live channel ended: its packager restarted too often, and its source looks to be sending a repeating clip, as an expired account or one at its connection limit often does",
			"error", cause, "clip_seconds", math.Round(clip*1000)/1000)
		return errors.Join(livetv.ErrRepeatingClip, livetv.ErrPackagerFailed, cause)
	}
	r.logger.ErrorContext(r.ctx, "live channel ended: its packager restarted too often", "error", cause)
	return errors.Join(livetv.ErrPackagerFailed, cause)
}

// jumpLog keeps the log of jumps ridden through to a line a minute.
type jumpLog struct {
	logged time.Time
	since  int // ridden through since the last line
}

// jumpLogEvery is how often a rendition logs the jumps it rode through.
const jumpLogEvery = time.Minute

func (r *rendition) rodeThrough(j clockJump) {
	r.mu.Lock()
	r.jumps.since++
	now := time.Now()
	if !r.jumps.logged.IsZero() && now.Sub(r.jumps.logged) < jumpLogEvery {
		r.mu.Unlock()
		return
	}
	n := r.jumps.since
	r.jumps.logged, r.jumps.since = now, 0
	r.mu.Unlock()
	r.logger.InfoContext(r.ctx, "live stream's clock jumped; the epoch goes on through it",
		append(j.attrs(), "jumps", n)...)
}

// attrs are a jump's log attributes.
func (j clockJump) attrs() []any {
	return []any{"jump_seconds", math.Round(j.seconds*1000) / 1000, "flagged", j.flagged}
}

// programChange checks the first PMT of each epoch too. The first packet
// in the ring can already name a different program than the probe saw.
func (r *rendition) programChange(prog mpegts.Program) error {
	info := prog.Update(r.req.Info)
	info.OtherPrograms = r.req.Info.OtherPrograms // only a direct viewer minds them
	plan := r.req.Plan
	switch {
	case info.VideoCodec == "" && !prog.Encrypted:
		// The picture may come back: it says nothing lasting of the channel.
		return fmt.Errorf("%w: its input has no video", livetv.ErrPackagerFailed)
	case prog.Encrypted || !transcodableVideo[info.VideoCodec] || (info.AudioCodec != "" && !decodableAudio[info.AudioCodec]):
		return &livetv.StreamChangeError{Info: info, Cause: livetv.ErrUnsupportedSource}
	case r.req.Info.ProgramNumber != 0 && info != r.req.Info:
		// An explicit stream selection is part of FFmpeg's input. A new
		// PID or framing requires new arguments or a new copy decision.
	case plan.VideoCopy && info.VideoCodec != plan.VideoCodec:
	case plan.AudioCopy && info.AudioCodec != "" && prog.Audio.Type != mpegts.ADTS:
	case plan.AudioCodec == "" && info.AudioCodec != "":
	default:
		return nil
	}
	return &livetv.StreamChangeError{Info: info, Cause: livetv.ErrStreamChanged}
}

func (r *rendition) stopCause() error {
	cause := context.Cause(r.ctx)
	switch {
	case errors.Is(cause, errStopRequested):
		return nil
	case cause != nil:
		return cause
	}
	return r.ctx.Err()
}

// recordRestart counts a restart and says how long to wait before it, or
// false when the budget is spent.
func (r *rendition) recordRestart() (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.restarts = slices.DeleteFunc(r.restarts, func(t time.Time) bool { return now.Sub(t) > restartWindow })
	r.restarts = append(r.restarts, now)
	if len(r.restarts) > restartBudget {
		return 0, false
	}
	return restartBackoff[min(len(r.restarts)-1, len(restartBackoff)-1)], true
}

func (r *rendition) currentEncoder() Encoder {
	if r.software.Load() {
		return Encoder{Backend: BackendNone}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.encoder
}

// feedResult is how feeding an epoch ended.
type feedResult struct {
	out   outcome
	rest  []byte
	err   error
	jump  clockJump
	audio adtsFacts
}

// runEpoch runs one FFmpeg on ep until something ends it, and leaves no
// process behind.
func (r *rendition) runEpoch(ep *epochState, reader livetv.RingReader, carry []byte) epochResult {
	ectx, ecancel := context.WithCancel(r.ctx)
	defer ecancel()
	attrs := []any{"component", "tv", "ingest", r.req.IngestID, "rendition", r.id, "run", ep.number}
	stderr := newStderrLog(r.p.cfg.Logger, attrs...)
	defer stderr.close()

	out, files, err := epochOutput(ep)
	if err != nil {
		return epochResult{out: outExited, err: fmt.Errorf("the epoch directory: %w", err)}
	}
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	// FFmpeg on a media input is launched through fspath, as every such
	// launch is (fspath's launch guard test holds the server to it): the one
	// place that restricts what an input may make FFmpeg open. This input
	// is the ring on standard input and the arguments name nothing but the
	// epoch's own directory, so there is nothing for it to restrict today;
	// it is the same process group launch underneath.
	cmd := fspath.CommandContext(ectx, r.p.cfg.FFmpegPath(), ffmpegArgs(r.req.Plan, r.currentEncoder(), r.toneMap, ep.number, out)...)
	cmd.ExtraFiles = files
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return epochResult{out: outExited, err: err}
	}
	if err := cmd.Start(); err != nil {
		if r.ctx.Err() != nil {
			return epochResult{out: outStopped}
		}
		return epochResult{out: outExited, err: fmt.Errorf("starting the packager: %w", err)}
	}
	exited := make(chan error, 1)
	go func() {
		// A process that ended by itself may leave children of its group
		// (a wrapper script's): kill the group while the process is still
		// unreaped and holds the group's id, then reap it.
		if waitUnreaped(cmd.Process.Pid) {
			_ = procgroup.Kill(cmd)
		}
		exited <- cmd.Wait()
	}()

	var lastInput, writeStart atomic.Int64
	r.pace.newRun()
	fed := make(chan feedResult, 1)
	go func() { fed <- r.feed(ectx, stdin, reader, carry, &lastInput, &writeStart) }()

	res := r.watchEpoch(ep, exited, fed, stderr, &lastInput, &writeStart)

	// Whatever ended it, the process group goes now: cancel kills it (the
	// command's Cancel kills the whole group), and Wait reaps it.
	ecancel()
	_ = stdin.Close()
	if !res.exited {
		r.waitExited(exited)
	}
	// The feed ends too: its context is canceled and its pipe closed. When
	// it already ended, watchEpoch took its result and fed is empty.
	if !res.fromFeed {
		<-fed
	}
	if stderr.diskFull() {
		res.out = outDiskFull
	}
	r.mu.Lock()
	res.segments = len(ep.segs) > 0
	r.mu.Unlock()
	return res
}

func (r *rendition) waitExited(exited <-chan error) {
	select {
	case err := <-exited:
		_ = err // it was killed: why it ended says nothing more
	case <-time.After(killGrace):
		r.logger.ErrorContext(r.ctx, "live packager did not end when killed")
	}
}

// watchEpoch waits on the process, the feed and the playlist.
func (r *rendition) watchEpoch(ep *epochState, exited <-chan error, fed <-chan feedResult, stderr *stderrLog, lastInput, writeStart *atomic.Int64) epochResult {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	// The stall clock runs only while input arrives: it starts again from
	// the moment input resumes after a pause of the upstream.
	stallFrom := time.Now()
	for {
		select {
		case <-r.ctx.Done():
			return epochResult{out: outStopped}
		case err := <-exited:
			if r.ctx.Err() != nil {
				return epochResult{out: outStopped, exited: true}
			}
			if err == nil {
				err = errors.New("the packager exited")
			}
			_, _ = r.poll(ep)
			return epochResult{out: outExited, err: fmt.Errorf("%w: %s", err, stderr.lastLines()), exited: true}
		case f := <-fed:
			if r.ctx.Err() != nil {
				return epochResult{out: outStopped, fromFeed: true}
			}
			if f.out == outExited {
				// The pipe broke: the process is ending; its exit says why.
				select {
				case err := <-exited:
					if r.ctx.Err() != nil {
						return epochResult{out: outStopped, fromFeed: true, exited: true}
					}
					_, _ = r.poll(ep)
					return epochResult{out: outExited, err: fmt.Errorf("%w: %s", err, stderr.lastLines()), fromFeed: true, exited: true}
				case <-time.After(killGrace):
					return epochResult{out: outStalled, err: f.err, fromFeed: true}
				}
			}
			_, _ = r.poll(ep)
			if f.out == outLapped {
				r.pace.fellOut()
			}
			return epochResult{out: f.out, rest: f.rest, err: f.err, fromFeed: true, jump: f.jump, audio: f.audio}
		case <-ticker.C:
			grew, err := r.poll(ep)
			if enc := r.currentEncoder(); grew && enc.hardware() {
				r.p.hardwareWorked(enc)
			}
			if errors.Is(err, errKeyframesTooFar) {
				return epochResult{out: outCopyUnsafe, err: err}
			}
			if err != nil {
				return epochResult{out: outTargetExceeded, err: err}
			}
			now := time.Now()
			// A hardware encoder that makes nothing at all is broken, not slow:
			// the stall below finds it, and the CPU takes over.
			if ep.media > 0 || !r.currentEncoder().hardware() {
				speed, slow := r.pace.tooSlow(now, ep.media, r.p.crowded(r))
				if slow && !r.p.makeRoom(r) {
					return epochResult{out: outTooSlow, err: fmt.Errorf("it runs at %.2f times the channel's speed", speed)}
				}
			}
			writing := writeStart.Load()
			blocked := writing != 0 && now.Sub(time.Unix(0, writing)) > idleInput
			idle := now.Sub(time.Unix(0, lastInput.Load())) > idleInput && !blocked
			if grew || idle {
				stallFrom = now
				continue
			}
			if now.Sub(stallFrom) > firstSegmentTimeout {
				return epochResult{out: outStalled, err: fmt.Errorf("no segment for %s of input: %s", firstSegmentTimeout, stderr.lastLines()),
					starved: now.Sub(time.Unix(0, r.pictureless.Load())) < firstSegmentTimeout/2}
			}
		}
	}
}

// watcher is what reads a run's input for its plan.
