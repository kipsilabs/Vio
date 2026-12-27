package scanner

// ResolutionLabel converts video dimensions to the standard resolution label
// stored on media_files.resolution. Uses upper-bound bucketing checking both
// width and height, handling ultra-wide and non-standard aspect ratios.
//
//nolint:goconst // resolution vocabulary
func ResolutionLabel(width, height int) string {
	switch {
	case width <= 0 && height <= 0:
		return ""
	case width <= 854 && height <= 480:
		return "480p"
	case width <= 1280 && height <= 962:
		return "720p"
	case width <= 2560 && height <= 1440:
		return "1080p"
	case width <= 4096 && height <= 3072:
		return "2160p"
	case width <= 8192 && height <= 6144:
		return "4320p"
	default:
		return "2160p"
	}
}
