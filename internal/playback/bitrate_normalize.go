package playback

// NormalizeBitrateKbps converts legacy bps values stored in media_files.bitrate
// (> 10_000_000) to kbps while passing kbps values through unchanged.
func NormalizeBitrateKbps(value int) int {
	if value > 10_000_000 {
		return value / 1000
	}
	return value
}
