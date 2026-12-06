package playback

import (
	"context"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Silo-Server/silo-server/internal/playback/keyframes"
)

const (
	// copyKeyframeIndexTTL bounds a source's cached container index. The
	// index is a property of the release bytes, not of the relay token used
	// to reach them, so it is keyed by the stable virtual source identity and
	// survives a relay restart for the same session.
	copyKeyframeIndexTTL = 10 * time.Minute
	// copyKeyframeIndexMax bounds the cache. An index is one float per
	// keyframe, so entries are small and the working set is the handful of
	// titles being played.
	copyKeyframeIndexMax = 64
)

type copyKeyframeIndexEntry struct {
	index    keyframes.Index
	storedAt time.Time
}

var (
	copyKeyframeIndexes = struct {
		sync.Mutex
		entries map[string]copyKeyframeIndexEntry
	}{entries: make(map[string]copyKeyframeIndexEntry)}
	copyKeyframeIndexGroup singleflight.Group
)

func copyKeyframeIndexCacheGet(key string) (keyframes.Index, bool) {
	copyKeyframeIndexes.Lock()
	defer copyKeyframeIndexes.Unlock()
	entry, ok := copyKeyframeIndexes.entries[key]
	if !ok || time.Since(entry.storedAt) > copyKeyframeIndexTTL {
		delete(copyKeyframeIndexes.entries, key)
		return keyframes.Index{}, false
	}
	return entry.index, true
}

func copyKeyframeIndexCachePut(key string, index keyframes.Index) {
	copyKeyframeIndexes.Lock()
	defer copyKeyframeIndexes.Unlock()
	if len(copyKeyframeIndexes.entries) >= copyKeyframeIndexMax {
		var oldestKey string
		var oldest time.Time
		for candidate, entry := range copyKeyframeIndexes.entries {
			if oldestKey == "" || entry.storedAt.Before(oldest) {
				oldestKey, oldest = candidate, entry.storedAt
			}
		}
		delete(copyKeyframeIndexes.entries, oldestKey)
	}
	copyKeyframeIndexes.entries[key] = copyKeyframeIndexEntry{index: index, storedAt: time.Now()}
}

// loadCopyKeyframeIndexBySource reads a source's index or returns the cached
// one for the same stable virtual identity. Concurrent reads for one source
// coalesce, so a session start and its first seek share one provider read.
func loadCopyKeyframeIndexBySource(ctx context.Context, inputPath, sourceIdentity string) (keyframes.Index, error) {
	key := strings.TrimSpace(sourceIdentity)
	if key == "" {
		key = strings.TrimSpace(inputPath)
	}
	if index, ok := copyKeyframeIndexCacheGet(key); ok {
		return index, nil
	}
	started := time.Now()
	value, err, _ := copyKeyframeIndexGroup.Do(key, func() (any, error) {
		if index, ok := copyKeyframeIndexCacheGet(key); ok {
			return index, nil
		}
		index, readErr := loadCopyKeyframeIndex(ctx, TranscodeOpts{InputPath: strings.TrimSpace(inputPath)})
		if readErr != nil {
			return keyframes.Index{}, readErr
		}
		copyKeyframeIndexCachePut(key, index)
		return index, nil
	})
	if err != nil {
		slog.WarnContext(ctx, "copy keyframe index load failed", "component", "playback",
			"key", key, "elapsed_ms", time.Since(started).Milliseconds(), "error", err)
		return keyframes.Index{}, err
	}
	index, _ := value.(keyframes.Index)
	slog.InfoContext(ctx, "copy keyframe index ready", "component", "playback",
		"key", key, "keyframes", len(index.Keyframes), "elapsed_ms", time.Since(started).Milliseconds())
	return index, nil
}

// PrewarmCopyKeyframeIndex reads a source's container keyframe index in the
// background so a seek shortly after playback starts does not pay the first
// read. It is best-effort: the index is cached under the stable source
// identity when it succeeds, and every failure leaves the seek on its existing
// probe fallback.
func PrewarmCopyKeyframeIndex(inputPath, sourceIdentity string) {
	if strings.TrimSpace(inputPath) == "" || strings.TrimSpace(sourceIdentity) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), httpKeyframeTimeout)
		defer cancel()
		_, _ = loadCopyKeyframeIndexBySource(ctx, inputPath, sourceIdentity)
	}()
}

// CopySeekAnchorFromKeyframeIndex resolves the copy-video seek anchor from the
// container's keyframe index (Matroska Cues) instead of the ffmpeg probe. It
// returns the greatest declared keyframe at or before requested, which is the
// packet the demuxer would land on.
//
// ok is false when the index cannot answer: no keyframe at or below the
// request, a request exactly on a keyframe (Matroska pre-roll means the probe
// must observe the actual copied packet), or any read or parse failure. Every
// false result leaves the caller on the existing probe path unchanged.
func CopySeekAnchorFromKeyframeIndex(ctx context.Context, inputPath, sourceIdentity string, requested float64, segmentDuration int) (float64, int, bool) {
	inputPath = strings.TrimSpace(inputPath)
	if inputPath == "" || requested <= 0 || segmentDuration <= 0 {
		return 0, 0, false
	}
	index, err := loadCopyKeyframeIndexBySource(ctx, inputPath, sourceIdentity)
	if err != nil || len(index.Keyframes) == 0 {
		return 0, 0, false
	}
	anchor, ok := copyKeyframeAtOrBefore(index.Keyframes, requested)
	if !ok {
		return 0, 0, false
	}
	return anchor, int(anchor / float64(segmentDuration)), true
}

// copyKeyframeAtOrBefore returns the greatest keyframe strictly before
// requested. A request exactly on a keyframe is refused so the probe observes
// the pre-roll packet, matching the resolved-anchor cache rule.
func copyKeyframeAtOrBefore(keyframes []float64, requested float64) (float64, bool) {
	i := sort.Search(len(keyframes), func(i int) bool { return keyframes[i] >= requested })
	if i < len(keyframes) && math.Abs(keyframes[i]-requested) < 1e-6 {
		return 0, false
	}
	if i == 0 {
		return 0, false
	}
	return keyframes[i-1], true
}
