package handlers

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

// virtualVariantEvidence is the probed inventory persisted by canonical release
// + variant. It carries the planner-grade video/audio/subtitle tracks so fast
// metadata menus keep working after a row is replaced or a result id rotates.
type virtualVariantEvidence struct {
	VideoTracks    []models.VideoTrack    `json:"video_tracks,omitempty"`
	AudioTracks    []models.AudioTrack    `json:"audio_tracks,omitempty"`
	SubtitleTracks []models.SubtitleTrack `json:"subtitle_tracks,omitempty"`
	Resolution     string                 `json:"resolution,omitempty"`
	CodecVideo     string                 `json:"codec_video,omitempty"`
	CodecAudio     string                 `json:"codec_audio,omitempty"`
	Container      string                 `json:"container,omitempty"`
	HDR            bool                   `json:"hdr,omitempty"`
	Bitrate        int                    `json:"bitrate,omitempty"`
	Duration       int                    `json:"duration,omitempty"`
	ProbedAt       time.Time              `json:"probed_at"`
}

func virtualEvidenceVariant(args models.VirtualFilePersistArgs) string {
	for _, candidate := range []string{args.AdoptPath, args.ExpectedFilePath} {
		if id := virtualResultCandidateID(candidate); id != "" {
			return id
		}
	}
	return strings.TrimSpace(args.ExpectedFilePath)
}

func (h *PlaybackHandler) recordVirtualReleaseEvidence(args models.VirtualFilePersistArgs) {
	if h == nil || h.VirtualReleaseEvidenceRecord == nil {
		return
	}
	name := strings.TrimSpace(args.ExpectedProviderReleaseName)
	if name == "" {
		return
	}
	ev := virtualVariantEvidence{
		Resolution: args.Resolution, CodecVideo: args.CodecVideo, CodecAudio: args.CodecAudio,
		Container: args.Container, HDR: args.HDR, Bitrate: args.Bitrate, Duration: args.Duration,
		ProbedAt: time.Now().UTC(),
	}
	if len(args.VideoTracks) > 0 {
		_ = json.Unmarshal(args.VideoTracks, &ev.VideoTracks)
	}
	if len(args.AudioTracks) > 0 {
		_ = json.Unmarshal(args.AudioTracks, &ev.AudioTracks)
	}
	if len(args.SubtitleTracks) > 0 {
		_ = json.Unmarshal(args.SubtitleTracks, &ev.SubtitleTracks)
	}
	payload, err := json.Marshal(ev)
	if err != nil || len(payload) == 0 {
		return
	}
	h.VirtualReleaseEvidenceRecord(context.Background(), name, args.ExpectedProviderReleaseSize, virtualEvidenceVariant(args), payload)
}

func (h *PlaybackHandler) applyVirtualReleaseEvidence(ctx context.Context, row *models.MediaFile, cand VirtualPlaybackStream) bool {
	if h == nil || h.VirtualReleaseEvidenceLookup == nil || row == nil {
		return false
	}
	if row.ProbeUpdatedAt != nil && virtualRowCarriesProbeInventory(row) {
		return false
	}
	name := strings.TrimSpace(cand.ProviderReleaseName)
	if name == "" {
		name = strings.TrimSpace(row.ProviderReleaseName)
	}
	if name == "" {
		return false
	}
	size := cand.FileSize
	if size <= 0 {
		size = row.ProviderReleaseSize
	}
	variant := virtualResultCandidateID(cand.URI)
	if variant == "" {
		variant = virtualResultCandidateID(row.FilePath)
	}
	payload := h.VirtualReleaseEvidenceLookup(name, size, variant)
	if len(payload) == 0 {
		return false
	}
	var ev virtualVariantEvidence
	if err := json.Unmarshal(payload, &ev); err != nil {
		return false
	}
	if len(ev.VideoTracks) == 0 && len(ev.AudioTracks) == 0 && len(ev.SubtitleTracks) == 0 && ev.Resolution == "" {
		return false
	}
	if len(ev.VideoTracks) > 0 {
		row.VideoTracks = ev.VideoTracks
	}
	if len(ev.AudioTracks) > 0 {
		row.AudioTracks = ev.AudioTracks
	}
	if len(ev.SubtitleTracks) > 0 {
		row.SubtitleTracks = ev.SubtitleTracks
	}
	if ev.Resolution != "" {
		row.Resolution = ev.Resolution
	}
	if ev.CodecVideo != "" {
		row.CodecVideo = ev.CodecVideo
	}
	if ev.CodecAudio != "" {
		row.CodecAudio = ev.CodecAudio
	}
	if ev.Container != "" {
		row.Container = ev.Container
	}
	if ev.HDR {
		row.HDR = true
	}
	if ev.Bitrate > 0 {
		row.Bitrate = ev.Bitrate
	}
	if ev.Duration > 0 {
		row.Duration = ev.Duration
	}
	probedAt := ev.ProbedAt
	if probedAt.IsZero() {
		probedAt = time.Now().UTC()
	}
	row.ProbeUpdatedAt = &probedAt
	row.ProbeSource = "virtual"
	return true
}
