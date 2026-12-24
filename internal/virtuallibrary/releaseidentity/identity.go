// Package release owns Vio's canonical release identity: one normalization and
// one size comparison shared by the resolver, the AltMount classifier, catalog
// persistence, probe evidence, and playback.
package releaseidentity

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

// IdentityVersion is the schema version of canonical release identity. Bump it
// when normalization changes so persisted rows can be migrated and aliases
// retained rather than silently re-keyed.
const IdentityVersion = 1

const sizeBucketBytes = int64(2 << 30) // 2 GiB rounded bucket

var (
	nonAlnumPattern = regexp.MustCompile(`[^a-z0-9]+`)
	// separator pattern used before token canonicalization. Release names use
	// dots, spaces, underscores, dashes and brackets as separators.
	separatorPattern = regexp.MustCompile(`[^a-z0-9]+`)
	extensions       = []string{".mkv", ".mp4", ".avi", ".ts", ".m2ts", ".mov", ".webm", ".nzb", ".nzbz"}
)

// CanonicalName normalizes a release name to a comparable identity.
//
// Formatting-only variations collapse to the same key (dots/spaces/dashes,
// case, extensions) and common codec spelling variants collapse to one token
// (h.264/x264/.264/avc -> h264, h.265/x265/.265/hevc -> hevc). Release group,
// edition, source, resolution, HDR/DV, audio and language tokens remain
// significant so different releases stay distinct.
func CanonicalName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	if idx := strings.IndexAny(value, "?#"); idx != -1 {
		value = value[:idx]
	}
	for _, ext := range extensions {
		value = strings.TrimSuffix(value, ext)
	}
	tokens := separatorPattern.Split(value, -1)
	out := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if token == "" {
			continue
		}
		if (token == "h" || token == "x") && i+1 < len(tokens) {
			switch tokens[i+1] {
			case "264":
				out = append(out, "h264")
				i++
				continue
			case "265":
				out = append(out, "hevc")
				i++
				continue
			}
		}
		switch token {
		case "h264", "x264", "avc", "264":
			token = "h264"
		case "h265", "x265", "hevc", "265":
			token = "hevc"
		case "dovi":
			token = "dv"
		}
		out = append(out, token)
	}
	return strings.Join(out, "")
}

// SizeBucket rounds a declared byte size to a canonical bucket so rounded
// provider sizes and small re-list drift compare as one release. Zero means
// unknown.
func SizeBucket(size int64) int64 {
	if size <= 0 {
		return 0
	}
	if size < sizeBucketBytes {
		// Small/unit-test sizes keep exact identity; media releases are large
		// enough for the coarse bucket to absorb provider rounding drift.
		return size
	}
	return ((size + sizeBucketBytes/2) / sizeBucketBytes) * sizeBucketBytes
}

// sizeDrift is the tolerated relative size difference for one release.
// Provider display sizes are rounded (decimal GB) and a re-list can report a
// slightly different byte count, so a 10% drift is treated as the same file.
const sizeDrift = 0.10

// SizesAgree reports whether two sizes describe one release. Unknown size on
// either side is neutral; known sizes must share the canonical bucket or fall
// within the tolerated relative drift (so a value near a bucket boundary does
// not split one release across two buckets).
func SizesAgree(a, b int64) bool {
	if a <= 0 || b <= 0 {
		return true
	}
	if SizeBucket(a) == SizeBucket(b) {
		return true
	}
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	largest := a
	if b > largest {
		largest = b
	}
	return float64(diff)/float64(largest) <= sizeDrift
}

// CanonicalKey is the cross-indexer release identity: canonical name plus
// canonical size bucket. Empty name yields empty key.
func CanonicalKey(name string, size int64) string {
	key := CanonicalName(name)
	if key == "" {
		return ""
	}
	if size <= 0 {
		return key
	}
	return key + "\x00" + strconv.FormatInt(SizeBucket(size), 10)
}

// KeyForSize returns the key with the exact size string, useful for logs and
// aliases where bucket collisions need to stay visible.
func KeyForSize(name string, size int64) string {
	key := CanonicalName(name)
	if key == "" {
		return ""
	}
	if size <= 0 {
		return key
	}
	return key + "\x00" + strconv.FormatInt(size, 10)
}

// ReleaseKey normalizes a filename or release title with badge cleanup left to
// the caller where provider-specific decoration exists.
func ReleaseKey(value string) string {
	if value == "" {
		return ""
	}
	// path.Base so /complete/TV/Release.nzb and Release.nzb agree.
	base := path.Base(strings.TrimSpace(value))
	if base == "." || base == "/" {
		base = value
	}
	return CanonicalName(base)
}

// CleanPattern is kept for callers that need the historical alphanumeric-only
// collapse after token normalization.
func CleanPattern(value string) string {
	return nonAlnumPattern.ReplaceAllString(value, "")
}
