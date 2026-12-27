package playback

import "slices"

// Adaptation reasons say why a planned route changes the file instead of
// playing it as it is: why it encodes the video, converts the audio, or
// repackages the streams. The admin activity views show them. The planner
// derives them from the facts it chose the route by, because a plan's single
// decision_reason names only the last step that shaped the recipe (a video the
// device cannot decode reports its quality step, quality_auto_source).
//
// The vocabulary is closed and stored with the session; add values, never
// rename one.
const (
	// The device cannot decode the video codec, profile, level or bit depth.
	AdaptationVideoCodecUnsupported = "video_codec_unsupported"
	// The client's capability evidence cannot confirm it decodes the video.
	AdaptationVideoCapabilityUnconfirmed = "video_capability_unconfirmed"
	// The output cannot show the source's HDR or Dolby Vision as it is.
	AdaptationDynamicRangeUnsupported = "dynamic_range_unsupported"
	// The source is taller than the device's maximum resolution.
	AdaptationResolutionLimit = "resolution_limit"
	// The client's bandwidth estimate cannot carry the source.
	AdaptationBandwidthLimit = "bandwidth_limit"
	// Earlier buffering lowered the quality: the player reported rebuffering
	// during this play, or the server applied a limit it learned from recent
	// rebuffering on this device and connection.
	AdaptationBuffering = "buffering"
	// The viewer's Maximum bitrate setting (profile or device) is below the
	// source.
	AdaptationBandwidthCap = "bandwidth_cap"
	// The user's access group caps local or remote streams below the source.
	AdaptationServerBitrateLimit = "server_bitrate_limit"
	// The viewer chose a quality below the source.
	AdaptationQualitySelected = "quality_selected"
	// The selected subtitle is rendered into the video.
	AdaptationSubtitleBurnIn = "subtitle_burn_in"
	// Every route that copies the video already failed on the device.
	AdaptationDirectPlayFailed = "direct_play_failed"
	// The device, or the delivery it needs, cannot carry the audio codec.
	AdaptationAudioCodecUnsupported = "audio_codec_unsupported"
	// The audio has more channels than the output allows.
	AdaptationAudioChannelsUnsupported = "audio_channels_unsupported"
	// A known device bug needs the audio converted.
	AdaptationDeviceWorkaround = "device_workaround"
	// The selected audio track is not the one the original file plays.
	AdaptationAudioTrackSelection = "audio_track_selection"
	// The device cannot open the file's container or delivery.
	AdaptationContainerUnsupported = "container_unsupported"
	// The selected subtitle cannot be delivered with the original file.
	AdaptationSubtitleUnsupported = "subtitle_unsupported"
)

// AdaptationReasons lists the vocabulary in the order reasons are reported:
// video causes first, then quality, subtitle, audio and packaging.
var AdaptationReasons = []string{
	AdaptationVideoCodecUnsupported,
	AdaptationVideoCapabilityUnconfirmed,
	AdaptationDynamicRangeUnsupported,
	AdaptationResolutionLimit,
	AdaptationBandwidthLimit,
	AdaptationBuffering,
	AdaptationBandwidthCap,
	AdaptationServerBitrateLimit,
	AdaptationQualitySelected,
	AdaptationSubtitleBurnIn,
	AdaptationDirectPlayFailed,
	AdaptationAudioCodecUnsupported,
	AdaptationAudioChannelsUnsupported,
	AdaptationDeviceWorkaround,
	AdaptationAudioTrackSelection,
	AdaptationContainerUnsupported,
	AdaptationSubtitleUnsupported,
}

// adaptationReasonsV3 collects reasons and reports them in vocabulary order.
type adaptationReasonsV3 map[string]bool

func (r adaptationReasonsV3) add(reason string, when bool) {
	if when {
		r[reason] = true
	}
}

func (r adaptationReasonsV3) list() []string {
	var out []string
	for _, reason := range AdaptationReasons {
		if r[reason] {
			out = append(out, reason)
		}
	}
	return out
}

// NormalizeAdaptationReasons keeps the known reasons, once each, in
// vocabulary order.
func NormalizeAdaptationReasons(reasons []string) []string {
	set := adaptationReasonsV3{}
	for _, reason := range reasons {
		set.add(reason, slices.Contains(AdaptationReasons, reason))
	}
	return set.list()
}
