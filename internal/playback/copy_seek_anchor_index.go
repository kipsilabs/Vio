package playback

import (
	"context"
	"math"
	"sort"
	"strings"
)

// CopySeekAnchorFromKeyframeIndex resolves the copy-video seek anchor from the
// container's keyframe index (Matroska Cues) instead of the ffmpeg probe. It
// returns the greatest declared keyframe at or before requested, which is the
// packet the demuxer would land on.
//
// ok is false when the index cannot answer: no keyframe at or below the
// request, a request exactly on a keyframe (Matroska pre-roll means the probe
// must observe the actual copied packet), or any read or parse failure. Every
// false result leaves the caller on the existing probe path unchanged.
func CopySeekAnchorFromKeyframeIndex(ctx context.Context, inputPath string, requested float64, segmentDuration int) (float64, int, bool) {
	inputPath = strings.TrimSpace(inputPath)
	if inputPath == "" || requested <= 0 || segmentDuration <= 0 {
		return 0, 0, false
	}
	index, err := loadCopyKeyframeIndex(ctx, TranscodeOpts{InputPath: inputPath})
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
