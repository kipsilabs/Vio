package catalog

import (
	"fmt"
	"path/filepath"
	"strings"
)

// versionDisplayName builds the human-readable label a client shows for one
// file version. It prefers the release identity the scanner parsed, then the
// provider/edition label, then a real file name, appending only the quality
// facets the chosen label does not already carry so duplicate-looking rows
// (several 4K releases of one item) stay distinguishable. It is display-only;
// file_id remains the identity.
func versionDisplayName(releaseName, editionRaw, fileName, resolution, codecVideo, codecAudio string, hdr bool, fileSize int64) string {
	base := strings.TrimSpace(releaseName)
	if base == "" {
		base = strings.TrimSpace(editionRaw)
	}
	if base == "" {
		base = readableVersionFileName(fileName)
	}

	parts := make([]string, 0, 3)
	if base != "" {
		parts = append(parts, base)
	}

	facets := make([]string, 0, 4)
	if resolution = strings.TrimSpace(resolution); resolution != "" && !containsFold(base, resolution) {
		facets = append(facets, resolution)
	}
	if hdr && !containsFold(base, "hdr") && !containsFold(base, "dolby vision") && !strings.Contains(strings.ToLower(base), " dv ") {
		facets = append(facets, "HDR")
	}
	if codecVideo = strings.TrimSpace(codecVideo); codecVideo != "" && !containsFold(base, codecVideo) {
		facets = append(facets, strings.ToUpper(codecVideo))
	}
	if codecAudio = strings.TrimSpace(codecAudio); codecAudio != "" && !containsFold(base, codecAudio) {
		facets = append(facets, strings.ToUpper(codecAudio))
	}
	if len(facets) > 0 {
		parts = append(parts, strings.Join(facets, " "))
	}
	if fileSize > 0 && !containsSizeToken(base) {
		parts = append(parts, formatVersionSize(fileSize))
	}
	return strings.Join(parts, " · ")
}

// readableVersionFileName returns name without its extension when it is a real
// file name. A virtual candidate's name is the basename of its virtual URI
// (<id>?result=<hash>), which is an opaque identifier, not a label; those rows
// rely on the release, edition, or quality fallback instead.
func readableVersionFileName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.HasPrefix(strings.ToLower(name), "virtual://") || strings.Contains(name, "?result=") {
		return ""
	}
	if ext := filepath.Ext(name); ext != "" && len(ext) <= 6 {
		name = strings.TrimSuffix(name, ext)
	}
	return strings.TrimSpace(name)
}

func containsFold(s, sub string) bool {
	sub = strings.TrimSpace(sub)
	return sub != "" && strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func containsSizeToken(s string) bool {
	lower := strings.ToLower(s)
	for _, unit := range []string{" tb", " gb", " gib", " mb", " mib"} {
		if strings.Contains(lower, unit) {
			return true
		}
	}
	return false
}

func formatVersionSize(bytes int64) string {
	const (
		gib = 1024 * 1024 * 1024
		mib = 1024 * 1024
	)
	switch {
	case bytes >= gib:
		return fmt.Sprintf("%.1f GB", float64(bytes)/gib)
	case bytes >= mib:
		return fmt.Sprintf("%.0f MB", float64(bytes)/mib)
	default:
		return fmt.Sprintf("%d KB", bytes/1024)
	}
}
