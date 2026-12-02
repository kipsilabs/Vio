package playback

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

// SubtitlePrefetchWindow names one bounded source-time window that
// PrefetchWindowsInBackground may extract and keep as a last-good window.
type SubtitlePrefetchWindow struct {
	StartSeconds    float64
	DurationSeconds float64
}

// subtitlePrefetchMaxWindows bounds the work one prefetch kick may do. A
// prefetch exists to cover the viewer's next page or two; anything wider is
// the full-track warm's job (or the client's own window requests).
const subtitlePrefetchMaxWindows = 2

// embeddedStartPrefetchMaxTracks bounds how many embedded text tracks one
// local-file start warms. A virtual start reads the live layout instead and
// warms every text track it advertises (see VirtualStartPrefetch); the source
// index is one cache entry per file version shared by every track, so the
// first track's read already builds it for the rest.
const embeddedStartPrefetchMaxTracks = 3

const (
	// subtitleStartPrefetchRemember is how long a session id counts as already
	// warmed. A repeated start for a live session is answered from the same
	// attempt within seconds; an hour keeps the guard meaningful across a slow
	// client retry without pinning the entry for the session's whole runtime.
	subtitleStartPrefetchRemember = time.Hour
	// subtitleStartPrefetchMaxSessions caps the memory the guard can take.
	// 4096 is far above the sessions that can start inside one remember window
	// on a node that can still serve them.
	subtitleStartPrefetchMaxSessions = 4096
)

// EmbeddedStartPrefetch describes the embedded text tracks of a playback
// session that just started.
type EmbeddedStartPrefetch struct {
	SessionID string
	InputPath string
	// Tracks are the source's embedded text tracks in the order the session is
	// most likely to fetch them; a bitmap track is skipped here regardless of
	// its position. The first text track is the one whose first window is kept.
	Tracks []EmbeddedSubtitleRef
	// CacheIdentity returns a track's stable cache identity when the input is
	// not a stat-able local path. A virtual source reaches the warm as a relay
	// URL, which os.Stat cannot describe, so the window key would otherwise be
	// refused and the first-window read skipped. The callback must return the
	// same identity the serve path computes for that track, or the kept window
	// is one no request asks for. Nil keeps the local stat-based key.
	CacheIdentity func(track EmbeddedSubtitleRef) string
	// Virtual, when set, warms a virtual source through a relay registration
	// this warm resolves once and holds for every track. InputPath and Tracks
	// are then unused: the live probe names the tracks the file advertises, and
	// the handler's callbacks keep the cache keys aligned with the serve path.
	// Nil keeps the local-file path above.
	Virtual *VirtualStartPrefetch
	// StartSeconds is the session's start position on the playback timeline,
	// the playhead the first windowed request is anchored near.
	StartSeconds float64
	// FFmpegPath names the configured FFmpeg binary, used by the text warm.
	FFmpegPath string
	// Extract converts a window's packets; nil uses StreamExtractSubtitle.
	Extract   SUPExtractFunc
	RequestID string
}

// VirtualStartPrefetch describes the virtual source a session start warms. A
// virtual input is a provider URL, not a stat-able file: the warm resolves it
// to one relay registration and holds that registration for every track, so a
// later serve resolves no provider and opens no second upstream.
type VirtualStartPrefetch struct {
	// MediaFileID is the catalog row the warmed tracks belong to.
	MediaFileID int
	// Resolve resolves the session's pinned virtual candidate to a relay URL
	// and an idempotent release. It runs once, on the warm's own goroutine.
	Resolve func(ctx context.Context) (input string, release func(), err error)
	// Layout probes the live embedded subtitle layout of input. The warm reads
	// the tracks the file actually advertises rather than the catalog row's
	// possibly stale inventory, and skips the bitmap tracks it returns.
	Layout func(ctx context.Context, input string) ([]models.SubtitleTrack, error)
}

// PrefetchEmbeddedTextAtStart warms a source's embedded-subtitle index when a
// playback session starts, so the first subtitle enable doesn't build it
// inline. On a remux or transcode that build costs seconds (HEAD plus scattered
// Range reads through the container) while the FFmpeg conversion of the window
// takes milliseconds; the viewer pays it because nothing read the index before
// their click.
//
// The warm is deliberately small: the first text track's first window is read
// through the index and kept as a last-good window, and the file's text
// renditions are kept from the same index. One window read builds the index for
// every track, because the index is one cache entry per file version, so a
// later enable of any text track reads packets instead of indexing the file.
//
// It reuses the ordinary warm policy rather than adding a scheduler:
//
//   - A session warms once. A second start for the same session is a no-op,
//     bounded by subtitleStartPrefetchMaxSessions and
//     subtitleStartPrefetchRemember.
//
//   - The window goes through PrefetchWindowsInBackground, so it draws from
//     warmSem without blocking, skips while the relay is shedding client reads,
//     and is bounded by subtitlePrefetchMaxWindows.
//
//   - The rendition warm goes through WarmEmbeddedTextTracks in the same slot
//     budget. It is passed no batch extractor: a track the index can't read is
//     skipped here instead of demuxing the whole source at a session start.
//
// The request path is untouched. A request that arrives before the warm
// settles reads the source inline exactly as it did before, and a warm that
// finds no capacity is dropped; the next windowed miss re-attempts it. The
// returned channel closes when the warm settles or is skipped.
//
// A virtual source is warmed through VirtualStartPrefetch instead: one relay
// registration held for the warm, one live layout probe, and the playhead
// window of every live text track. The switch to a second track is the read
// that otherwise pays its own multi-second upstream cost, so warming only the
// first track is not enough. Bitmap tracks keep their own page path.
func (c *SubtitleCache) PrefetchEmbeddedTextAtStart(req EmbeddedStartPrefetch) <-chan struct{} {
	done := make(chan struct{})
	virtual := req.Virtual != nil
	if virtual && (req.Virtual.Resolve == nil || req.Virtual.Layout == nil) {
		close(done)
		return done
	}
	refs := embeddedStartTextTracks(req.Tracks)
	if c == nil || c.source == nil || c.dir() == "" || !c.beginStartPrefetch(req.SessionID, time.Now()) {
		close(done)
		return done
	}
	if !virtual && (req.InputPath == "" || len(refs) == 0) {
		close(done)
		return done
	}
	extract := req.Extract
	if extract == nil {
		extract = StreamExtractSubtitle
	}
	if virtual {
		go func() {
			defer close(done)
			c.prefetchVirtualTextAtStart(req, extract)
		}()
		return done
	}
	windows := embeddedStartWindows(refs[0].Codec, req.StartSeconds)
	byOrdinal := make(map[int]*EmbeddedSubtitleRef, len(refs))
	codecs := make([]string, 0, refs[len(refs)-1].Ordinal+1)
	for i := range refs {
		ref := &refs[i]
		byOrdinal[ref.Ordinal] = ref
		for len(codecs) <= ref.Ordinal {
			codecs = append(codecs, "")
		}
		codecs[ref.Ordinal] = ref.Codec
	}
	textTracks := TextSubtitleTracks(codecs)
	go func() {
		defer close(done)
		// The window first: it is the read the first enable repeats, and it
		// builds the index the rendition warm below reuses.
		<-c.PrefetchWindowsInBackground(embeddedStartWindowOpts(req, refs[0]), windows, extract, req.RequestID)
		<-c.WarmEmbeddedTextTracks(req.InputPath, textTracks, func(ordinal int) *EmbeddedSubtitleRef {
			return byOrdinal[ordinal]
		}, nil, req.FFmpegPath)
	}()
	return done
}

// prefetchVirtualTextAtStart warms the playhead window of every live text track
// on the relay registration this warm resolved once.
//
// The registration is held for the whole warm and released at the end, so the
// tracks share one upstream and one range-cache scope. The warm asks the relay
// for the same content key the transport and the serve path use (Register*
// without the Fresh variant), and the serve path's own resolve lands on this
// registration through that reuse.
//
// Every step stays opportunistic: the probe and each window go through the
// detached admission class, the quiet-window shed check runs before the probe
// and before every track, and each window draws from warmSem without blocking.
// A warm that finds the pipe busy is dropped; the next windowed miss retries
// it, and the request path never waits on any of this.
//
// This warm owns the registration it reads, which is why it may warm virtual
// bytes even though a virtual serve request sets DisableBackgroundWarm: the
// serve disables the cache's own detached warm because that request's
// registration dies with the response, while this one is held until the warm
// finishes. PrefetchWindowsInBackground also sets DisableBackgroundWarm on the
// options it extracts with, so no cache-owned warm is re-enabled underneath
// this one.
func (c *SubtitleCache) prefetchVirtualTextAtStart(req EmbeddedStartPrefetch, extract SUPExtractFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), subtitleCacheWarmTimeout)
	defer cancel()
	// Detached admission applies to the layout probe; the window prefetch marks
	// itself detached inside PrefetchWindowsInBackground.
	ctx = detachedRelayDemux(ctx)

	input, release, err := req.Virtual.Resolve(ctx)
	if err != nil || strings.TrimSpace(input) == "" {
		slog.Debug("virtual subtitle start warm skipped: source did not resolve",
			"session", req.SessionID, "file_id", req.Virtual.MediaFileID, "error", err)
		return
	}
	if release != nil {
		defer release()
	}
	if relayDemuxDetachedBlocked(input, subtitleWarmRequestShedQuietWindow) {
		slog.Debug("virtual subtitle start warm skipped: request-path admission is shedding",
			"session", req.SessionID, "file_id", req.Virtual.MediaFileID)
		return
	}
	tracks, err := req.Virtual.Layout(ctx, input)
	if err != nil {
		slog.Debug("virtual subtitle start warm skipped: live layout unavailable",
			"session", req.SessionID, "file_id", req.Virtual.MediaFileID, "error", err)
		return
	}
	warmed := 0
	for ordinal, track := range tracks {
		if strings.TrimSpace(track.Codec) == "" || NeedsBurnIn(track.Codec) {
			// PGS keeps its own progressive page path, and a track the catalog
			// cannot render has no warm shape.
			continue
		}
		if relayDemuxDetachedBlocked(input, subtitleWarmRequestShedQuietWindow) {
			slog.Debug("virtual subtitle start warm stopped: request-path admission is shedding",
				"session", req.SessionID, "file_id", req.Virtual.MediaFileID, "warmed", warmed)
			return
		}
		ref := EmbeddedSubtitleRef{
			MediaFileID:      req.Virtual.MediaFileID,
			StreamIndex:      track.Index,
			ContainerTrackID: track.ContainerTrackID,
			Codec:            track.Codec,
			Ordinal:          ordinal,
			Language:         track.Language,
			IndexOnly:        track.IndexOnly,
		}
		opts := StreamExtractOpts{
			InputPath:   input,
			TrackIndex:  ordinal,
			SourceCodec: track.Codec,
			Embedded:    &ref,
			FFmpegPath:  req.FFmpegPath,
		}
		if req.CacheIdentity != nil {
			opts.CacheIdentity = req.CacheIdentity(ref)
		}
		if opts.CacheIdentity == "" {
			continue
		}
		windows := embeddedStartWindows(track.Codec, req.StartSeconds)
		<-c.PrefetchWindowsInBackground(opts, windows, extract, req.RequestID)
		warmed++
	}
	slog.Info("virtual subtitle start warm settled",
		"session", req.SessionID, "file_id", req.Virtual.MediaFileID,
		"tracks", len(tracks), "warmed", warmed)
}

// embeddedStartTextTracks keeps the embedded text tracks a local-file start
// may warm, in order, bounded to embeddedStartPrefetchMaxTracks. A bitmap track
// keeps its own progressive page path and is never warmed here.
func embeddedStartTextTracks(tracks []EmbeddedSubtitleRef) []EmbeddedSubtitleRef {
	out := make([]EmbeddedSubtitleRef, 0, min(len(tracks), embeddedStartPrefetchMaxTracks))
	for _, track := range tracks {
		if strings.TrimSpace(track.Codec) == "" || NeedsBurnIn(track.Codec) {
			continue
		}
		out = append(out, track)
		if len(out) == embeddedStartPrefetchMaxTracks {
			break
		}
	}
	return out
}

// embeddedStartWindows returns the request-grid windows the first enables of a
// text track will ask for: the cell containing the start position and the next
// cell. It mirrors the client's grid (see SubtitleRequestGridFor) so the kept
// window is the range a later request computes.
func embeddedStartWindows(codec string, position float64) []SubtitlePrefetchWindow {
	grid := SubtitleRequestGridFor(codec)
	start := grid.Start(position)
	windows := make([]SubtitlePrefetchWindow, 0, subtitlePrefetchMaxWindows)
	for i := 0; i < subtitlePrefetchMaxWindows; i++ {
		windows = append(windows, SubtitlePrefetchWindow{
			StartSeconds:    start + float64(i)*grid.CellSeconds,
			DurationSeconds: grid.PageSeconds,
		})
	}
	return windows
}

// embeddedStartWindowOpts builds the window options a serve of track would use,
// so the prefetch key is the key that serve computes.
func embeddedStartWindowOpts(req EmbeddedStartPrefetch, track EmbeddedSubtitleRef) StreamExtractOpts {
	opts := StreamExtractOpts{
		InputPath:   req.InputPath,
		TrackIndex:  track.Ordinal,
		SourceCodec: track.Codec,
		Embedded:    &track,
		FFmpegPath:  req.FFmpegPath,
	}
	if req.CacheIdentity != nil {
		opts.CacheIdentity = req.CacheIdentity(track)
	}
	return opts
}

// beginStartPrefetch records that sessionID asked for its start-time warm and
// reports whether this call owns it. A session is remembered for
// subtitleStartPrefetchRemember.
func (c *SubtitleCache) beginStartPrefetch(sessionID string, now time.Time) bool {
	if c == nil || sessionID == "" {
		return false
	}
	c.startPrefetchMu.Lock()
	defer c.startPrefetchMu.Unlock()
	if c.startPrefetches == nil {
		c.startPrefetches = make(map[string]time.Time)
	}
	if at, ok := c.startPrefetches[sessionID]; ok && now.Sub(at) < subtitleStartPrefetchRemember {
		return false
	}
	if len(c.startPrefetches) >= subtitleStartPrefetchMaxSessions {
		for id, at := range c.startPrefetches {
			if now.Sub(at) >= subtitleStartPrefetchRemember {
				delete(c.startPrefetches, id)
			}
		}
		if len(c.startPrefetches) >= subtitleStartPrefetchMaxSessions {
			clear(c.startPrefetches)
		}
	}
	c.startPrefetches[sessionID] = now
	return true
}

// PrefetchWindowsInBackground fills the bounded window cache for the windows a
// mid-file playhead is about to need, using the ordinary windowed extract path.
//
// It is the safe alternative to starting a full-track warm mid-file. A
// full-track warm always extracts from source zero and commits under the
// whole-track artifact key; starting one at a playhead would publish a tail
// slice as the complete track, with offsets that do not match the source
// timeline and without the cues before the seek. A bounded prefetch never
// commits an artifact: each window goes through ServeExtractWithResult, which
// stores the slice under windowResultKey (or its covering-window family) and
// lets fix 2's covering lookup serve the next request without another extract.
//
// The prefetch is deliberately opportunistic, like every other detached warm:
//
//   - It skips while the request path is saturated for the source — every slot
//     held, or a client read shed inside the quiet window — so it never adds a
//     demux to a relay pipe that is already refusing client reads. The check
//     runs before the kick and before every window, so capacity that fills
//     after the kick still stops the remaining windows.
//
//   - It draws from the detached admission budget and shares warmSem with the
//     full-track warms, so a burst of kicks and an idle warm cannot stack
//     background demuxes server-wide. No capacity means the kick is dropped; the
//     next window miss re-attempts it.
//
//   - At most subtitlePrefetchMaxWindows windows run per kick, and identical
//     concurrent windows coalesce through the cache's window flight.
//
// windows beyond the cap are ignored. The returned channel closes exactly once
// when the prefetch settles or is skipped.
func (c *SubtitleCache) PrefetchWindowsInBackground(opts StreamExtractOpts, windows []SubtitlePrefetchWindow, extract SUPExtractFunc, requestID string) <-chan struct{} {
	done := make(chan struct{})
	format := subtitleCacheFormat(opts.SourceCodec, opts.TargetFormat)
	if c == nil || extract == nil || c.dir() == "" || format == "" || len(windows) == 0 {
		// Logged rather than returned silently: without it a kick that could
		// not run is indistinguishable from one that is still extracting, and
		// production had no way to tell whether this path was reached at all.
		reason := "cache unavailable"
		switch {
		case len(windows) == 0:
			reason = "no windows"
		case extract == nil:
			reason = "no extractor"
		case format == "":
			reason = "unknown format"
		}
		logSubtitlePrefetchSkip(reason, opts, requestID)
		close(done)
		return done
	}
	if len(windows) > subtitlePrefetchMaxWindows {
		windows = windows[:subtitlePrefetchMaxWindows]
	}
	// A prefetch a refused request is waiting on is not opportunistic: it is the
	// extraction that makes the client's retry a cache hit instead of another
	// full relay read. It therefore skips the opportunistic shedding gates and
	// admits through the reserved recovery budget; the shed it used to take here
	// is what left production retries paying the same 26 s read again.
	recovery := opts.WaitingRelayDemux
	if !recovery && relayDemuxDetachedBlocked(opts.InputPath, subtitleWarmRequestShedQuietWindow) {
		slog.Debug("subtitle window prefetch skipped: request-path admission is shedding",
			"input", opts.InputPath, "track", opts.TrackIndex, "format", format)
		close(done)
		return done
	}
	select {
	case c.warmSem <- struct{}{}:
	default:
		slog.Debug("subtitle window prefetch skipped: all warm slots busy",
			"input", opts.InputPath, "track", opts.TrackIndex, "format", format)
		close(done)
		return done
	}

	// The prefetch is always detached and never starts a full-track fill of its
	// own: the window slice is the only output, and a mid-file fill under the
	// artifact key is exactly what this path must not create.
	opts.DisableBackgroundWarm = true
	opts.DetachedRelayDemux = true
	opts.PinnedTextArtifact = nil
	opts.Writer = nil
	opts.SeekSeconds = 0
	opts.DurationSeconds = 0
	opts.WindowRequested = false
	opts.AllowWindow = false
	opts.InputIsExtractedSup = false
	opts.InputIsExtractedText = ""
	windows = append([]SubtitlePrefetchWindow(nil), windows...)

	logSubtitlePrefetchStart(opts, format, windows, requestID)

	go func() {
		defer close(done)
		defer func() { <-c.warmSem }()
		prefetched := 0
		defer func() { logSubtitlePrefetchSettled(opts, format, len(windows), prefetched, requestID) }()
		for _, window := range windows {
			if window.DurationSeconds <= 0 {
				continue
			}
			if !recovery && relayDemuxDetachedBlocked(opts.InputPath, subtitleWarmRequestShedQuietWindow) {
				slog.Debug("subtitle window prefetch stopped: request-path admission is shedding",
					"input", opts.InputPath, "track", opts.TrackIndex, "format", format)
				return
			}
			windowOpts := opts
			windowOpts.SeekSeconds = window.StartSeconds
			windowOpts.DurationSeconds = window.DurationSeconds
			windowOpts.WindowRequested = true
			// PGS windows only when AllowWindow is set; text and ASS honor
			// WindowRequested. The cache still stores the slice under
			// windowResultKey, never under the whole-track artifact key.
			windowOpts.AllowWindow = true
			key, ok := c.windowResultKey(windowOpts, format)
			if !ok {
				continue
			}
			if _, cached := c.lookupWindowResult(key); cached {
				continue
			}
			if _, covering := c.lookupCoveringWindowResult(windowResultKeyBase(key), windowOpts); covering {
				continue
			}
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
			if err != nil {
				return
			}
			start := time.Now()
			if _, err := c.ServeExtractWithResult(&subtitlePrefetchWriter{header: make(http.Header)}, req, windowOpts, extract); err != nil {
				// One failure ends the kick: a rekey, a shed detached slot, or
				// an upstream failure all mean the next window miss is a better
				// trigger than another demux here. A recovery kick is the one
				// case a viewer is waiting on, so its failure warns instead of
				// staying at debug: the retry will pay the full read again.
				level := slog.LevelDebug
				if recovery {
					level = slog.LevelWarn
				}
				slog.Log(context.Background(), level, "subtitle window prefetch stopped",
					"input", opts.InputPath, "track", opts.TrackIndex, "format", format,
					"start", window.StartSeconds, "duration", window.DurationSeconds,
					"recovery", recovery,
					"request_id", requestID, "error", err)
				return
			}
			slog.Debug("subtitle window prefetched",
				"input", opts.InputPath, "track", opts.TrackIndex, "format", format,
				"start", window.StartSeconds, "duration", window.DurationSeconds,
				"elapsed", time.Since(start), "request_id", requestID)
			prefetched++
		}
	}()
	return done
}

// logSubtitlePrefetchStart marks a kick that is about to extract. A prefetch
// runs for as long as its windows take (tens of seconds to the window timeout)
// and every per-window line is written only once that window settles, so
// without this line a running prefetch is invisible in production — which is
// indistinguishable from a kick that never ran.
func logSubtitlePrefetchStart(opts StreamExtractOpts, format string, windows []SubtitlePrefetchWindow, requestID string) {
	slog.Debug("subtitle window prefetch starting",
		"input", opts.InputPath, "track", opts.TrackIndex, "format", format,
		"windows", len(windows),
		"start", windows[0].StartSeconds, "duration", windows[0].DurationSeconds,
		"request_id", requestID)
}

// logSubtitlePrefetchSettled closes a kick's story: how many windows it
// produced and how many it skipped as already covered (the difference), so a
// prefetch that always skips is visible as such.
func logSubtitlePrefetchSettled(opts StreamExtractOpts, format string, windows, prefetched int, requestID string) {
	slog.Debug("subtitle window prefetch settled",
		"input", opts.InputPath, "track", opts.TrackIndex, "format", format,
		"windows", windows, "prefetched", prefetched, "request_id", requestID)
}

// logSubtitlePrefetchSkip reports a kick that could not run at all. It is a
// separate function so the kick itself stays under the package's function-length
// limit.
func logSubtitlePrefetchSkip(reason string, opts StreamExtractOpts, requestID string) {
	slog.Debug("subtitle window prefetch skipped",
		"reason", reason, "input", opts.InputPath, "track", opts.TrackIndex, "request_id", requestID)
}

// subtitlePrefetchWriter is a sink for a prefetched window. The window capture
// in ServeExtractWithResult keeps the bytes; nothing is delivered to a client,
// so Write only reports success.
type subtitlePrefetchWriter struct {
	header http.Header
}

func (w *subtitlePrefetchWriter) Header() http.Header { return w.header }

func (w *subtitlePrefetchWriter) Write(p []byte) (int, error) { return len(p), nil }

func (w *subtitlePrefetchWriter) WriteHeader(int) {}
