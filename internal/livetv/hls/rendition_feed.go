package hls

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/Silo-Server/silo-server/internal/livetv"
)

func (r *rendition) watcher() *tsWatcher {
	w := newTSWatcher()
	r.watchClock(w)
	w.checkCopy = r.req.Plan.VideoCopy
	w.video.picture = r.req.Info
	w.checkPictures = r.req.Plan.VideoCopy
	w.checkAudio = r.req.Plan.AudioCopy
	w.fillSound = r.req.Plan.AudioCodec != ""
	// A copied sound must be there from the start, or FFmpeg fails, and that of
	// H.265 is mended in its segments.
	w.skipSound = w.fillSound && r.req.Plan.VideoCopy && !r.req.Plan.AudioCopy && r.req.Plan.Output() != livetv.OutputHEVC
	w.fillStart = w.fillSound && r.req.Plan.Output() != livetv.OutputHEVC
	w.checkSound = r.req.Plan.Output() == livetv.OutputHEVC
	w.sound = newSoundGap(r.req.Info.AudioSampleRate, r.req.Info.AudioChannels, r.req.Plan.AudioCopy, r.soundGone)
	w.sound.follow(&r.sound)
	return w
}

// feed copies the ring to FFmpeg's standard input, watching what passes.
func (r *rendition) feed(ctx context.Context, stdin io.WriteCloser, reader livetv.RingReader, carry []byte, lastInput, writeStart *atomic.Int64) feedResult {
	watcher := r.watcher()
	defer func() { r.soundGone, r.sound = watcher.sound.gone(watcher.lastPCR), watcher.sound }()
	checked, unread := false, watcher.sound.says == saidOther
	var reported livetv.CaptionServices
	// hidden is the wall time this epoch's ride-throughs hid: how long the
	// input had been silent before each (hiddenWallMax). silent is the
	// silence not yet decided on, and samplesAtSilence the watcher's steady
	// clock samples when it was seen.
	var hidden, silent time.Duration
	samplesAtSilence := 0
	// write passes a block on, stopping at what ends the epoch; it goes on
	// past a discontinuity the epoch rides through, and writes what it
	// passes in one piece.
	write := func(block []byte) (feedResult, bool) {
		written, at := 0, 0
		// A silence counts when the input stopped, not the ordinary wait
		// between blocks of a slow stream. It is kept until the clock says
		// what came after it, which may be blocks later: a steady sample
		// makes it a pause, a discontinuity a jump it would hide.
		if last := lastInput.Load(); last != 0 {
			if since := time.Since(time.Unix(0, last)); since > idleInput {
				silent, samplesAtSilence = since, watcher.steadySamples
			}
		}
		send := func(packets []byte) (feedResult, bool) {
			if len(packets) == 0 {
				return feedResult{}, false
			}
			writeStart.Store(time.Now().UnixNano())
			_, err := stdin.Write(packets)
			writeStart.Store(0)
			if err != nil {
				if ctx.Err() != nil {
					return feedResult{out: outStopped}, true
				}
				return feedResult{out: outExited, err: err}, true
			}
			lastInput.Store(time.Now().UnixNano())
			return feedResult{}, false
		}
		flush := func(to int) (feedResult, bool) {
			from := written
			written = max(written, to)
			return send(block[from:written])
		}
		for {
			ev, off := watcher.inspect(block[at:])
			off += at
			if seen := watcher.captions.Services; seen != reported {
				r.mu.Lock()
				r.captions.CEA608 |= seen.CEA608
				r.captions.CEA708 |= seen.CEA708
				r.mu.Unlock()
				reported = seen
			}
			if watcher.sound.says == saidOther && !unread {
				unread = true
				r.logger.InfoContext(r.ctx, "live channel's sound doesn't say its layout; it gets no silence while it is gone", "codec", watcher.current.Audio.Codec)
			}
			if gaps := watcher.takeKeyframeGaps(); len(gaps) > 0 {
				// Before FFmpeg has the keyframes: poll learns a target from
				// what was measured.
				r.mu.Lock()
				r.keys.add(gaps)
				r.mu.Unlock()
			}
			if !checked && watcher.baseline {
				// The epoch's first program map, which the watcher takes as
				// its baseline: it must fit the plan as a later change must.
				checked = true
				if err := r.programChange(watcher.current); err != nil {
					return feedResult{out: outProgramChanged, err: err}, true
				}
			}
			if watcher.steadySamples > samplesAtSilence {
				silent = 0
			}
			if ev == tsSoundGone || ev == tsSoundLeftOut {
				if res, done := flush(off); done {
					return res, true
				}
				if ev == tsSoundLeftOut {
					written = off + 188
				} else if res, done := send(watcher.silence()); done {
					return res, true
				}
			}
			if ev == tsSoundGone || ev == tsSoundLeftOut || ev == tsPicturesLost && !r.takeLoss() || ev == tsSoundReturned && !r.takeReturn() {
				if ev = watcher.pass(); ev == tsNothing {
					if at = off + 188; at < len(block) {
						continue
					}
					off = len(block)
				}
			}
			if ev == tsDiscontinuity {
				var rode bool
				if ev, rode = r.rideThrough(watcher, &hidden, &silent); rode {
					at = off + 188
					if at < len(block) {
						continue
					}
					off = len(block)
				}
			}
			if res, done := flush(off); done {
				return res, true
			}
			switch ev {
			case tsDiscontinuity:
				return feedResult{out: outDiscontinuity, rest: slices.Concat(watcher.tables.Head(), block[off:]), jump: watcher.jump}, true
			case tsProgramChanged:
				// The packet at off completed the new map, which head holds whole.
				return feedResult{out: outProgramChanged, rest: slices.Concat(watcher.tables.Head(), block[off+188:]), err: r.programChange(watcher.current)}, true
			case tsPictureChanged:
				info, picture := r.req.Info, watcher.video.picture
				info.Width, info.Height, info.FrameRate = picture.Width, picture.Height, picture.FrameRate
				info.VideoProfile, info.VideoLevel = picture.VideoProfile, picture.VideoLevel
				info.Chroma, info.BitDepth, info.Interlaced = picture.Chroma, picture.BitDepth, picture.Interlaced
				info.DynamicRange = picture.DynamicRange
				return feedResult{out: outProgramChanged, err: &livetv.StreamChangeError{Info: info, Cause: livetv.ErrStreamChanged}}, true
			case tsSetsChanged:
				return feedResult{out: outSetsChanged}, true
			case tsSoundReturned:
				return feedResult{out: outSoundReturned, rest: slices.Concat(watcher.tables.Head(), block[off:])}, true
			case tsPicturesLost:
				// The next epoch measures the clock across it.
				return feedResult{out: outPicturesLost, rest: slices.Concat(watcher.tables.Head(), block[off:]), jump: clockJump{from: watcher.lastPCR, to: -1}}, true
			case tsNotTransportStream:
				return feedResult{out: outNotTS}, true
			case tsCopyUnsafe:
				return feedResult{out: outCopyUnsafe, err: errors.New(watcher.copyUnsafe)}, true
			case tsAudioChanged:
				return feedResult{out: outAudioChanged, audio: watcher.audioSeen}, true
			}
			return feedResult{}, false
		}
	}
	gate := &keyGate{open: true}
	if r.req.Plan.Output() == livetv.OutputHEVC {
		gate = newKeyGate()
	}
	if carry = gate.pass(carry); len(carry) > 0 {
		if res, done := write(carry); done {
			return res
		}
	}
	var pictured time.Time // when a picture last began
	pictures := 0
	for {
		r.pace.waits()
		block, err := reader.Next(ctx)
		r.pace.got()
		switch {
		case ctx.Err() != nil:
			return feedResult{out: outStopped}
		case errors.Is(err, livetv.ErrRingLapped):
			return feedResult{out: outLapped}
		case errors.Is(err, io.EOF):
			return feedResult{out: outEOF}
		case err != nil:
			return feedResult{out: outReadFailed, err: err}
		}
		if gate.overdue(time.Now()) {
			return feedResult{out: outCopyUnsafe, err: errKeyframesTooFar}
		}
		if block = gate.pass(block); len(block) == 0 {
			continue
		}
		if res, done := write(block); done {
			return res
		}
		switch now := time.Now(); {
		case watcher.pictures != pictures:
			pictured, pictures = now, watcher.pictures
		case now.Sub(pictured) > firstSegmentTimeout/4:
			r.pictureless.Store(now.UnixNano())
		}
	}
}

// errTargetExceeded is a segment longer than its epoch's target duration,
// which a playlist may never change.
var errTargetExceeded = errors.New("segment longer than the target duration")

// poll reads FFmpeg's playlist and takes in the segments it finished. It
// reports whether there was a new one, and errTargetExceeded for a segment
// longer than the epoch's target, which is not taken in.
func (r *rendition) poll(ep *epochState) (bool, error) {
	r.dropGone(ep)
	f, err := ep.root.Open(ffmpegPlaylist)
	if err != nil {
		return false, nil
	}
	listed := parseFFmpegPlaylist(io.LimitReader(f, 1<<20))
	_ = f.Close()

	r.mu.Lock()
	// The feed measured the keyframes before FFmpeg had them: keys covers
	// every segment FFmpeg has listed.
	last, target, keys := ep.read, ep.target, r.keys.clone()
	var served *runTracks // of the run before this one, if it is this one's first segment
	if r.cur != nil {
		served = r.cur.tracks
	}
	r.mu.Unlock()
	learned := 0
	var format segmentFormat
	var fresh []segment
	var exceeded error
	for _, s := range listed {
		if s.seq <= last {
			continue
		}
		// Segments that left FFmpeg's playlist before it was read were
		// never served; their files go now rather than with the epoch.
		for missed := max(last+1, s.seq-ffmpegListSize*100); missed < s.seq; missed++ {
			_ = ep.root.Remove(segmentFile(r.req.Plan, missed))
		}
		// A segment that can't be read is not passed over, which would leave
		// a hole no player is told of: the run ends when it stays that way.
		if s.mp4() {
			if s.as, s.duration, err = ep.nextTracks(s.name, r.req.Plan.AudioChannels, served); err != nil {
				break
			}
		}
		if ep.codecs == "" && format.codecs == "" {
			format = r.readFirstSegment(ep, s)
		}
		if target == 0 {
			// A copy's first segment. The target is never more than
			// copyTargetMax, whatever a stream claims: a longer segment ends
			// the epoch, as it would any other.
			target = cmp.Or(r.servedTarget(ep, format, s), learnCopyTarget(s.duration, keys))
			learned = target
		}
		if s.rounded() > target {
			exceeded = fmt.Errorf("%w: %.3f s against %d s", errTargetExceeded, s.duration, target)
			if r.req.Plan.VideoCopy {
				// The next epoch declares the cap: room for any gap between
				// keyframes a copy can hold, so a source whose gaps vary
				// costs one epoch, not one for each wider gap. A source that
				// needed more than the cap twice is given up (overCap).
				// A first epoch that measured a gap between keyframes past the
				// cap is given up at once: the source is spaced so, and a
				// second copy epoch would only spend the start's time.
				spaced := ep.number == 1 && keys.widest() > copyTargetMax+keyframeJitter
				if needed := max(int(math.Ceil(s.duration-0.05)), keys.room()); needed > copyTargetMax && (spaced || r.overCap(ep.number)) {
					exceeded = fmt.Errorf("%w: a segment of %.3f s needs a target of %d s, over %d s", errKeyframesTooFar, s.duration, needed, copyTargetMax)
				}
				r.mu.Lock()
				r.copyTarget = copyTargetMax
				r.mu.Unlock()
			}
			break
		}
		info, err := ep.root.Stat(s.name)
		if err != nil || !info.Mode().IsRegular() {
			break
		}
		s.size, s.file, s.run = info.Size(), s.name, ep.runDir
		fresh = append(fresh, s)
		last = s.seq
	}
	if len(fresh) == 0 {
		r.mu.Lock()
		r.readyLocked(ep)
		r.mu.Unlock()
		return false, exceeded
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if format.codecs != "" {
		ep.segmentFormat = format
	}
	if learned > 0 {
		ep.target = learned
	}
	ep.read = last
	if r.pending == ep {
		// The run has a segment: what it writes is served from now on, as
		// more of the epoch before it or as the next.
		old := r.cur
		r.cur, r.pending = ep, nil
		switch {
		case old == nil:
			ep.n = r.firstEpoch
		case ep.goesOn(old):
			ep.takeOver(old)
		default:
			ep.n = old.n + 1
			r.leaveEpochLocked(old)
		}
	}
	ep.take(fresh, time.Now())
	r.tookSegmentsLocked(ep, fresh)
	r.pruneLocked(ep)
	r.readyLocked(ep)
	return true, exceeded
}

// readyLocked closes ready once a player can begin on the epoch: it has the
// segments, and what lasts the gap known of the channel.
func (r *rendition) readyLocked(ep *epochState) {
	if r.cur != ep || len(ep.segs) < livetv.ReadySegments {
		return
	}
	if now := time.Now(); now.Sub(r.began) >= maxCushionWait || ep.arrivals.cushioned(ep.target, now) {
		r.readyOnce.Do(func() { close(r.ready) })
	}
}

// goesOn reports whether a run's segments can follow old's in one playlist:
// what a player set up for them fits, and they keep to the target duration,
// which a playlist may never change.
func (e *epochState) goesOn(old *epochState) bool {
	return e.plays(old.segmentFormat) && e.target <= old.target
}

// servedTarget is the target duration of the epoch served now, for a copy's
// run whose first segment can go on in it, and 0 otherwise. What the run
// would learn by itself is often more, since more gaps between keyframes
// have been seen by now, and would cost the viewers their rewind window. A
// later segment that is too long after all ends the run, as any does.
func (r *rendition) servedTarget(ep *epochState, format segmentFormat, first segment) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending != ep || r.cur == nil || !format.plays(r.cur.segmentFormat) || first.rounded() > r.cur.target {
		return 0
	}
	return r.cur.target
}

// takeOver makes the epoch old's: its number, its segments and the start
// position its players were given. What the run writes comes after a
// discontinuity.
func (e *epochState) takeOver(old *epochState) {
	e.n, e.segs, e.going, e.last, e.splice, e.target = old.n, old.segs, old.going, old.last, old.splice+1, old.target
	e.hold, e.gap = old.hold, old.gap
	e.version, e.rendered, e.renderedAt = old.version, old.rendered, old.renderedAt
	old.segs, old.going = nil, nil
}

// take puts finished segments at the end of the playlist, numbered on from
// the last whatever FFmpeg called them.
func (e *epochState) take(fresh []segment, now time.Time) {
	for i := range fresh {
		s := &fresh[i]
		e.last++
		s.seq, s.name, s.splice = e.last, fmt.Sprintf(segmentPattern, e.last)+filepath.Ext(s.file), e.splice
		s.start = e.media
		e.media += s.duration
		e.arrivals.took(s.duration, now)
	}
	e.settleDates(now)
	e.segs = append(e.segs, fresh...)
	e.held += len(fresh)
	e.version++
	gap := e.arrivals.gap()
	need := holdBack(gap, e.target)
	if need > e.hold || (need < e.hold-holdDrop && e.arrivals.settled(now)) {
		e.hold, e.gap = need, gap
	}
}

// outage has the source measured afresh after an outage its run goes on
// over: that is not how the source sends.
func (e *epochState) outage() { e.arrivals = arrivals{known: e.arrivals.known} }

// settleDates dates the run's first media, so that no segment is said to
// end after it came. A source begins with a burst of what it already had,
// and may send the same again when it is redialed: dated from the first
// segment on, the newest would lie half a minute ahead of the clock. How
// large a burst is shows as it comes, so the dates move back while it does.
func (e *epochState) settleDates(now time.Time) {
	if from := now.Add(-seconds(e.media)); e.dated.IsZero() || from.Before(e.dated) {
		e.dated = from
	}
}

// edge is the least a session that may rewind is given, whatever its
// window. A source that comes in bursts needs more than the live edge: a
// player that starts at the hold-back just before one is that much further
// from the end just after.
func (e *epochState) edge() time.Duration {
	edge := edgeOf(e.target)
	if e.hold > 0 {
		edge = max(edge, time.Duration(2*e.hold)*time.Second)
	}
	return edge
}

// view is what of the epoch a session with this window is given, and where
// in it a player should start.
//
// A window of 0 is the live edge alone, and a permission: a profile held to
// it may not look back at what was on before. So it never grows for an
// uneven source, and it is held to the clock as well as to the length of
// the segments, which after an outage would reach back over it. The start
// position is fitted into it instead, where the next burst still leaves the
// player inside.
func (e *epochState) view(window time.Duration) (segs []segment, start time.Duration) {
	if window > 0 {
		segs = windowOf(e.segs, max(window, e.edge()), e.target)
		return segs, startOffset(segs, e.hold, e.target)
	}
	edge := edgeOf(e.target)
	segs = windowOf(e.segs, 0, e.target)
	if n := len(segs); n > 0 {
		oldest := segs[n-1].end().Add(-edge - time.Second)
		for i, s := range slices.Backward(segs) {
			if s.date().Before(oldest) {
				segs = segs[i+1:]
				break
			}
		}
	}
	return segs, startOffset(segs, min(e.hold, int(edge.Seconds()-e.gap)), e.target)
}

func (r *rendition) readFirstSegment(ep *epochState, s segment) segmentFormat {
	f, err := ep.root.Open(s.name)
	if err != nil {
		return segmentFormat{}
	}
	defer func() { _ = f.Close() }()
	if s.mp4() {
		init, _ := readBounded(ep.root, ffmpegInit)
		return mp4FormatOf(init, f, s.duration)
	}
	head, _ := io.ReadAll(io.LimitReader(f, 16<<20))
	return formatOf(head, s.duration)
}

// readBounded is a small file of a run.
func readBounded(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxBoxBytes))
}

// keepWindowLocked is what the rendition holds: the server's window, cut by
// the sweeper.
func (r *rendition) keepWindowLocked() time.Duration {
	window := r.req.Window
	if r.capWindow > 0 && (window <= 0 || r.capWindow < window) {
		window = r.capWindow
	}
	return window
}

// pruneLocked takes the segments that fell out of the window out of the
// playlist; their files go after the grace.
func (r *rendition) pruneLocked(ep *epochState) {
	r.leaveLocked(ep, len(ep.segs)-len(windowOf(ep.segs, max(r.keepWindowLocked(), ep.edge()), ep.target)))
}

// leaveLocked takes the n oldest segments out of the playlist, to be
// deleted after the grace, and returns their bytes.
func (r *rendition) leaveLocked(ep *epochState, n int) int64 {
	if n <= 0 {
		return 0
	}
	at := time.Now().Add(time.Duration(leavingGrace*ep.target) * time.Second)
	var bytes int64
	for _, s := range ep.segs[:n] {
		ep.going = append(ep.going, leavingSegment{segment: s, at: at})
		bytes += s.size
	}
	ep.segs = slices.Delete(ep.segs, 0, n)
	ep.version++
	return bytes
}

// dropGone deletes the segments whose grace has passed.
func (r *rendition) dropGone(ep *epochState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	keep := ep.going[:0]
	for _, g := range ep.going {
		if now.Before(g.at) {
			keep = append(keep, g)
			continue
		}
		r.removeLocked(g.segment)
	}
	ep.going = keep
}

// removeLocked deletes a segment that is not served any more, and with the
// last of a run that is over, the run's directory.
func (r *rendition) removeLocked(s segment) {
	_ = s.run.root.Remove(s.file)
	s.run.held--
	r.settleDirLocked(s.run)
}

// settleDirLocked lets a run's directory go once nothing needs it.
func (r *rendition) settleDirLocked(d *runDir) {
	if !d.over || d.held > 0 {
		return
	}
	if i := slices.Index(r.dirs, d); i >= 0 {
		r.dirs = slices.Delete(r.dirs, i, i+1)
		_ = d.root.Close()
		r.p.cfg.Scratch.RetireEpoch(r.req.IngestID, r.id, d.number)
	}
}

// retire notes that a run is over. The segments it made are served until a
// run that begins another epoch has one.
func (r *rendition) retire(ep *epochState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == ep {
		r.pending = nil
	}
	ep.over = true
	r.settleDirLocked(ep.runDir)
}

// leaveEpochLocked stops serving an epoch: the directories go with all that
// is in them.
func (r *rendition) leaveEpochLocked(ep *epochState) {
	gone := ep.segs
	for _, g := range ep.going {
		gone = append(gone, g.segment)
	}
	ep.segs, ep.going = nil, nil
	for _, s := range gone {
		s.run.held--
		r.settleDirLocked(s.run)
	}
}

// finish ends the rendition: no process is left (runEpoch saw to it), and
// its files go.
func (r *rendition) finish(err error) {
	r.cancel(errStopRequested)
	r.mu.Lock()
	r.ended = true
	r.err = err
	for _, d := range r.dirs {
		_ = d.root.Close()
	}
	r.dirs = nil
	r.mu.Unlock()
	r.p.cfg.Scratch.unregister(r)
	if rmErr := r.p.cfg.Scratch.removeRendition(r.req.IngestID, r.id); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		r.logger.WarnContext(context.WithoutCancel(r.ctx), "live segments could not be removed", "error", rmErr)
	}
	r.releaseEncoderOnce()
	r.p.forget(r)
	r.readyOnce.Do(func() { close(r.ready) })
	close(r.done)
}

func (r *rendition) releaseEncoderOnce() {
	r.mu.Lock()
	release := r.releaseEncoder
	r.releaseEncoder = nil
	r.mu.Unlock()
	if release != nil {
		release()
	}
}

// ID is livetv.Rendition.ID.
func (r *rendition) ID() string { return r.id }

// Plan is livetv.Rendition.Plan.
func (r *rendition) Plan() livetv.RenditionPlan { return r.req.Plan }

// Inventory is livetv.Rendition.Inventory.
func (r *rendition) Inventory() livetv.Inventory {
	r.mu.Lock()
	defer r.mu.Unlock()
	return livetv.Inventory{Captions: r.captionNamesLocked()}
}

// Epoch is livetv.Rendition.Epoch.
func (r *rendition) Epoch() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return 0
	}
	return r.cur.n
}

// Ready is livetv.Rendition.Ready.
func (r *rendition) Ready() <-chan struct{} { return r.ready }

// Done is livetv.Rendition.Done.
func (r *rendition) Done() <-chan struct{} { return r.done }

// Err is livetv.Rendition.Err: nil after Stop.
func (r *rendition) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// Master is livetv.Rendition.Master; nil until the first segment exists.
func (r *rendition) Master() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil || r.ended {
		return nil
	}
	format, plan := r.cur.segmentFormat, r.req.Plan
	if format.codecs == "" {
		format.codecs = defaultVideoCodecs
		if plan.Output() == livetv.OutputHEVC {
			format.codecs = defaultHEVCCodecs
		}
		if plan.AudioCodec != "" {
			format.codecs += audioCodecs
		}
	}
	if format.width <= 0 || format.height <= 0 {
		format.width, format.height = plan.Width, plan.Height
	}
	return masterPlaylist(r.cur.n, format, r.bandwidthLocked(), plan, r.captionNamesLocked())
}

// captionNamesLocked are the captions the rendition carries: the stream's, but
// for a conversion that drops pictures.
func (r *rendition) captionNamesLocked() []string {
	if r.req.Plan.HalfRate {
		return nil
	}
	return captionNames(r.captions)
}

// bandwidthLocked is the peak bitrate of the epoch's segments, or the
// plan's ceiling before there is one.
func (r *rendition) bandwidthLocked() int64 {
	peak := 0.0
	for _, s := range r.cur.segs {
		if s.duration > 0.5 {
			peak = max(peak, float64(s.size)*8/s.duration)
		}
	}
	if peak > 0 {
		return int64(peak)
	}
	plan := r.req.Plan
	if plan.VideoCopy {
		return 8_000_000 + max(plan.AudioBitrate, AudioBitrate)
	}
	return plan.VideoBitrate + max(plan.AudioBitrate, AudioBitrate)
}

// servedLocked is the epoch a fetch names, or why it cannot be served.
func (r *rendition) servedLocked(epoch int64) (*epochState, error) {
	switch {
	case r.ended:
		return nil, livetv.ErrIngestEnded
	case epoch > 0 && !r.req.Plan.Output().HasEpoch(epoch):
		// The channel's other output's, which this player left.
		return nil, livetv.ErrEpochRetired
	case epoch > 0 && epoch < r.firstEpoch:
		// An earlier rendition's on the same ingest: retired, so a player
		// loads the master again rather than finding another timeline.
		return nil, livetv.ErrEpochRetired
	case r.cur == nil || epoch <= 0 || epoch > r.cur.n:
		return nil, livetv.ErrNotFound
	case epoch < r.cur.n:
		return nil, livetv.ErrEpochRetired
	}
	return r.cur, nil
}

// Playlist is livetv.Rendition.Playlist.
func (r *rendition) Playlist(_ context.Context, epoch int64, window time.Duration) (livetv.Playlist, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ep, err := r.servedLocked(epoch)
	if err != nil {
		return livetv.Playlist{}, err
	}
	if window > 0 && r.capWindow > 0 {
		window = min(window, r.capWindow)
	}
	if ep.renderedAt != ep.version {
		ep.rendered, ep.renderedAt = nil, ep.version
	}
	if out, ok := ep.rendered[window]; ok {
		return out, nil
	}
	segs, start := ep.view(window)
	out := livetv.Playlist{StartOffset: start, Hold: time.Duration(ep.hold) * time.Second}
	out.Body = renderPlaylist(segs, ep.target, out.StartOffset)
	if len(segs) > 0 {
		out.WindowStart, out.LiveEdge = segs[0].date(), segs[len(segs)-1].date()
	}
	if ep.rendered == nil {
		ep.rendered = map[time.Duration]livetv.Playlist{}
	}
	// A few windows at most: the server's, the live edge, and a restricted
	// profile's.
	ep.rendered[window] = out
	return out, nil
}

// OpenSegment is livetv.Rendition.OpenSegment. A segment that left the
// playlist is still served during its grace.
func (r *rendition) OpenSegment(_ context.Context, epoch int64, name string) (livetv.Segment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ep, err := r.servedLocked(epoch)
	if err != nil {
		return livetv.Segment{}, err
	}
	picture, track := trackOf(name)
	run, file, as, known := ep.locate(picture)
	if !known {
		return livetv.Segment{}, livetv.ErrNotFound
	}
	if filepath.Ext(file) != ".ts" {
		f, size, err := openTrack(run.root, file, track, as)
		if err != nil {
			return livetv.Segment{}, livetv.ErrNotFound
		}
		return livetv.Segment{ReadSeekCloser: f, Size: size, ContentType: livetv.SegmentContentType(name)}, nil
	}
	f, err := run.root.Open(file)
	if err != nil {
		return livetv.Segment{}, livetv.ErrNotFound
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return livetv.Segment{}, livetv.ErrNotFound
	}
	return livetv.Segment{ReadSeekCloser: f, Size: info.Size(), ContentType: livetv.SegmentContentType(name)}, nil
}

// locate is the run and the file of a name a playlist of the epoch gave: a
// segment's, with how its tracks are served, or the init file of a run it still
// has segments of.
func (e *epochState) locate(name string) (run *runDir, file string, as servedTracks, known bool) {
	if segmentName.MatchString(name) {
		s, known := e.find(name)
		return s.run, s.file, s.as, known
	}
	if !initNames.MatchString(name) {
		return nil, "", servedTracks{}, false
	}
	has := func(s segment) bool { return s.mp4() && initName(s.run.number) == name }
	if i := slices.IndexFunc(e.segs, has); i >= 0 {
		return e.segs[i].run, ffmpegInit, servedTracks{}, true
	}
	if i := slices.IndexFunc(e.going, func(g leavingSegment) bool { return has(g.segment) }); i >= 0 {
		return e.going[i].run, ffmpegInit, servedTracks{}, true
	}
	return nil, "", servedTracks{}, false
}

// nextTracks takes the next segment of the run, in an H.265 copy, and says how
// its tracks are served and how long it is. FFmpeg counts that from keyframe to
// keyframe, and players from the first picture shown to the last. after is the
// run before this one, nil for none.
func (e *epochState) nextTracks(file string, channels int, after *runTracks) (as servedTracks, length float64, err error) {
	if e.tracks == nil {
		init, err := readBounded(e.root, ffmpegInit)
		if err != nil {
			return as, 0, err
		}
		if e.tracks, err = newRunTracks(init, channels, after); err != nil {
			return as, 0, err
		}
	}
	return e.tracks.next(e.root, file)
}

// find is the segment a playlist of the epoch gave name.
func (e *epochState) find(name string) (segment, bool) {
	if i := slices.IndexFunc(e.segs, func(s segment) bool { return s.name == name }); i >= 0 {
		return e.segs[i], true
	}
	if i := slices.IndexFunc(e.going, func(g leavingSegment) bool { return g.name == name }); i >= 0 {
		return e.going[i].segment, true
	}
	return segment{}, false
}

// Stop is livetv.Rendition.Stop.
func (r *rendition) Stop(ctx context.Context) error {
	r.cancel(errStopRequested)
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// The scratch's view (tenant).

func (r *rendition) renditionID() string  { return r.id }
func (r *rendition) startedAt() time.Time { return r.began }

func (r *rendition) dirBytes() int64 {
	return r.p.cfg.Scratch.renditionBytes(r.req.IngestID, r.id)
}

func (r *rendition) leaving() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for _, e := range []*epochState{r.cur, r.pending} {
		if e == nil {
			continue
		}
		for _, g := range e.going {
			n += g.size
		}
	}
	return n
}

// hurry deletes the segments on their way out now: the disk is short.
func (r *rendition) hurry() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ep := range []*epochState{r.cur, r.pending} {
		if ep == nil {
			continue
		}
		for _, g := range ep.going {
			r.removeLocked(g.segment)
		}
		ep.going = nil
	}
}

// shed takes the oldest segments out of the playlist, keeping the live
// edge, until want bytes are on their way out, and serves the window that
// is left from now on.
func (r *rendition) shed(want int64) (freed int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ep := r.cur
	if ep == nil || r.ended {
		return 0
	}
	edge := len(windowOf(ep.segs, ep.edge(), ep.target))
	drop := 0
	for drop < len(ep.segs)-edge && freed < want {
		freed += ep.segs[drop].size
		drop++
	}
	if drop == 0 {
		return 0
	}
	r.leaveLocked(ep, drop)
	r.capWindow = max(durationOf(ep.segs), ep.edge())
	return freed
}

// relax gives back the window the sweeper cut: the playlist grows back to
// the server's window as segments come.
func (r *rendition) relax() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.capWindow = 0
}

func (r *rendition) evict(err error) {
	r.cancel(err)
}
