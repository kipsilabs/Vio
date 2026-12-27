package playback

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Silo-Server/silo-server/internal/embeddedsub"
)

// indexedWholeSlowRead gives up a whole-track index read when its random
// reads average slower than this. A window costs only a handful of reads and
// stays on the index; a whole track reads every cue, so on storage that fetches
// a large chunk for each small read it can be slower than one sequential
// demux. Giving up there leaves the caller its existing FFmpeg fallback.
const indexedWholeSlowRead = 500 * time.Millisecond

// errIndexedNoKeep marks a source that reads the index but has nowhere to keep
// a demuxed track. SubtitleCache treats it as "demux the source instead".
var errIndexedNoKeep = errors.New("indexed subtitle source does not keep demuxed tracks")

// errIndexedTrackUnknown means the source index has no subtitle track matching
// the catalog row, so the caller must demux with FFmpeg as before.
var errIndexedTrackUnknown = errors.New("indexed subtitle track not found")

// IndexedSubtitleSource reads embedded subtitle packets through the media
// file's own index. FFmpeg has to read every byte of a window's span, so a
// 120 s window of a high-bitrate release is hundreds of megabytes; the index
// names the few subtitle blocks in that span, and they are kilobytes. It is
// the fallback when the deployment has no kept-track store (keptsub), whose
// local copies make repeat reads cheaper still.
type IndexedSubtitleSource struct {
	ffmpegPath func() string
	probeStart func(ctx context.Context, ffmpegPath, path string) (time.Duration, error)
}

// NewIndexedSubtitleSource returns an index-backed source. ffmpegPath names
// the configured FFmpeg binary; ffprobe beside it provides the source's start
// time. A nil or empty path falls back to ffprobe on PATH.
func NewIndexedSubtitleSource(ffmpegPath func() string) *IndexedSubtitleSource {
	if ffmpegPath == nil {
		ffmpegPath = func() string { return "" }
	}
	return &IndexedSubtitleSource{
		ffmpegPath: ffmpegPath,
		probeStart: SubtitleSourceStartTime,
	}
}

// WholeTrack reads the complete track through the index, for a client that
// asked for no window. Slow random reads fall back to the caller's demux.
func (s *IndexedSubtitleSource) WholeTrack(ctx context.Context, path string, ref EmbeddedSubtitleRef) (*SubtitlePacketInput, error) {
	return s.read(ctx, path, ref, embeddedsub.WholeFrom, embeddedsub.WholeTo, embeddedsub.DefaultMaxBytes, true)
}

// Window reads only the packets that can show in [from, to) on the playback
// timeline, which starts at the source's start time.
func (s *IndexedSubtitleSource) Window(ctx context.Context, path string, ref EmbeddedSubtitleRef, from, to time.Duration) (*SubtitlePacketInput, error) {
	if from == embeddedsub.WholeFrom && to == embeddedsub.WholeTo {
		return nil, errIndexedNoKeep
	}
	return s.read(ctx, path, ref, from, to, embeddedsub.WindowMaxBytes, false)
}

// DemuxCopy reports that this source has no kept copy to write. SubtitleCache
// then demuxes the source without one.
func (s *IndexedSubtitleSource) DemuxCopy(context.Context, string, EmbeddedSubtitleRef) (DemuxCopy, error) {
	return DemuxCopy{}, errIndexedNoKeep
}

// KeepDemuxed reports that this source has no kept copy to write.
func (s *IndexedSubtitleSource) KeepDemuxed(context.Context, string, EmbeddedSubtitleRef, DemuxCopy, int64, time.Time) error {
	return errIndexedNoKeep
}

func (s *IndexedSubtitleSource) read(ctx context.Context, path string, ref EmbeddedSubtitleRef, from, to time.Duration, maxBytes int64, slowRead bool) (*SubtitlePacketInput, error) {
	idx, err := subtitleIndexes.Index(ctx, path)
	if err != nil {
		return nil, err
	}
	track, err := IndexedSubtitleTrack(idx, ref)
	if err != nil {
		return nil, err
	}
	if track.Unsupported != "" {
		return nil, fmt.Errorf("%w: %s", errIndexedTrackUnknown, track.Unsupported)
	}
	start, err := indexedStartTime(ctx, s.ffmpegPath(), path, idx, s.probeStart)
	if err != nil {
		return nil, err
	}
	if from != embeddedsub.WholeFrom {
		from += start
	}
	if to != embeddedsub.WholeTo {
		to += start
	}
	opts := embeddedsub.ReadOptions{MaxBytes: maxBytes}
	if slowRead {
		opts.SlowRead = indexedWholeSlowRead
	}
	res, err := embeddedsub.ReadPackets(ctx, path, idx, track.Number, from, to, opts)
	if err != nil {
		return nil, err
	}
	return &SubtitlePacketInput{
		Index:           idx,
		Track:           track,
		Packets:         res.Packets,
		SourceStartTime: start,
	}, nil
}

// IndexedSubtitleTrack resolves the catalog row's track against the source
// index. The scanner records the container's track number when it probes the
// file; virtual rows commonly carry only the FFmpeg stream ordinal, which is
// the same position in the index's subtitle-track order. A codec and language
// check keeps a stale ordinal from selecting another language's track.
func IndexedSubtitleTrack(idx *embeddedsub.Index, ref EmbeddedSubtitleRef) (*embeddedsub.Track, error) {
	if number, err := strconv.ParseUint(strings.TrimSpace(ref.ContainerTrackID), 10, 64); err == nil && number > 0 {
		track, ok := idx.Track(number)
		if !ok {
			return nil, fmt.Errorf("%w: container track %d", errIndexedTrackUnknown, number)
		}
		if !indexedCodecMatches(track, ref.Codec) {
			return nil, fmt.Errorf("%w: container track %d is %s, want %s", errIndexedTrackUnknown, number, track.FFmpegCodec(), ref.Codec)
		}
		return track, nil
	}
	if ref.Ordinal >= 0 && ref.Ordinal < len(idx.Tracks) {
		track := &idx.Tracks[ref.Ordinal]
		if indexedCodecMatches(track, ref.Codec) && indexedLanguageMatches(track, ref.Language) {
			return track, nil
		}
	}
	var candidates []*embeddedsub.Track
	for i := range idx.Tracks {
		track := &idx.Tracks[i]
		if indexedCodecMatches(track, ref.Codec) && indexedLanguageMatches(track, ref.Language) {
			candidates = append(candidates, track)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	return nil, fmt.Errorf("%w: ordinal %d, language %q, codec %q", errIndexedTrackUnknown, ref.Ordinal, ref.Language, ref.Codec)
}

func indexedCodecMatches(track *embeddedsub.Track, codec string) bool {
	return SubtitleCodecFamilyV3(track.FFmpegCodec()) == SubtitleCodecFamilyV3(codec)
}

func indexedLanguageMatches(track *embeddedsub.Track, language string) bool {
	want := strings.ToLower(strings.TrimSpace(language))
	if want == "" {
		return true
	}
	have := strings.ToLower(strings.TrimSpace(track.LanguageBCP47))
	if have == "" {
		have = strings.ToLower(strings.TrimSpace(track.Language))
	}
	if have == "" {
		return true
	}
	want, _, _ = strings.Cut(want, "-")
	have, _, _ = strings.Cut(have, "-")
	// ISO 639-1 and 639-2 spellings share a prefix for the languages that
	// matter here (en/eng, fr/fre, de/ger).
	return want == have || strings.HasPrefix(want, have) || strings.HasPrefix(have, want)
}

type indexedStartKey struct {
	path  string
	size  int64
	mtime int64
}

var indexedStarts = struct {
	sync.Mutex
	values map[indexedStartKey]time.Duration
}{values: map[indexedStartKey]time.Duration{}}

// indexedStartTime probes the source's start time once per file version. The
// playback timeline begins at zero while the index's packet times are on the
// container's timeline, so every window bound shifts by this value.
func indexedStartTime(ctx context.Context, ffmpegPath, path string, idx *embeddedsub.Index, probe func(context.Context, string, string) (time.Duration, error)) (time.Duration, error) {
	key := indexedStartKey{path: path, size: idx.Size, mtime: idx.ModTime.UnixNano()}
	indexedStarts.Lock()
	if start, ok := indexedStarts.values[key]; ok {
		indexedStarts.Unlock()
		return start, nil
	}
	indexedStarts.Unlock()

	if probe == nil {
		probe = SubtitleSourceStartTime
	}
	start, err := probe(ctx, ffmpegPath, path)
	if err != nil {
		return 0, err
	}
	indexedStarts.Lock()
	if len(indexedStarts.values) >= 256 {
		clear(indexedStarts.values)
	}
	indexedStarts.values[key] = start
	indexedStarts.Unlock()
	return start, nil
}
