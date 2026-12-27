package playback

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/embeddedsub"
)

// scannedFixture is a Matroska file with two subtitle tracks, a SubRip
// English track and an ASS Japanese one, each holding one cue. Its Cues index
// every packet, so it reads like a release's own index.
const scannedFixture = "../scanner/testdata/subtitles.mkv"

func fixtureSource(t *testing.T) *IndexedSubtitleSource {
	t.Helper()
	indexedStarts.Lock()
	indexedStarts.values = map[indexedStartKey]time.Duration{}
	indexedStarts.Unlock()
	source := NewIndexedSubtitleSource(nil)
	source.probeStart = func(context.Context, string, string) (time.Duration, error) { return 0, nil }
	return source
}

func TestIndexedSubtitleSourceReadsWindowFromIndex(t *testing.T) {
	source := fixtureSource(t)
	in, err := source.Window(context.Background(), scannedFixture, EmbeddedSubtitleRef{
		MediaFileID: 1, Ordinal: 0, Codec: "subrip", Language: "eng",
	}, 0, time.Second)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if len(in.Packets) != 1 {
		t.Fatalf("packets = %d, want 1", len(in.Packets))
	}
	if got := in.Track.FFmpegCodec(); got != "subrip" {
		t.Fatalf("track codec = %q, want subrip", got)
	}
	if in.SourceStartTime != 0 {
		t.Fatalf("source start = %v, want 0", in.SourceStartTime)
	}
}

// A virtual release's catalog row usually carries the FFmpeg stream ordinal
// but no container track number. The source resolves it against the index's
// subtitle-track order, with the codec and language as the guard.
func TestIndexedSubtitleSourceResolvesOrdinalWithoutContainerTrackID(t *testing.T) {
	source := fixtureSource(t)
	in, err := source.Window(context.Background(), scannedFixture, EmbeddedSubtitleRef{
		MediaFileID: 1, Ordinal: 1, Codec: "ass", Language: "jpn",
	}, 0, time.Second)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if got := in.Track.FFmpegCodec(); got != "ass" {
		t.Fatalf("track codec = %q, want ass", got)
	}
}

func TestIndexedSubtitleSourcePrefersContainerTrackID(t *testing.T) {
	source := fixtureSource(t)
	in, err := source.Window(context.Background(), scannedFixture, EmbeddedSubtitleRef{
		MediaFileID: 1, ContainerTrackID: "4", Ordinal: 0, Codec: "ass",
	}, 0, time.Second)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if in.Track.Number != 4 {
		t.Fatalf("track number = %d, want 4", in.Track.Number)
	}
}

func TestIndexedSubtitleSourceRejectsAnotherCodec(t *testing.T) {
	source := fixtureSource(t)
	_, err := source.Window(context.Background(), scannedFixture, EmbeddedSubtitleRef{
		MediaFileID: 1, Ordinal: 0, Codec: "hdmv_pgs_subtitle",
	}, 0, time.Second)
	if !errors.Is(err, errIndexedTrackUnknown) {
		t.Fatalf("error = %v, want errIndexedTrackUnknown", err)
	}
}

func TestIndexedSubtitleSourceReadsWholeTrack(t *testing.T) {
	source := fixtureSource(t)
	in, err := source.WholeTrack(context.Background(), scannedFixture, EmbeddedSubtitleRef{
		MediaFileID: 1, Ordinal: 0, Codec: "subrip", Language: "eng",
	})
	if err != nil {
		t.Fatalf("whole track: %v", err)
	}
	if len(in.Packets) != 1 {
		t.Fatalf("packets = %d, want 1", len(in.Packets))
	}
}

func TestIndexedSubtitleSourceDoesNotKeepDemuxedCopies(t *testing.T) {
	source := fixtureSource(t)
	if _, err := source.DemuxCopy(context.Background(), scannedFixture, EmbeddedSubtitleRef{}); !errors.Is(err, errIndexedNoKeep) {
		t.Fatalf("DemuxCopy error = %v, want errIndexedNoKeep", err)
	}
	if err := source.KeepDemuxed(context.Background(), scannedFixture, EmbeddedSubtitleRef{}, DemuxCopy{}, 0, time.Time{}); !errors.Is(err, errIndexedNoKeep) {
		t.Fatalf("KeepDemuxed error = %v, want errIndexedNoKeep", err)
	}
}

// A window the index answered is converted once and kept as the last-good
// slice; a seek back inside it must not read the index again.
func TestServeExtractWindowsFromTheIndexCacheTheSlice(t *testing.T) {
	c, _ := newTestCache(t)
	c.SetEmbeddedSource(fixtureSource(t))
	var calls []StreamExtractOpts
	extract := func(ctx context.Context, opts StreamExtractOpts) error {
		calls = append(calls, opts)
		if opts.Packets == nil {
			return errors.New("window demuxed from the source")
		}
		_, err := io.WriteString(opts.Writer, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\ncue\n")
		return err
	}
	opts := StreamExtractOpts{
		InputPath:             scannedFixture,
		SourceCodec:           "subrip",
		Embedded:              &EmbeddedSubtitleRef{MediaFileID: 1, Ordinal: 0, Codec: "subrip", Language: "eng"},
		DurationSeconds:       1,
		WindowRequested:       true,
		DisableBackgroundWarm: true,
	}
	for range 2 {
		rec := serveText(t, c, opts, extract)
		if !strings.Contains(rec.Body.String(), "cue") {
			t.Fatalf("body = %q, want the converted cue", rec.Body.String())
		}
	}
	if len(calls) != 1 {
		t.Fatalf("extracts = %d, want 1 (the second request is a cache hit)", len(calls))
	}
	if calls[0].Packets == nil || calls[0].Packets.Track.Number != 3 {
		t.Fatalf("conversion input = %+v, want the index's track 3", calls[0].Packets)
	}
	if calls[0].InputPath != packetStreamInputPath {
		t.Fatalf("conversion input path = %q, want the packet pipe", calls[0].InputPath)
	}
}

// The probe runs once per file version: a window on a slow relay must not pay
// an ffprobe of the source every time the playhead crosses a window edge.
func TestIndexedStartTimeProbesOncePerVersion(t *testing.T) {
	idx := &embeddedsub.Index{Size: 1234, ModTime: time.Unix(1_700_000_000, 0)}
	probes := 0
	probe := func(context.Context, string, string) (time.Duration, error) {
		probes++
		return 1500 * time.Millisecond, nil
	}
	for range 3 {
		start, err := indexedStartTime(context.Background(), "ffmpeg", scannedFixture, idx, probe)
		if err != nil {
			t.Fatalf("start time: %v", err)
		}
		if start != 1500*time.Millisecond {
			t.Fatalf("start = %v, want 1.5s", start)
		}
	}
	if probes != 1 {
		t.Fatalf("probes = %d, want 1", probes)
	}
}
