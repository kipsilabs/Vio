package scanner

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

// ErrVirtualProbeNoTracks reports that ffprobe exited successfully against a
// virtual source but described no audio and no video stream. Remote relays can
// return a parseable but empty stream table when the analysis window is too
// short; treating that as success stamps a never-probed row with ProbeSource and
// a fresh ProbeUpdatedAt, so the row looks probed while carrying empty track
// arrays. A real virtual source always carries at least one stream, so a
// fully-empty result is inconclusive and must surface as a failure.
var ErrVirtualProbeNoTracks = errors.New("virtual probe returned no audio or video streams")

// ErrVirtualProbePartial reports that ffprobe exited successfully against a
// virtual source but enumerated only part of its track table. A relay that
// serves a partial byte range, an analysis budget that lapses, or an early
// return can leave ffprobe with a parseable stream list that is missing whole
// stream kinds.
var ErrVirtualProbePartial = errors.New("virtual probe returned an incomplete stream enumeration")

// virtualProbeEnumerationPartial reports whether a successful ffprobe result
// enumerated only part of a virtual source's streams. A video-only result is a
// partial read only when expectAudio says the item carries audio; a genuinely
// video-only source is a complete answer. Enumerated tracks must carry a real
// container stream index; ffprobe numbers every stream it sees, so a track
// without one (index < 0) did not come from the container's stream table.
func virtualProbeEnumerationPartial(probe *ProbeData, expectAudio bool) bool {
	if probe == nil {
		return false
	}
	if expectAudio && len(probe.VideoTracks) > 0 && len(probe.AudioTracks) == 0 {
		return true
	}
	for _, track := range probe.AudioTracks {
		if track.Index < 0 {
			return true
		}
	}
	for _, track := range probe.SubtitleTracks {
		if track.Index < 0 {
			return true
		}
	}
	return false
}

// virtualFastProbeUsable reports whether a fast preprobe result can stand in
// for the full metadata probe: a non-empty stream table, both format-level
// identity fields, and a complete enumeration.
func virtualFastProbeUsable(probe *ProbeData, expectAudio bool) bool {
	if probe == nil {
		return false
	}
	if len(probe.VideoTracks) == 0 && len(probe.AudioTracks) == 0 {
		return false
	}
	if probe.Duration <= 0 || probe.FormatSize <= 0 {
		return false
	}
	return !virtualProbeEnumerationPartial(probe, expectAudio)
}

// probeVirtualSourceFastFirst runs the version-candidate preprobe argv first
// and escalates to the full metadata probe when its result cannot support the
// identity and completeness gates.
func probeVirtualSourceFastFirst(ctx context.Context, ffprobePath, sourceURL string, file *models.MediaFile) (*ProbeData, error) {
	fast, fastErr := probeFileFast(ctx, ffprobePath, sourceURL)
	if fastErr == nil && virtualFastProbeUsable(fast, virtualSourceExpectsAudio(file)) {
		return fast, nil
	}
	if ctx.Err() != nil {
		if fastErr != nil {
			return nil, fastErr
		}
		return fast, nil
	}
	slog.DebugContext(ctx, "scanner: virtual fast preprobe escalated to the full metadata probe",
		"component", "scanner", "file_id", file.ID, "error", fastErr)
	return ProbeFile(ctx, ffprobePath, sourceURL)
}

// ProbeVirtualSource probes a virtual (plugin-provided) stream for playback
// metadata without letting the provider's signed URL replace the canonical
// virtual URI on the resulting row.
func ProbeVirtualSource(
	ctx context.Context,
	ffprobePath, ffmpegPath, sourceURL string,
	file *models.MediaFile,
	dvStripProbe func(context.Context, string) bool,
) (*models.MediaFile, error) {
	if file == nil {
		return nil, nil
	}
	probe, err := probeVirtualSourceFastFirst(ctx, ffprobePath, sourceURL, file)
	if err != nil {
		return file, err
	}
	if probe == nil || (len(probe.AudioTracks) == 0 && len(probe.VideoTracks) == 0) {
		return file, ErrVirtualProbeNoTracks
	}
	if virtualProbeEnumerationPartial(probe, virtualSourceExpectsAudio(file)) {
		return file, ErrVirtualProbePartial
	}
	updated := *file
	applyProbeData(&updated, probe, "virtual")
	updated.ProbedFormatSize = probe.FormatSize
	updated.FilePath = file.FilePath
	if needsCopySafetyProbe(&updated) {
		scanCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		multi, scanErr := DetectMultiplePPSH264(scanCtx, ffmpegPath, sourceURL)
		cancel()
		if scanErr != nil {
			updated = *fileWithCopySafety(&updated, nil, true)
		} else {
			updated = *fileWithMultiplePPS(&updated, multi)
		}
	}
	if dvStripProbe != nil && len(updated.VideoTracks) > 0 {
		track := updated.VideoTracks[0]
		if track.DVProfile == 7 || track.DVProfile == 8 {
			value := dvStripProbe(ctx, sourceURL)
			tracks := append([]models.VideoTrack(nil), updated.VideoTracks...)
			tracks[0].DVRPUStrippable = &value
			updated.VideoTracks = tracks
		}
	}
	return &updated, nil
}
