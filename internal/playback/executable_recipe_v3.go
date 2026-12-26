package playback

import (
	"slices"

	"github.com/Silo-Server/silo-server/internal/tonemap"
)

// ExecutableRecipeV3 is the frozen operational half of a protocol-v3 plan.
// PlanV3 describes the client-visible route identity; these fields are the
// additional inputs needed to open another transport for that same route.
// Keeping them with the durable attempt prevents seek reanchoring from
// reverse-engineering execution details from presentation fields or mutable
// planner inputs.
type ExecutableRecipeV3 struct {
	Version        int        `json:"version"`
	PlanID         string     `json:"plan_id"`
	PlayMethod     PlayMethod `json:"play_method"`
	TranscodeAudio bool       `json:"transcode_audio"`
	// RemuxResumeLeadingPictureDrop is best effort, so a binary that predates
	// it may ignore it without a recipe version change.
	RemuxResumeLeadingPictureDrop bool   `json:"remux_resume_leading_picture_drop,omitempty"`
	TargetVideoCodec              string `json:"target_video_codec,omitempty"`
	TargetAudioCodec              string `json:"target_audio_codec,omitempty"`
	TargetAudioChannels           int    `json:"target_audio_channels,omitempty"`
	TargetAudioBitrateKbps        int    `json:"target_audio_bitrate_kbps,omitempty"`
	TargetResolution              string `json:"target_resolution,omitempty"`
	TargetBitrateKbps             int    `json:"target_bitrate_kbps,omitempty"`
	// SourceFrameRate and SourceHeight keep a rebuilt transcode's GOP aligned
	// with the real source cadence and let the filter chain detect a no-op
	// scale. Zero is the historical 30 fps / unknown-height behavior.
	SourceFrameRate     float64 `json:"source_frame_rate,omitempty"`
	SourceHeight        int     `json:"source_height,omitempty"`
	SourceVideoCodec    string  `json:"source_video_codec,omitempty"`
	SourceVideoProfile  string  `json:"source_video_profile,omitempty"`
	SourceVideoBitDepth int     `json:"source_video_bit_depth,omitempty"`
	// SourceVideoWidth and SourceVideoHeight are the catalog's coded size.
	// They freeze the source facts a rebuilt transcode needs to pin a
	// hardware encoder's output size, so an initial execution and a thawed
	// re-execution of one session build the same FFmpeg graph.
	SourceVideoWidth            int                    `json:"source_video_width,omitempty"`
	SourceVideoHeight           int                    `json:"source_video_height,omitempty"`
	SourceFrameRate             float64                `json:"source_frame_rate,omitempty"`
	TranscodePreset             string                 `json:"transcode_preset,omitempty"`
	SourceAudioChannels         int                    `json:"source_audio_channels,omitempty"`
	SoftwareVideoDecode         bool                   `json:"software_video_decode,omitempty"`
	SourceDurationSeconds       float64                `json:"source_duration_seconds,omitempty"`
	ToneMapPolicy               tonemap.Policy         `json:"tone_map_policy,omitempty"`
	ToneMapMode                 tonemap.Mode           `json:"tone_map_mode,omitempty"`
	ToneMapSourceKind           tonemap.SourceKind     `json:"tone_map_source_kind,omitempty"`
	ToneMapRecipeVersion        string                 `json:"tone_map_recipe_version,omitempty"`
	ToneMapPreflightRequired    bool                   `json:"tone_map_preflight_required,omitempty"`
	ToneMapSourceRevision       tonemap.SourceRevision `json:"tone_map_source_revision,omitzero"`
	ToneMapDVConfigPresent      bool                   `json:"tone_map_dv_config_present,omitempty"`
	ToneMapDVBLCompatIDPresent  bool                   `json:"tone_map_dv_bl_compat_id_present,omitempty"`
	ToneMapDVBLPresent          bool                   `json:"tone_map_dv_bl_present,omitempty"`
	ToneMapDVRPUPresent         bool                   `json:"tone_map_dv_rpu_present,omitempty"`
	SubtitleTrackIndex          int                    `json:"subtitle_track_index"`
	SubtitleTransportTrackIndex int                    `json:"subtitle_transport_track_index"`
	SubtitleBurnIn              bool                   `json:"subtitle_burn_in"`
	SubtitleCodec               string                 `json:"subtitle_codec,omitempty"`
	// SubtitleSource pins which sidecar inventory segment SubtitleTrackIndex
	// pointed into when the plan was accepted, and the identity fields below
	// pin the exact entry. The combined index space (externals, then embedded,
	// then downloaded) shifts when any segment grows or shrinks; a seek
	// reanchor must detect that drift and fail rather than silently resolve
	// the frozen index to a different artifact.
	SubtitleSource       string `json:"subtitle_source,omitempty"`
	ExternalSubtitlePath string `json:"external_subtitle_path,omitempty"`
	EmbeddedStreamIndex  int    `json:"embedded_stream_index,omitempty"`
	DownloadedSubtitleID int    `json:"downloaded_subtitle_id,omitempty"`
	// SubtitleRendition emits the selected subtitle as the transcode's HLS
	// subtitle rendition. It needs version 4 so a binary that predates it
	// rejects the recipe instead of reopening the transport without one.
	SubtitleRendition       bool                     `json:"subtitle_rendition,omitempty"`
	SubtitleRenditionTracks []SubtitleRenditionTrack `json:"subtitle_rendition_tracks,omitempty"`
	SubtitleRenditionSource SubtitleRenditionSource  `json:"subtitle_rendition_source,omitzero"`
	CopyVideoMPEGTS         bool                     `json:"copy_video_mpegts,omitempty"`
}

const (
	executableRecipeVersionLegacyV3            = 1
	executableRecipeVersionV3                  = 2
	executableRecipeVersionSourceAudioV3       = 3
	executableRecipeVersionSubtitleRenditionV3 = 4
	executableRecipeVersionCopyMPEGTSV3        = 5
)

// FreezeExecutableRecipeV3 captures the byte-affecting facts from a planner result.
func FreezeExecutableRecipeV3(result PlannerResultV3) ExecutableRecipeV3 {
	planID := ""
	if result.Plan != nil {
		planID = result.Plan.PlanID
	}
	sourceMetadata := SourceExecutionMetadataV3{}
	if result.FrozenSourceMetadata != nil {
		sourceMetadata = *result.FrozenSourceMetadata
	}
	recipe := ExecutableRecipeV3{
		Version:                       executableRecipeVersionLegacyV3,
		PlanID:                        planID,
		PlayMethod:                    result.PlayMethod,
		TranscodeAudio:                result.TranscodeAudio,
		RemuxResumeLeadingPictureDrop: result.RemuxResumeLeadingPictureDrop,
		TargetVideoCodec:              result.TargetVideoCodec,
		TargetAudioCodec:              result.TargetAudioCodec,
		TargetAudioChannels:           result.TargetAudioChannels,
		TargetAudioBitrateKbps:        result.TargetAudioBitrateKbps,
		TargetResolution:              result.TargetResolution,
		TargetBitrateKbps:             result.TargetBitrateKbps,
		TranscodePreset:               result.TranscodePreset,
		SourceVideoCodec:              sourceMetadata.VideoCodec,
		SourceVideoProfile:            sourceMetadata.VideoProfile,
		SourceVideoBitDepth:           sourceMetadata.VideoBitDepth,
		SourceVideoWidth:              sourceMetadata.VideoWidth,
		SourceVideoHeight:             sourceMetadata.VideoHeight,
		SourceFrameRate:               sourceMetadata.VideoFrameRate,
		SourceAudioChannels:           result.SourceAudioChannels,
		SoftwareVideoDecode:           sourceMetadata.SoftwareVideoDecode,
		SourceDurationSeconds:         sourceMetadata.DurationSeconds,
		ToneMapPolicy:                 result.ToneMapPolicy,
		ToneMapMode:                   result.ToneMapMode,
		ToneMapSourceKind:             result.ToneMapSourceKind,
		ToneMapRecipeVersion:          result.ToneMapRecipeVersion,
		ToneMapPreflightRequired:      result.ToneMapPreflightRequired,
		ToneMapSourceRevision:         result.ToneMapSourceRevision,
		ToneMapDVConfigPresent:        sourceMetadata.ToneMapDVConfigPresent,
		ToneMapDVBLCompatIDPresent:    sourceMetadata.ToneMapDVBLCompatIDPresent,
		ToneMapDVBLPresent:            sourceMetadata.ToneMapDVBLPresent,
		ToneMapDVRPUPresent:           sourceMetadata.ToneMapDVRPUPresent,
		SubtitleTrackIndex:            result.SubtitleTrackIndex,
		SubtitleTransportTrackIndex:   result.SubtitleTransportTrackIndex,
		SubtitleBurnIn:                result.SubtitleBurnIn,
		SubtitleCodec:                 result.SubtitleCodec,
		DownloadedSubtitleID:          result.DownloadedSubtitleID,
		SubtitleRendition:             result.SubtitleRendition,
		SubtitleRenditionTracks:       slices.Clone(result.SubtitleRenditionTracks),
		SubtitleRenditionSource:       result.SubtitleRenditionSource,
		CopyVideoMPEGTS:               result.Plan != nil && result.Plan.EffectiveRecipe.SegmentContainer == SegmentContainerMPEGTSV3,
	}
	if recipe.hasVersion2Fields() {
		recipe.Version = executableRecipeVersionV3
	}
	if recipe.hasVersion3Fields() {
		recipe.Version = executableRecipeVersionSourceAudioV3
	}
	if recipe.hasVersion4Fields() {
		recipe.Version = executableRecipeVersionSubtitleRenditionV3
	}
	if recipe.CopyVideoMPEGTS {
		recipe.Version = executableRecipeVersionCopyMPEGTSV3
	}
	return recipe
}

func (r ExecutableRecipeV3) hasVersion2Fields() bool {
	return r.ToneMapPolicy != "" ||
		r.ToneMapMode != "" ||
		r.ToneMapSourceKind != "" ||
		r.ToneMapRecipeVersion != "" ||
		r.ToneMapPreflightRequired ||
		!r.ToneMapSourceRevision.IsZero() ||
		r.ToneMapDVConfigPresent ||
		r.ToneMapDVBLCompatIDPresent ||
		r.ToneMapDVBLPresent ||
		r.ToneMapDVRPUPresent
}

func (r ExecutableRecipeV3) hasVersion3Fields() bool {
	return r.SourceAudioChannels != 0
}

func (r ExecutableRecipeV3) hasVersion4Fields() bool {
	return r.SubtitleRendition || len(r.SubtitleRenditionTracks) > 0 || !r.SubtitleRenditionSource.IsZero()
}

// Valid reports whether an executable recipe is complete and internally consistent.
func (r ExecutableRecipeV3) Valid() bool {
	if r.Version < executableRecipeVersionLegacyV3 || r.Version > executableRecipeVersionCopyMPEGTSV3 || r.PlanID == "" || r.SourceAudioChannels < 0 {
		return false
	}
	if (r.Version == executableRecipeVersionLegacyV3 && r.hasVersion2Fields()) ||
		(r.Version < executableRecipeVersionSourceAudioV3 && r.hasVersion3Fields()) ||
		(r.Version < executableRecipeVersionSubtitleRenditionV3 && r.hasVersion4Fields()) ||
		(r.Version < executableRecipeVersionCopyMPEGTSV3 && r.CopyVideoMPEGTS) ||
		(r.Version == executableRecipeVersionCopyMPEGTSV3 && !r.CopyVideoMPEGTS) {
		return false
	}
	hlsRemux := r.PlayMethod == PlayRemux && r.TargetVideoCodec == codecCopyV3
	if r.CopyVideoMPEGTS && (r.PlayMethod != PlayRemux || r.TargetVideoCodec != codecCopyV3) {
		return false
	}
	// A copy remux carries its rendition inside the remuxed HLS stream, so a
	// remux recipe is a valid host for one; a progressive remux is not.
	if r.SubtitleRendition && ((r.PlayMethod != PlayTranscode && !hlsRemux) || r.SubtitleBurnIn || r.SubtitleTransportTrackIndex < 0 && len(r.SubtitleRenditionTracks) == 0) {
		return false
	}
	hasToneMapField := r.ToneMapPolicy != "" || r.ToneMapMode != "" || r.ToneMapSourceKind != "" || r.ToneMapRecipeVersion != "" || r.ToneMapPreflightRequired || !r.ToneMapSourceRevision.IsZero()
	validToneMapSource := tonemap.ValidSourceKind(r.ToneMapSourceKind)
	if hasToneMapField && (r.PlayMethod != PlayTranscode || !r.ToneMapPolicy.Allows(r.ToneMapMode) || !validToneMapSource || r.ToneMapRecipeVersion != TransformationHDRToSDRToneMapRecipeVersionV3 || r.ToneMapSourceRevision.IsZero()) {
		return false
	}
	switch r.PlayMethod {
	case PlayDirect, PlayRemux, PlayTranscode:
		return true
	default:
		return false
	}
}

func (r ExecutableRecipeV3) ValidFor(plan PlanV3) bool {
	return r.Valid() && r.PlanID == plan.PlanID && r.CopyVideoMPEGTS == (plan.EffectiveRecipe.SegmentContainer == SegmentContainerMPEGTSV3)
}

// PlannerResult restores a planner result from the frozen executable recipe.
func (r ExecutableRecipeV3) PlannerResult(plan *PlanV3) PlannerResultV3 {
	return PlannerResultV3{
		Plan:                          plan,
		PlayMethod:                    r.PlayMethod,
		TranscodeAudio:                r.TranscodeAudio,
		RemuxResumeLeadingPictureDrop: r.RemuxResumeLeadingPictureDrop,
		TargetVideoCodec:              r.TargetVideoCodec,
		TargetAudioCodec:              r.TargetAudioCodec,
		SourceAudioChannels:           r.SourceAudioChannels,
		TargetAudioChannels:           r.TargetAudioChannels,
		TargetAudioBitrateKbps:        r.TargetAudioBitrateKbps,
		TargetResolution:              r.TargetResolution,
		TargetBitrateKbps:             r.TargetBitrateKbps,
		TranscodePreset:               NormalizeTranscodePreset(r.TranscodePreset),
		ToneMapPolicy:                 r.ToneMapPolicy,
		ToneMapMode:                   r.ToneMapMode,
		ToneMapSourceKind:             r.ToneMapSourceKind,
		ToneMapRecipeVersion:          r.ToneMapRecipeVersion,
		ToneMapPreflightRequired:      r.ToneMapPreflightRequired,
		ToneMapSourceRevision:         r.ToneMapSourceRevision,
		FrozenSourceMetadata: &SourceExecutionMetadataV3{
			VideoCodec:                 r.SourceVideoCodec,
			VideoProfile:               r.SourceVideoProfile,
			VideoBitDepth:              r.SourceVideoBitDepth,
			VideoWidth:                 r.SourceVideoWidth,
			VideoHeight:                r.SourceVideoHeight,
			VideoFrameRate:             r.SourceFrameRate,
			SoftwareVideoDecode:        r.SoftwareVideoDecode,
			DurationSeconds:            r.SourceDurationSeconds,
			ToneMapSourceKind:          r.ToneMapSourceKind,
			ToneMapPreflightRequired:   r.ToneMapPreflightRequired,
			ToneMapSourceRevision:      r.ToneMapSourceRevision,
			ToneMapDVConfigPresent:     r.ToneMapDVConfigPresent,
			ToneMapDVBLCompatIDPresent: r.ToneMapDVBLCompatIDPresent,
			ToneMapDVBLPresent:         r.ToneMapDVBLPresent,
			ToneMapDVRPUPresent:        r.ToneMapDVRPUPresent,
		},
		SubtitleTrackIndex:          r.SubtitleTrackIndex,
		SubtitleTransportTrackIndex: r.SubtitleTransportTrackIndex,
		SubtitleBurnIn:              r.SubtitleBurnIn,
		SubtitleCodec:               r.SubtitleCodec,
		SubtitleRendition:           r.SubtitleRendition,
		SubtitleRenditionTracks:     slices.Clone(r.SubtitleRenditionTracks),
		SubtitleRenditionSource:     r.SubtitleRenditionSource,
		DownloadedSubtitleID:        r.DownloadedSubtitleID,
	}
}
