package playback

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/tonemap"
)

func hasDegradationWarningV3(warnings []DegradationWarningV3, code string) bool {
	for _, warning := range warnings {
		if warning.Code == code {
			return true
		}
	}
	return false
}

func TestReplanRequestV3OperationDefaultsAndValidates(t *testing.T) {
	request := replanFixtureV3("operation-0001")
	if request.EffectiveOperation() != ReplanOperationFailureRecoveryV3 {
		t.Fatalf("missing operation = %q", request.EffectiveOperation())
	}
	if err := request.Validate(); err != nil {
		t.Fatalf("backward-compatible default operation: %v", err)
	}

	request.Operation = ReplanOperationSeekReanchorV3
	request.Failure.Classification = ""
	if err := request.Validate(); err != nil {
		t.Fatalf("seek reanchor operation without fake failure: %v", err)
	}

	request.Operation = ReplanOperationSeekFailureRecoveryV3
	if err := request.Validate(); err == nil {
		t.Fatal("seek failure recovery without a classification was accepted")
	}
	request.Failure.Classification = "decoder_failure"
	if err := request.Validate(); err != nil {
		t.Fatalf("seek failure recovery operation: %v", err)
	}

	request.Operation = ReplanOperationTrackChangeV3
	request.Failure = FailureV3{}
	if err := request.Validate(); err != nil {
		t.Fatalf("track change without a failure classification: %v", err)
	}
	for _, operation := range []ReplanOperationV3{
		ReplanOperationTrackChangeV3,
		ReplanOperationQualityChangeV3,
		ReplanOperationOutputChangeV3,
	} {
		request.Operation = operation
		request.QualityPreference = "720p"
		request.Failure = FailureV3{Classification: "decoder_failure"}
		if err := request.Validate(); err == nil {
			t.Fatalf("%s with failure was accepted", operation)
		}
	}
	request.Failure = FailureV3{}

	request.Operation = ReplanOperationQualityChangeV3
	request.QualityPreference = ""
	if err := request.Validate(); err == nil {
		t.Fatal("quality change without a quality_preference was accepted")
	}
	request.QualityPreference = "720p"
	if err := request.Validate(); err != nil {
		t.Fatalf("quality change without a failure classification: %v", err)
	}

	request.Operation = ReplanOperationOutputChangeV3
	request.QualityPreference = ""
	if err := request.Validate(); err != nil {
		t.Fatalf("output change without a failure classification: %v", err)
	}

	request.Operation = "future_operation"
	if err := request.Validate(); err == nil {
		t.Fatal("unknown replan operation was accepted")
	}
}

// A file the scanner stored without any stream metadata is either waiting for
// its first probe or was rejected by ffprobe. Only the first is worth retrying.
func TestPlanPlaybackV3SeparatesUnprobedFromUnreadableSources(t *testing.T) {
	req := validStartRequestV3()
	settings := PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}
	bare := func() *models.MediaFile {
		return &models.MediaFile{ID: 7, FilePath: "/library/show/S01E03.mkv", FileSize: 0, SubtitleTracks: []models.SubtitleTrack{}}
	}

	unprobed := bare()
	result := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: unprobed, EffectiveFile: unprobed, AudioTrackIndex: 0, Settings: settings, Registry: testTransformationRegistryV3()})
	if result.Terminal == nil || result.Terminal.Reason != "source_metadata_incomplete" || !result.Terminal.Retryable {
		t.Fatalf("unprobed result = %s", ExplainPlannerResultV3(result))
	}

	failedAt := time.Date(2026, time.October, 2, 12, 1, 3, 0, time.UTC)
	rejected := bare()
	rejected.ProbeFailedAt = &failedAt
	result = PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: rejected, EffectiveFile: rejected, AudioTrackIndex: 0, Settings: settings, Registry: testTransformationRegistryV3()})
	if result.Terminal == nil || result.Terminal.Reason != TerminalSourceUnreadableV3 || result.Terminal.Retryable {
		t.Fatalf("rejected result = %s", ExplainPlannerResultV3(result))
	}
	if result.Terminal.Message != TerminalSourceUnreadableMessageV3 {
		t.Fatalf("message = %q", result.Terminal.Message)
	}

	// The server bitrate cap renames refusals it causes; it must not claim
	// an unreadable file.
	result = PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: rejected, EffectiveFile: rejected, AudioTrackIndex: 0, Settings: settings, Registry: testTransformationRegistryV3(), ServerBitrateCapKbps: 4000})
	if result.Terminal == nil || result.Terminal.Reason != TerminalSourceUnreadableV3 {
		t.Fatalf("capped rejected result = %s", ExplainPlannerResultV3(result))
	}

	// The effective file decides: a rejected requested file whose effective
	// version is readable plans normally.
	readable := detailedFixtureFileV3()
	result = PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: rejected, EffectiveFile: readable, AudioTrackIndex: 0, Settings: settings, Registry: testTransformationRegistryV3()})
	if result.Terminal != nil && (result.Terminal.Reason == TerminalSourceUnreadableV3 || result.Terminal.Reason == "source_metadata_incomplete") {
		t.Fatalf("readable effective file result = %s", ExplainPlannerResultV3(result))
	}

	// A stale failure mark never hides metadata from a successful probe.
	probed := detailedFixtureFileV3()
	probed.ProbeFailedAt = &failedAt
	result = PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: probed, EffectiveFile: probed, AudioTrackIndex: 0, Settings: settings, Registry: testTransformationRegistryV3()})
	if result.Terminal != nil && (result.Terminal.Reason == TerminalSourceUnreadableV3 || result.Terminal.Reason == "source_metadata_incomplete") {
		t.Fatalf("probed file with failure mark result = %s", ExplainPlannerResultV3(result))
	}
}

func TestPlanPlaybackV3TranscodesVP9WithUnknownCodecLevel(t *testing.T) {
	file := detailedFixtureFileV3()
	file.CodecVideo = "vp9"
	file.CodecAudio = "opus"
	file.Resolution = "2160p"
	file.Bitrate = 2_797
	file.VideoTracks[0] = models.VideoTrack{
		Codec: "vp9", Profile: "Profile 0", Level: -99,
		Width: 1080, Height: 1920, FrameRate: "24.000", Bitrate: 2_797,
		BitDepth: 8, PixelFormat: "yuv420p", VideoRange: "SDR",
		VideoRangeType: "SDR", ColorRange: "tv", ColorTransfer: "bt709",
	}
	file.AudioTracks[0] = models.AudioTrack{Codec: "opus", Channels: 2, Layout: "stereo"}

	// An exact client that constrains VP9 levels must not earn a direct route
	// from the unknown ffprobe sentinel. The level is optional for planning a
	// server transcode, but it cannot satisfy a concrete decoder bound.
	source := SourceDescriptorFromFileV3(file, 0)
	exact := validStartRequestV3()
	exact.Capabilities.CodecsVideo = []string{"vp9"}
	exact.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
		Codec: "vp9", Profiles: []string{"profile 0"}, Levels: []int{41},
		BitDepths: []int{8}, MaxWidth: 3840, MaxHeight: 2160, Hardware: true,
	}}
	if direct, _ := videoEligibleV3(source, exact); direct {
		t.Fatal("an unknown VP9 level satisfied an exact decoder level bound")
	}
	// Empty exact-tier bounds are an affirmative claim that every variant is
	// supported, not missing evidence. Keep this distinct from the concrete
	// level constraint above so relaxing transcode metadata requirements cannot
	// accidentally weaken a bound the client actually supplied.
	unconstrained := exact
	unconstrained.Capabilities.VideoDecode[0].Profiles = nil
	unconstrained.Capabilities.VideoDecode[0].Levels = nil
	if direct, _ := videoEligibleV3(source, unconstrained); !direct {
		t.Fatal("an exact decoder's explicitly unconstrained profile/level claim was rejected")
	}

	req := validStartRequestV3()
	req.Capabilities.VideoEvidence = EvidencePlatformAttestedV3
	req.Capabilities.AudioEvidence = EvidencePlatformAttestedV3
	result := planFileV3(req, file)

	if result.Plan == nil || result.Plan.Delivery != DeliveryTranscodeHLSV3 {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
	if result.TargetVideoCodec != "h264" || result.TargetAudioCodec != "aac" {
		t.Fatalf("targets = video %q audio %q", result.TargetVideoCodec, result.TargetAudioCodec)
	}
}

func TestVideoEligibleV3BoundedSoftwareDecodeRequiresExplicitFeature(t *testing.T) {
	source := SourceDescriptorV3{
		VideoCodec: "h264", VideoProfile: "high 10", BitDepth: 10,
		Width: 1920, Height: 1080, FrameRate: 24, BitrateKbps: 9_000,
	}
	req := validStartRequestV3()
	req.Capabilities.VideoEvidence = EvidencePlatformAttestedV3
	req.Capabilities.CodecsVideo = []string{"h264"}
	req.Capabilities.CodecsVideoHardware = nil
	req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
		Codec: "h264", Profiles: []string{"high 10"}, BitDepths: []int{10}, MaxWidth: 1920,
		MaxHeight: 1080, MaxFrameRate: 60, MaxBitrateKbps: 40_000,
		Hardware: false,
	}}

	if eligible, insufficient := videoEligibleV3(source, req); eligible || !insufficient {
		t.Fatalf("software entry without opt-in = eligible %v insufficient %v", eligible, insufficient)
	}

	req.ClientFeatures = append(req.ClientFeatures, FeatureSoftwareVideoDecodeV3)
	if eligible, insufficient := videoEligibleV3(source, req); !eligible || insufficient {
		t.Fatalf("opted-in bounded software entry = eligible %v insufficient %v", eligible, insufficient)
	}

	source.VideoProfile = "main"
	if eligible, insufficient := videoEligibleV3(source, req); eligible || insufficient {
		t.Fatalf("software entry outside its exercised profile = eligible %v insufficient %v", eligible, insufficient)
	}

	source.VideoProfile = "high 10"
	source.Width = 3_840
	if eligible, insufficient := videoEligibleV3(source, req); eligible || insufficient {
		t.Fatalf("software entry beyond its width bound = eligible %v insufficient %v", eligible, insufficient)
	}
}

func TestVideoEligibleV3SoftwareEntryCanFollowARejectingHardwareEntryForTheSameCodec(t *testing.T) {
	source := SourceDescriptorV3{
		VideoCodec: "h264", VideoProfile: "high 10", BitDepth: 10,
		Width: 1920, Height: 1080, FrameRate: 24, BitrateKbps: 9_000,
	}
	req := validStartRequestV3()
	req.Capabilities.VideoEvidence = EvidencePlatformAttestedV3
	req.Capabilities.CodecsVideo = []string{"h264"}
	req.Capabilities.CodecsVideoHardware = []string{"h264"}
	req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{
		{
			Codec: "h264", BitDepths: []int{8}, MaxWidth: 1920,
			MaxHeight: 1080, MaxFrameRate: 60, MaxBitrateKbps: 25_000,
			Hardware: true,
		},
		{
			Codec: "h264", Profiles: []string{"high 10"}, BitDepths: []int{10}, MaxWidth: 1920,
			MaxHeight: 1080, MaxFrameRate: 60, MaxBitrateKbps: 40_000,
			Hardware: false,
		},
	}

	if eligible, insufficient := videoEligibleV3(source, req); eligible || insufficient {
		t.Fatalf("duplicate codec without software opt-in = eligible %v insufficient %v", eligible, insufficient)
	}
	req.ClientFeatures = append(req.ClientFeatures, FeatureSoftwareVideoDecodeV3)
	if eligible, insufficient := videoEligibleV3(source, req); !eligible || insufficient {
		t.Fatalf("duplicate codec with software opt-in = eligible %v insufficient %v", eligible, insufficient)
	}
}

// An HEVC level tag above an exact hardware decoder's highest level is
// admitted only when the tag sits in the decoder's level family (same picture
// size, buffer, slice and tile limits) and the source's sample rate and
// bitrate fit the decoder's own level, so the tags differ by declared bitrate
// alone. Everything else still has to fit the reported level.
func TestVideoEligibleV3HEVCLevelAboveDecoderWithinItsFamily(t *testing.T) {
	for _, tc := range []struct {
		name          string
		evidence      CapabilityEvidenceV3
		software      bool
		level         int
		decoderLevel  int
		width, height int
		frameRate     float64
		bitrateKbps   int
		want          bool
	}{
		// x265 tags a 4K24 encode 5.2 when its VBV ceiling (180 Mb/s)
		// exceeds 5.1 High tier's 160 Mb/s.
		{name: "5.2 4K24 at 37 Mb/s on a 5.1 decoder", level: 156, width: 3840, height: 1916, frameRate: 23.976, bitrateKbps: 36_900, want: true},
		{name: "5.1 1440p24 at 20 Mb/s on a 5.0 decoder", level: 153, decoderLevel: 150, width: 2560, height: 1440, frameRate: 24, bitrateKbps: 20_000, want: true},
		{name: "6.2 needs a larger picture and buffer family", level: 186, width: 3840, height: 2160, frameRate: 24, bitrateKbps: 30_000},
		{name: "bitrate above 5.1 Main tier", level: 156, width: 3840, height: 2160, frameRate: 24, bitrateKbps: 45_000},
		{name: "sample rate above 5.1", level: 156, width: 3840, height: 2160, frameRate: 120, bitrateKbps: 30_000},
		// The stored rate is an average: a variable-rate 1080p stream with
		// 60 fps stretches can average 17 fps and still need level 4.1.
		{name: "low average rate on a 4.0 decoder", level: 123, decoderLevel: 120, width: 1920, height: 1080, frameRate: 17.455, bitrateKbps: 1_000},
		{name: "declared entries keep the strict level", evidence: EvidenceDeclaredV3, level: 156, width: 3840, height: 1916, frameRate: 23.976, bitrateKbps: 36_900},
		{name: "software entries keep the strict level", software: true, level: 156, width: 3840, height: 1916, frameRate: 23.976, bitrateKbps: 36_900},
	} {
		source := SourceDescriptorV3{
			VideoCodec: "hevc", VideoProfile: "main 10", VideoLevel: tc.level, BitDepth: 10,
			Width: tc.width, Height: tc.height, FrameRate: tc.frameRate, BitrateKbps: tc.bitrateKbps,
		}
		decoderLevel := tc.decoderLevel
		if decoderLevel == 0 {
			decoderLevel = 153
		}
		req := validStartRequestV3()
		req.Capabilities.CodecsVideo = []string{"hevc"}
		req.Capabilities.CodecsVideoHardware = []string{"hevc"}
		if tc.evidence != "" {
			req.Capabilities.VideoEvidence = tc.evidence
		}
		if tc.software {
			req.ClientFeatures = append(req.ClientFeatures, FeatureSoftwareVideoDecodeV3)
		}
		req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
			Codec: "hevc", Profiles: []string{"main", "main 10"}, Levels: []int{decoderLevel}, BitDepths: []int{8, 10},
			MaxWidth: 3840, MaxHeight: 2160, MaxFrameRate: 120, MaxBitrateKbps: 200_000, Hardware: !tc.software,
		}}
		if eligible, _ := videoEligibleV3(source, req); eligible != tc.want {
			t.Errorf("%s: eligible = %v, want %v", tc.name, eligible, tc.want)
		}
	}
}

// An exact decoder's reported frame rate holds at its largest size, as for
// encode targets, so a smaller source may run faster within the same
// macroblock rate up to 60 fps, while the maximum size still binds. A platform-attested or
// declared entry is a tested envelope whose rate stays absolute.
func TestVideoEligibleV3DecoderFrameRateHoldsAtItsLargestSize(t *testing.T) {
	for _, tc := range []struct {
		name                string
		evidence            CapabilityEvidenceV3
		maxWidth, maxHeight int
		maxFrameRate        float64
		width, height       int
		frameRate           float64
		want                bool
	}{
		{name: "4K30 decoder takes 1080p50", maxWidth: 3840, maxHeight: 2160, maxFrameRate: 30, width: 1920, height: 1080, frameRate: 50, want: true},
		// 1080 rows code as 1088, so 1080p120 needs more macroblocks a second
		// than 4K30 although its pixel rate ties.
		{name: "4K30 decoder refuses 1080p120", maxWidth: 3840, maxHeight: 2160, maxFrameRate: 30, width: 1920, height: 1080, frameRate: 120},
		// 720p120 fits 4K30's macroblock rate, but the trade stops at 60 fps:
		// the entry does not report the codec's overall frame-rate range.
		{name: "4K30 decoder refuses 720p120", maxWidth: 3840, maxHeight: 2160, maxFrameRate: 30, width: 1280, height: 720, frameRate: 120},
		{name: "platform-attested 4K30 refuses 1080p50", evidence: EvidencePlatformAttestedV3, maxWidth: 3840, maxHeight: 2160, maxFrameRate: 30, width: 1920, height: 1080, frameRate: 50},
		{name: "declared 4K30 refuses 1080p50", evidence: EvidenceDeclaredV3, maxWidth: 3840, maxHeight: 2160, maxFrameRate: 30, width: 1920, height: 1080, frameRate: 50},
		{name: "4K30 decoder refuses 4K60", maxWidth: 3840, maxHeight: 2160, maxFrameRate: 30, width: 3840, height: 2160, frameRate: 60},
		{name: "1080p30 decoder refuses 1080p60", maxWidth: 1920, maxHeight: 1080, maxFrameRate: 30, width: 1920, height: 1080, frameRate: 60},
		{name: "1080p30 decoder takes 720p60", maxWidth: 1920, maxHeight: 1080, maxFrameRate: 30, width: 1280, height: 720, frameRate: 60, want: true},
		{name: "size still binds", maxWidth: 1920, maxHeight: 1080, maxFrameRate: 60, width: 2560, height: 1080, frameRate: 24},
		{name: "rate without a size stays absolute", maxFrameRate: 30, width: 1920, height: 1080, frameRate: 50},
		{name: "unknown decoder rate", maxWidth: 1920, maxHeight: 1080, width: 1920, height: 1080, frameRate: 120, want: true},
	} {
		source := SourceDescriptorV3{
			VideoCodec: "h264", VideoProfile: "high", VideoLevel: 42, BitDepth: 8,
			Width: tc.width, Height: tc.height, FrameRate: tc.frameRate, BitrateKbps: 3_000,
		}
		req := validStartRequestV3()
		req.Capabilities.CodecsVideo = []string{"h264"}
		req.Capabilities.CodecsVideoHardware = []string{"h264"}
		if tc.evidence != "" {
			req.Capabilities.VideoEvidence = tc.evidence
		}
		req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
			Codec: "h264", Profiles: []string{"baseline", "high", "main"}, Levels: []int{51}, BitDepths: []int{8},
			MaxWidth: tc.maxWidth, MaxHeight: tc.maxHeight, MaxFrameRate: tc.maxFrameRate, MaxBitrateKbps: 300_000, Hardware: true,
		}}
		if eligible, _ := videoEligibleV3(source, req); eligible != tc.want {
			t.Errorf("%s: eligible = %v, want %v", tc.name, eligible, tc.want)
		}
	}
}

// The planner has to reach the same answer as the eligibility check: an exact
// 4K30 decoder gets the 1080p50 original, and a tested envelope of the same
// size does not.
func TestPlanPlaybackV3DecoderFrameRateTradeFollowsEvidence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		evidence     CapabilityEvidenceV3
		wantDelivery DeliveryV3
	}{
		{name: "exact", evidence: EvidenceExactV3, wantDelivery: DeliveryOriginalHTTPV3},
		{name: "platform attested", evidence: EvidencePlatformAttestedV3, wantDelivery: DeliveryTranscodeHLSV3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := detailedFixtureFileV3()
			file.CodecVideo = "h264"
			file.Resolution = "1080p"
			file.Bitrate = 3_000
			file.VideoTracks[0] = models.VideoTrack{
				Codec: "h264", Profile: "High", Level: 42, Width: 1920, Height: 1080,
				FrameRate: "50/1", Bitrate: 3_000, BitDepth: 8, VideoRange: "SDR", VideoRangeType: "SDR",
			}

			req := validStartRequestV3()
			req.Capabilities.VideoEvidence = tc.evidence
			req.Capabilities.CodecsVideo = []string{"h264"}
			req.Capabilities.CodecsVideoHardware = []string{"h264"}
			req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
				Codec: "h264", Profiles: []string{"high"}, Levels: []int{51}, BitDepths: []int{8},
				MaxWidth: 3840, MaxHeight: 2160, MaxFrameRate: 30, MaxBitrateKbps: 300_000, Hardware: true,
			}}
			original := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
			original.Containers = []string{"mkv"}
			original.VideoCodecs = []string{"h264"}
			original.AudioDecodeCodecs = []string{"aac"}
			req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = original

			result := planFileV3(req, file)
			if result.Plan == nil || result.Plan.Delivery != tc.wantDelivery {
				t.Fatalf("plan = %s, want delivery %s", ExplainPlannerResultV3(result), tc.wantDelivery)
			}
		})
	}
}

func TestPlanPlaybackV3AppleSoftwareEnvelopeSelectsOriginalHTTP(t *testing.T) {
	tests := []struct {
		name, codec, sourceProfile, claimedProfile, resolution, frameRate string
		bitDepth, width, height, maxFrameRate, bitrate, maxBitrate        int
	}{
		{name: "h264 high 10", codec: "h264", sourceProfile: "High 10", claimedProfile: "high 10", resolution: "1080p", frameRate: "24000/1001", bitDepth: 10, width: 1920, height: 1080, maxFrameRate: 30, bitrate: 9_000, maxBitrate: 10_000},
		{name: "mpeg2 main interlaced", codec: "mpeg2video", sourceProfile: "Main", claimedProfile: "main", resolution: "480p", frameRate: "30.303", bitDepth: 8, width: 720, height: 480, maxFrameRate: 31, bitrate: 6_200, maxBitrate: 7_000},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			file := detailedFixtureFileV3()
			file.CodecVideo = test.codec
			file.Resolution = test.resolution
			file.Bitrate = test.bitrate
			file.VideoTracks[0] = models.VideoTrack{
				Codec: test.codec, Profile: test.sourceProfile, Width: test.width, Height: test.height,
				FrameRate: test.frameRate, Bitrate: test.bitrate, BitDepth: test.bitDepth,
				VideoRange: "SDR", VideoRangeType: "SDR",
			}

			req := validStartRequestV3()
			req.ClientFeatures = append(req.ClientFeatures, FeatureSoftwareVideoDecodeV3)
			req.Capabilities.VideoEvidence = EvidencePlatformAttestedV3
			req.Capabilities.CodecsVideo = []string{test.codec}
			req.Capabilities.CodecsVideoHardware = nil
			req.Capabilities.Containers = []string{"mkv"}
			req.Capabilities.MaxResolution = "1080p"
			req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
				Codec: test.codec, Profiles: []string{test.claimedProfile}, BitDepths: []int{test.bitDepth},
				MaxWidth: test.width, MaxHeight: test.height, MaxFrameRate: float64(test.maxFrameRate),
				MaxBitrateKbps: test.maxBitrate, Hardware: false,
			}}
			original := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
			original.Containers = []string{"mkv"}
			original.VideoCodecs = []string{test.codec}
			original.AudioDecodeCodecs = []string{"aac"}
			req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = original

			result := planFileV3(req, file)
			if result.Plan == nil || result.Plan.Delivery != DeliveryOriginalHTTPV3 {
				t.Fatalf("final Apple software envelope = %s", ExplainPlannerResultV3(result))
			}
		})
	}
}

func TestPlanPlaybackV3ApplePackagedCodecListsExcludeSoftwareOnlyCopy(t *testing.T) {
	file := detailedFixtureFileV3()
	file.CodecVideo = "vp9"
	file.Resolution = "1080p"
	file.Bitrate = 2_600
	file.VideoTracks[0] = models.VideoTrack{Codec: "vp9", Profile: "Profile 0", Width: 1920, Height: 1080, FrameRate: "24", Bitrate: 2_600, BitDepth: 8, VideoRange: "SDR", VideoRangeType: "SDR"}

	req := validStartRequestV3()
	req.ClientFeatures = append(req.ClientFeatures, FeatureSoftwareVideoDecodeV3)
	req.Capabilities.VideoEvidence = EvidencePlatformAttestedV3
	req.Capabilities.CodecsVideo = []string{"vp9"}
	req.Capabilities.CodecsVideoHardware = nil
	req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{Codec: "vp9", Profiles: []string{"profile 0"}, BitDepths: []int{8}, MaxWidth: 1920, MaxHeight: 1080, MaxFrameRate: 30, MaxBitrateKbps: 3_000, Hardware: false}}
	original := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
	original.Enabled = false
	req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = original
	for _, delivery := range []string{DeliveryClassProgressiveV3, DeliveryClassHLSV3} {
		packaged := req.ClientPlaybackContext.Deliveries[delivery]
		packaged.VideoCodecs = []string{"h264"}
		packaged.AudioDecodeCodecs = []string{"aac"}
		req.ClientPlaybackContext.Deliveries[delivery] = packaged
	}

	result := PlanPlaybackV3(PlannerInputV3{
		Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3(),
	})
	if result.Plan == nil || result.Plan.Delivery != DeliveryTranscodeHLSV3 || result.TargetVideoCodec != "h264" {
		t.Fatalf("software-only source leaked into a packaged copy route: %s", ExplainPlannerResultV3(result))
	}
}

func TestPlanPlaybackV3BlocksUltrawide4KTranscode(t *testing.T) {
	file := detailedFixtureFileV3()
	file.Resolution = "2160p"
	file.VideoTracks[0].Width = 3840
	file.VideoTracks[0].Height = 1626
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].ColorTransfer = "bt709"
	req := validStartRequestV3()
	req.QualityPreference = "1080p"
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()

	result := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: false}, Registry: testTransformationRegistryV3()})
	if result.Terminal == nil || result.Terminal.Reason != "no_alternate_version" {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
}

func TestPlanPlaybackV3Profile7UsesVersionedClientTransformationsOnSameFile(t *testing.T) {
	file := dv7WithELFixtureV3()
	req := validStartRequestV3()
	req.ClientFeatures = append(req.ClientFeatures, FeatureClientVideoTransforms)
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()
	req.Capabilities.HDRDetails = &HDRCapabilitiesV3{HDR10: true, DolbyVisionProfiles: []int{8}}
	req.ClientPlaybackContext.Output.HDRDetails = req.Capabilities.HDRDetails
	direct := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
	direct.Transformations = []TransformationV3{
		{Name: ClientDV7ToDV81V3, Executor: "client", RecipeVersion: ClientDVTransformVersionV3},
		{Name: ClientDV7ToHDR10V3, Executor: "client", RecipeVersion: ClientDVTransformVersionV3},
	}
	req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = direct

	first := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3()})
	if first.Plan == nil || first.Plan.Delivery != DeliveryOriginalHTTPV3 || first.Plan.EffectiveMediaFileID != file.ID || first.Plan.DecisionReason != "client_dv7_to_dv81" {
		t.Fatalf("first = %#v", first)
	}
	if got := first.Plan.Transformations; len(got) != 1 || got[0].Name != ClientDV7ToDV81V3 || got[0].Executor != "client" || got[0].RecipeVersion != "1" {
		t.Fatalf("first transformations = %#v", got)
	}

	failedKey := PlanAttemptKeyV3(*first.Plan, req.ClientPlaybackContext.Output.OutputContextID, nil)
	second := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3(), AttemptedKeys: []string{failedKey}})
	if second.Plan == nil || second.Plan.Delivery != DeliveryOriginalHTTPV3 || second.Plan.EffectiveMediaFileID != file.ID || second.Plan.DecisionReason != "client_dv7_to_hdr10" || !second.Plan.Claims.Video.HDR10 {
		t.Fatalf("second = %#v", second)
	}
}

func TestPlanPlaybackV3Profile7DoesNotInferClientTransformFromHDRProfile(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].DVProfile = 7
	file.VideoTracks[0].VideoRange = "DolbyVision"
	file.VideoTracks[0].VideoRangeType = "DOVIWithEL"
	req := validStartRequestV3()
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()
	req.Capabilities.HDRDetails = &HDRCapabilitiesV3{HDR10: true, DolbyVisionProfiles: []int{7, 8}}
	req.ClientPlaybackContext.Output.HDRDetails = req.Capabilities.HDRDetails

	result := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: false}})
	if result.Plan != nil && result.Plan.Delivery == DeliveryOriginalHTTPV3 {
		t.Fatalf("Profile 7 must not direct-play from codec claims alone: %#v", result.Plan)
	}
}

// copyUnsafeFixtureV3 returns an SDR source that would normally take a
// video-copy remux (its audio needs conversion, its container is not offered),
// with the copy-safety flag settable by the caller.
func copyUnsafeFixtureV3(multiPPS bool) (*models.MediaFile, StartRequestV3) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].ColorTransfer = "bt709"
	file.AudioTracks[0] = models.AudioTrack{Codec: "truehd", Channels: 8, Layout: "7.1"}
	file.CodecAudio = "truehd"
	file.VideoTracks[0].MultiplePPS = &multiPPS
	req := validStartRequestV3()
	req.Capabilities.Containers = []string{"mp4"}
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()
	return file, req
}

func TestPlanPlaybackV3CopyUnsafeSourceForcesTranscode(t *testing.T) {
	// The source carries conflicting in-band PPS, so the video stream-copy remux
	// is disqualified and planning must fall through to a real transcode.
	file, req := copyUnsafeFixtureV3(true)
	result := planFileV3(req, file)
	if result.PlayMethod != PlayTranscode {
		t.Fatalf("PlayMethod = %q, want transcode; result = %s", result.PlayMethod, ExplainPlannerResultV3(result))
	}
	if result.Plan == nil || result.Plan.DecisionReason != "copy_routes_exhausted" {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
}

func TestPlanPlaybackV3CopySafeSourceStillCopies(t *testing.T) {
	// The identical source with the copy-safety scan resolved to safe keeps the
	// cheap video stream-copy remux.
	file, req := copyUnsafeFixtureV3(false)
	result := planFileV3(req, file)
	if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxProgressiveV3 || !result.TranscodeAudio || result.TargetVideoCodec != "" {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
}

// An unresolved verdict plans optimistically. Playback no longer waits on the
// multi-second bitstream scan, so "not scanned yet" must read as "copy is
// allowed"; the scan runs behind the issued plan and CopySafetyNotifier moves
// the session off this route if it comes back multi-PPS.
func TestPlanPlaybackV3UnknownCopySafetyStillCopies(t *testing.T) {
	file, req := copyUnsafeFixtureV3(false)
	file.VideoTracks[0].MultiplePPS = nil

	result := planFileV3(req, file)
	if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxProgressiveV3 {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
	if result.Plan.Source.VideoCopyUnsafe {
		t.Fatal("source.video_copy_unsafe = true for an unresolved verdict, want false")
	}
}

func TestPlanPlaybackV3FallsBackFromProgressiveToHLSWithoutRepeatingKey(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].ColorTransfer = "bt709"
	req := hdr10ClientRequestV3(false)
	req.Capabilities.Containers = []string{"mp4"}
	first := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}})
	if first.Plan == nil || first.Plan.Delivery != DeliveryRemuxProgressiveV3 {
		t.Fatalf("first = %s", ExplainPlannerResultV3(first))
	}
	failedKey := PlanAttemptKeyV3(*first.Plan, req.ClientPlaybackContext.Output.OutputContextID, nil)
	second := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, AttemptedKeys: []string{failedKey}})
	if second.Plan == nil || second.Plan.Delivery != DeliveryRemuxHLSV3 || second.TargetVideoCodec != "copy" {
		t.Fatalf("second = %#v", second)
	}
	secondKey := PlanAttemptKeyV3(*second.Plan, req.ClientPlaybackContext.Output.OutputContextID, nil)
	third := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3(), AttemptedKeys: []string{failedKey, secondKey}})
	if third.Plan == nil || third.Plan.Delivery != DeliveryTranscodeHLSV3 || third.Plan.DecisionReason != "copy_routes_exhausted" {
		t.Fatalf("third = %#v", third)
	}
}

// The copy-safety verdict has to be readable from the row alone. The track
// flags are stamped by the probe ensurer, which the replan path and the
// Jellyfin-protocol route decision never run; without this the replan a
// plan_invalidated command triggers would just walk to the sibling stream-copy
// delivery, which is broken for exactly the same reason.
func TestPlanPlaybackV3HonorsThePersistedCopySafetyVerdict(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].ColorTransfer = "bt709"
	req := hdr10ClientRequestV3(false)
	req.Capabilities.Containers = []string{"mp4"}

	// Only the persisted columns carry the verdict, exactly as a raw repository
	// read delivers them.
	mtime := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	multi := true
	scanSize := file.FileSize
	file.FileModifiedAt = &mtime
	file.MultiplePPS = &multi
	file.MultiplePPSScanSize = &scanSize
	file.MultiplePPSScanMtime = &mtime
	if file.VideoTracks[0].MultiplePPS != nil || file.VideoTracks[0].VideoCopyUnsafe {
		t.Fatal("fixture already carries the runtime copy-safety flags; the test would prove nothing")
	}

	result := planFileV3(req, file)
	if result.Plan == nil {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
	switch result.Plan.Delivery {
	case DeliveryRemuxProgressiveV3, DeliveryRemuxHLSV3:
		t.Fatalf("delivery = %q, want a route that does not stream-copy a copy-unsafe source", result.Plan.Delivery)
	}

	// A stale verdict (the file was rewritten) must not be honored.
	staleSize := file.FileSize + 1
	file.MultiplePPSScanSize = &staleSize
	stale := planFileV3(req, file)
	if stale.Plan == nil || stale.Plan.Delivery != DeliveryRemuxProgressiveV3 {
		t.Fatalf("stale verdict = %s, want the ordinary remux back", ExplainPlannerResultV3(stale))
	}
}

// pgsBurnRequestV3 selects the single embedded PGS track on a client that
// cannot render bitmap subtitles anywhere, so every route but a burn-in
// transcode is closed by the subtitle alone.
func pgsBurnRequestV3(file *models.MediaFile) StartRequestV3 {
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 0, Codec: "hdmv_pgs_subtitle"}}
	req := hdr10ClientRequestV3(true)
	selected := 0
	req.SubtitleTrackIndex = &selected
	req.SubtitleTrackID = TrackIDV3(file.ID, "subtitle", selected)
	return req
}

// TestPlanPlaybackV3SubtitleTerminalPrecedence verifies which cause a bitmap
// subtitle selection that only a burn-in transcode could deliver reports.
func TestPlanPlaybackV3SubtitleTerminalPrecedence(t *testing.T) {
	for _, test := range []struct {
		name               string
		sdr, noHDR         bool
		transcode, allow4K bool
		wantReason         string
		wantSubtitleNamed  bool
		// A refusal a setting decided is retried when settings failed to load.
		wantSettingsDependent bool
	}{
		// A user who just picked a bitmap subtitle can undo that choice; an HDR
		// or 4K reason points them at a problem that is not blocking them.
		{name: "subtitle alone forced the transcode", transcode: true, allow4K: true, wantReason: "subtitle_conversion_unsupported", wantSubtitleNamed: true, wantSettingsDependent: true},
		// The subtitle only owns the terminal when it is the sole blocker: a
		// client that cannot take the source range at all still gets the range
		// cause.
		{name: "HDR terminal kept when the range is also unsupported", noHDR: true, transcode: true, allow4K: true, wantReason: "hdr_transcode_unsupported", wantSettingsDependent: true},
		// With transcoding disabled, the subtitle policy itself terminals a
		// bitmap selection (burn-in is never offered), so the reason names the
		// subtitle before the planner ever weighs range or quality causes. The
		// selection is genuinely undeliverable, so that attribution is accurate
		// for every cause mix.
		{name: "disabled transcode still names an undeliverable subtitle", noHDR: true, allow4K: true, wantReason: "subtitle_conversion_unsupported"},
		{name: "subtitle named over the 4K policy", sdr: true, transcode: true, wantReason: "subtitle_conversion_unsupported", wantSubtitleNamed: true, wantSettingsDependent: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := detailedFixtureFileV3()
			if test.sdr {
				file.VideoTracks[0].VideoRange = "SDR"
				file.VideoTracks[0].VideoRangeType = "SDR"
				file.VideoTracks[0].ColorTransfer = "bt709"
			}
			req := pgsBurnRequestV3(file)
			if test.noHDR {
				req.Capabilities.HDRDetails = nil
				req.ClientPlaybackContext.Output.HDRDetails = nil
			}

			result := PlanPlaybackV3(PlannerInputV3{
				Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
				Settings: PlannerSettingsV3{TranscodeEnabled: test.transcode, Allow4KTranscode: test.allow4K},
			})
			if result.Terminal == nil || result.Terminal.Reason != test.wantReason {
				t.Fatalf("result = %s", ExplainPlannerResultV3(result))
			}
			if test.wantSubtitleNamed && !strings.Contains(strings.ToLower(result.Terminal.Message), "subtitle") {
				t.Errorf("terminal message = %q, want the subtitle named", result.Terminal.Message)
			}
			if result.SettingsDependentRefusal != test.wantSettingsDependent {
				t.Errorf("SettingsDependentRefusal = %t, want %t", result.SettingsDependentRefusal, test.wantSettingsDependent)
			}
		})
	}
}

// TestPlanPlaybackV3ToneMapSettingsSelectValidatedExecutor verifies planning honors validated executor policy.
func TestPlanPlaybackV3ToneMapSettingsSelectValidatedExecutor(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].ColorPrimaries = "bt2020"
	file.VideoTracks[0].ColorTransfer = "smpte2084"
	file.VideoTracks[0].ColorSpace = "bt2020nc"
	req := validStartRequestV3()
	req.QualityPreference = QualityRung2160pMediumV3
	registry := toneMapTestRegistryV3()
	capabilities := tonemap.Capabilities{
		{Mode: tonemap.ModeSoftware, Backend: "software", Filter: "tonemapx", SourceKinds: []tonemap.SourceKind{tonemap.SourcePQ, tonemap.SourceHLG}},
		{Mode: tonemap.ModeHardware, Backend: "qsv", Filter: "tonemap_opencl", SourceKinds: []tonemap.SourceKind{tonemap.SourcePQ}},
	}
	tests := []struct {
		name     string
		hardware bool
		software bool
		wantMode tonemap.Mode
	}{
		{name: "disabled"},
		{name: "hardware only", hardware: true, wantMode: tonemap.ModeHardware},
		{name: "software only", software: true, wantMode: tonemap.ModeSoftware},
		{name: "hardware preferred", hardware: true, software: true, wantMode: tonemap.ModeHardware},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := PlanPlaybackV3(PlannerInputV3{
				Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
				Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true, HardwareToneMapEnabled: tt.hardware, SoftwareToneMapEnabled: tt.software},
				Registry: registry, ToneMapCapabilities: capabilities,
			})
			if tt.wantMode == "" {
				if result.Terminal == nil || result.Terminal.Reason != TerminalHDRTranscodeUnsupportedV3 {
					t.Fatalf("result = %s", ExplainPlannerResultV3(result))
				}
				return
			}
			if result.Plan == nil || result.ToneMapMode != tt.wantMode || result.ToneMapSourceKind != tonemap.SourcePQ {
				t.Fatalf("result = %#v", result)
			}
			if result.TargetResolution != "2160p" || result.TargetBitrateKbps != 20_000 || result.Plan.EffectiveRecipe.Height == nil || *result.Plan.EffectiveRecipe.Height != 2160 {
				t.Fatalf("4K Medium target = resolution %q bitrate %d recipe %#v", result.TargetResolution, result.TargetBitrateKbps, result.Plan.EffectiveRecipe)
			}
			if result.Plan.EffectiveRecipe.DynamicRange != DynamicRangeSDRV3 || !hasDegradationWarningV3(result.Plan.DegradationWarnings, DegradationWarningHDRToneMappedV3) {
				t.Fatalf("plan = %#v", result.Plan)
			}
			found := false
			for _, transformation := range result.Plan.Transformations {
				if transformation.Name == TransformationHDRToSDRToneMapV3 && transformation.RecipeVersion == TransformationHDRToSDRToneMapRecipeVersionV3 {
					found = true
				}
			}
			if !found {
				t.Fatalf("transformations = %#v", result.Plan.Transformations)
			}
		})
	}
}

func TestPlanPlaybackV3AdaptedRoutesPreservePGSCombinedInventory(t *testing.T) {
	file := detailedFixtureFileV3()
	for range 8 {
		file.ExternalSubtitles = append(file.ExternalSubtitles, models.ExternalSubtitle{Format: "srt"})
	}
	// The scanner index is the absolute probed stream index. The client-facing
	// combined ordinal is 8, while ffmpeg addresses this first embedded
	// subtitle as 0:s:0 (transport index 0).
	file.SubtitleTracks = []models.SubtitleTrack{{Index: 4, Codec: "hdmv_pgs_subtitle"}}

	req := hdr10ClientRequestV3(true)
	for _, deliveryClass := range []string{DeliveryClassOriginalHTTPV3, DeliveryClassProgressiveV3, DeliveryClassHLSV3} {
		delivery := req.ClientPlaybackContext.Deliveries[deliveryClass]
		delivery.Subtitles.EmbeddedBitmap = true
		req.ClientPlaybackContext.Deliveries[deliveryClass] = delivery
	}
	selectedIndex := 8
	req.SubtitleTrackIndex = &selectedIndex
	req.SubtitleTrackID = TrackIDV3(file.ID, "subtitle", selectedIndex)

	input := PlannerInputV3{
		Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3(),
	}
	direct := PlanPlaybackV3(input)
	if direct.Plan == nil || direct.Plan.Delivery != DeliveryOriginalHTTPV3 {
		t.Fatalf("direct plan = %#v", direct)
	}
	input.AttemptedKeys = []string{PlanAttemptKeyV3(*direct.Plan, req.ClientPlaybackContext.Output.OutputContextID, nil)}
	progressive := PlanPlaybackV3(input)
	if progressive.Plan == nil || progressive.Plan.Delivery != DeliveryRemuxProgressiveV3 {
		t.Fatalf("progressive fallback = %#v", progressive)
	}
	input.AttemptedKeys = append(input.AttemptedKeys, PlanAttemptKeyV3(*progressive.Plan, req.ClientPlaybackContext.Output.OutputContextID, nil))
	hls := PlanPlaybackV3(input)
	if hls.Plan == nil || hls.Plan.Delivery != DeliveryRemuxHLSV3 {
		t.Fatalf("HLS fallback = %#v", hls)
	}
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].ColorTransfer = "bt709"
	input.Request.QualityPreference = "1080p"
	input.AttemptedKeys = nil
	transcode := PlanPlaybackV3(input)
	if transcode.Plan == nil || transcode.Plan.Delivery != DeliveryTranscodeHLSV3 {
		t.Fatalf("transcode route = %#v", transcode)
	}

	for name, result := range map[string]PlannerResultV3{"progressive": progressive, "HLS": hls, "transcode": transcode} {
		if result.SubtitleTrackIndex != selectedIndex || result.SubtitleTransportTrackIndex != 0 {
			t.Errorf("%s subtitle selection = combined %d / transport %d, want 8 / 0", name, result.SubtitleTrackIndex, result.SubtitleTransportTrackIndex)
		}
		inventory := result.Plan.Subtitle.Inventory
		if len(inventory) != 9 {
			t.Errorf("%s inventory = %+v, want all 9 combined ordinals", name, inventory)
			continue
		}
		selected := inventory[selectedIndex]
		if selected.CombinedIndex != selectedIndex || selected.TrackID != req.SubtitleTrackID || selected.Source != SubtitleSourceEmbeddedV3 || selected.Codec != "hdmv_pgs_subtitle" || selected.Delivery != SubtitleDeliverySidecarV3 {
			t.Errorf("%s selected inventory entry = %+v", name, selected)
		}
	}
}

// Adding the inventory to the plan must not perturb plan identity: replans
// would otherwise miss the cache and clients would see spurious new attempts.
func TestPlanAttemptKeyV3IgnoresTheSubtitleInventory(t *testing.T) {
	file := detailedFixtureFileV3()
	req := hdr10ClientRequestV3(false)
	result := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}})
	if result.Plan == nil {
		t.Fatalf("result = %#v, want a plan", result)
	}

	before := PlanAttemptKeyV3(*result.Plan, "output-1", nil)
	withInventory := *result.Plan
	withInventory.Subtitle.Inventory = []SubtitleInventoryItemV3{{TrackID: "file:42:subtitle:0", CombinedIndex: 0, Source: SubtitleSourceEmbeddedV3, Codec: "subrip", Delivery: SubtitleDeliverySidecarV3}}
	if after := PlanAttemptKeyV3(withInventory, "output-1", nil); after != before {
		t.Errorf("attempt key changed with the inventory attached: %q -> %q", before, after)
	}
}

func TestSubtitleBurnInUsesEmbeddedOrdinalAndRejectsUnsupportedSources(t *testing.T) {
	file := detailedFixtureFileV3()
	file.ExternalSubtitles = []models.ExternalSubtitle{{Format: "ass"}}
	file.SubtitleTracks = []models.SubtitleTrack{{Codec: "hdmv_pgs_subtitle"}}
	req := validStartRequestV3()
	embeddedCombinedIndex := 1
	req.SubtitleTrackIndex = &embeddedCombinedIndex
	req.SubtitleTrackID = TrackIDV3(file.ID, "subtitle", embeddedCombinedIndex)
	result := ResolveSubtitlePolicyV3(file, req, true, DeliveryClassOriginalHTTPV3, nil, 0, nil)
	if !result.RequiresBurn || result.SelectedIndex != 1 || result.TransportIndex != 0 {
		t.Fatalf("embedded burn-in result = %#v", result)
	}

	externalIndex := 0
	req.SubtitleTrackIndex = &externalIndex
	req.SubtitleTrackID = TrackIDV3(file.ID, "subtitle", externalIndex)
	req.SubtitleFidelityPreference = SubtitleFidelityPreserveV3
	result = ResolveSubtitlePolicyV3(file, req, true, DeliveryClassOriginalHTTPV3, nil, 0, nil)
	if result.Terminal == nil || result.Terminal.Reason != "subtitle_burn_in_source_unsupported" {
		t.Fatalf("external burn-in result = %#v", result)
	}
}

func TestResolveQualityPolicyV3HonorsBandwidthCapInAllModes(t *testing.T) {
	source := SourceDescriptorV3{Width: 3840, Height: 2160, BitrateKbps: 20_000}
	cap := 5_000

	req := validStartRequestV3()
	req.QualityPreference = "original"
	req.BandwidthCapKbps = &cap
	result := ResolveQualityPolicyV3(req, source)
	if !result.RequiresTranscode || result.Height != 720 || result.Reason != "quality_bandwidth_cap" || result.ExplicitRung {
		t.Fatalf("original over cap = %#v", result)
	}
	if !hasDegradationWarningV3(result.Warnings, "bandwidth_cap_applied") {
		t.Fatalf("missing cap warning: %#v", result.Warnings)
	}

	lowBitrateSource := SourceDescriptorV3{Width: 1920, Height: 1080, BitrateKbps: 4_000}
	result = ResolveQualityPolicyV3(req, lowBitrateSource)
	if !result.PreservesSource || result.RequiresTranscode || len(result.Warnings) != 0 {
		t.Fatalf("original under cap = %#v", result)
	}

	req.QualityPreference = "1080p"
	result = ResolveQualityPolicyV3(req, source)
	// The cap reaches 1080p Low, so the resolution stays and only the
	// bitrate drops to the cap.
	if result.Height != 1080 || result.BitrateKbps != cap || result.Reason != "quality_bandwidth_cap" || !result.ExplicitRung || !result.RequiresTranscode {
		t.Fatalf("fixed rung over cap = %#v", result)
	}
	if !hasDegradationWarningV3(result.Warnings, "bandwidth_cap_applied") {
		t.Fatalf("missing cap warning: %#v", result.Warnings)
	}

	req.QualityPreference = "480p"
	result = ResolveQualityPolicyV3(req, source)
	if result.Height != 480 || result.Reason != "quality_fixed_rung" || hasDegradationWarningV3(result.Warnings, "bandwidth_cap_applied") {
		t.Fatalf("fixed rung under cap = %#v", result)
	}

	req.QualityPreference = "auto"
	result = ResolveQualityPolicyV3(req, source)
	if !result.RequiresTranscode || result.Height != 720 || result.PreservesSource {
		t.Fatalf("auto with cap = %#v", result)
	}
}

func TestStartRequestV3ValidationBoundsInnerLists(t *testing.T) {
	longValue := strings.Repeat("x", 65)
	cases := []struct {
		name   string
		mutate func(*StartRequestV3)
	}{
		{"video_decode_profile_count", func(r *StartRequestV3) {
			r.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{Codec: "h264", Hardware: true, Profiles: make([]string, 65)}}
		}},

		{"capability_dolby_vision_profiles", func(r *StartRequestV3) {
			r.Capabilities.HDRDetails = &HDRCapabilitiesV3{DolbyVisionProfiles: make([]int, 17)}
		}},

		{"invalid_dolby_vision_profile_level", func(r *StartRequestV3) {
			r.Capabilities.HDRDetails = &HDRCapabilitiesV3{DolbyVisionProfileLevels: []DolbyVisionProfileCapabilityV3{{Profile: 8, MaxLevel: 14}}}
		}},
		{"duplicate_dolby_vision_profile_level", func(r *StartRequestV3) {
			r.Capabilities.HDRDetails = &HDRCapabilitiesV3{DolbyVisionProfileLevels: []DolbyVisionProfileCapabilityV3{{Profile: 8, MaxLevel: 6}, {Profile: 8, MaxLevel: 7}}}
		}},

		{"invalid_dv8_base_layer_compatibility_id", func(r *StartRequestV3) {
			delivery := r.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
			delivery.DV8BaseLayerCompatibilityIDs = []int{16}
			r.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = delivery
		}},
		{"delivery_container_length", func(r *StartRequestV3) {
			delivery := r.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
			delivery.Containers = []string{longValue}
			r.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = delivery
		}},

		{"audio_track_id_length", func(r *StartRequestV3) {
			r.AudioTrackID = strings.Repeat("a", 129)
		}},
		{"native_subtitle_limitation_count", func(r *StartRequestV3) {
			setNativeSubtitleLimitationsV3(r, make([]string, 17))
		}},
	}
	for _, value := range cases {
		t.Run(value.name, func(t *testing.T) {
			req := validStartRequestV3()
			value.mutate(&req)
			if _, err := req.NormalizeAndValidate(); err == nil {
				t.Fatal("oversized capability accepted")
			}
		})
	}
}

// setNativeSubtitleLimitationsV3 gives r an otherwise valid original_http
// native_embedded entry with these limitations.
func setNativeSubtitleLimitationsV3(r *StartRequestV3, limitations []string) {
	delivery := r.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
	delivery.Subtitles.NativeEmbedded = []NativeEmbeddedSubtitleCapabilityV3{{Container: "mkv", Codecs: []string{"subrip"}, TrackIdentity: "container_track_id", Limitations: limitations}}
	r.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = delivery
}

// The media element and the browser engine share a codec list. A working
// 10-bit AV1 decoder must not opt an 8-bit-only HEVC decoder into HDR.
func TestPlanPlaybackV3ManagedRangeFollowsSourceCodec(t *testing.T) {
	req := clientManagedSDRRequestV3()
	req.ClientPlaybackContext.Device.Platform = "web"
	req.Capabilities.CodecsVideo = []string{"hevc", "av1"}
	direct := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
	direct.VideoCodecs = req.Capabilities.CodecsVideo
	direct.ValidatedClaims = []string{"client_managed_dynamic_range_av1_v1"}
	req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = direct

	file := detailedFixtureFileV3()
	if result := planFileV3(req, file); result.Plan != nil {
		t.Fatalf("HEVC inherited AV1 presentation: %s", ExplainPlannerResultV3(result))
	}
	file.CodecVideo, file.VideoTracks[0].Codec = "av1", "av1"
	result := planFileV3(req, file)
	if result.Plan == nil || result.Plan.Delivery != DeliveryOriginalHTTPV3 ||
		result.Plan.DecisionReason != decisionReasonClientManagedDynamicRangeV3 {
		t.Fatalf("want managed AV1, got %s", ExplainPlannerResultV3(result))
	}
}

// A browser that only decodes a codec in MediaSource lists it at the
// device level and on HLS. Empty lists must keep it off the media element.
func TestPlanPlaybackV3ExplicitEmptyCodecLists(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].VideoRange, file.VideoTracks[0].VideoRangeType = "SDR", "SDR"
	file.AudioTracks[0].Codec = "eac3"
	for _, empty := range []string{"audio", "video"} {
		req := clientManagedSDRRequestV3()
		req.ClientPlaybackContext.Device.Platform = "web"
		req.Capabilities.CodecsAudio = []string{"eac3"}
		for class, delivery := range req.ClientPlaybackContext.Deliveries {
			delivery.Features = []string{"explicit_codec_lists_v1"}
			delivery.VideoCodecs = []string{"hevc"}
			delivery.AudioDecodeCodecs = []string{"eac3"}
			if class != DeliveryClassHLSV3 {
				if empty == "audio" {
					delivery.AudioDecodeCodecs = nil
				} else {
					delivery.VideoCodecs = nil
				}
			}
			req.ClientPlaybackContext.Deliveries[class] = delivery
		}
		result := planFileV3(req, file)
		if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxHLSV3 || result.TranscodeAudio {
			t.Errorf("empty %s lists: want HLS copy, got %s", empty, ExplainPlannerResultV3(result))
		}
	}
}

func TestPlanPlaybackV3WebNativeHDR10BeforeManagedCopy(t *testing.T) {
	for _, tc := range []struct {
		name, audio    string
		hdr, nativeHLS bool
		want           DeliveryV3
	}{
		{"HDR native MP4", "aac", true, false, DeliveryRemuxProgressiveV3},
		{"native HLS keeps E-AC-3 on SDR", "eac3", false, true, DeliveryRemuxHLSV3},
		{"native HLS would convert audio", "truehd", true, true, DeliveryOriginalHTTPV3},
		{"SDR with AAC", "aac", false, true, DeliveryOriginalHTTPV3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := detailedFixtureFileV3()
			file.AudioTracks[0].Codec = tc.audio
			req := clientManagedSDRRequestV3()
			req.ClientPlaybackContext.Device.Platform = "web"
			req.Capabilities.HDR = tc.hdr
			req.Capabilities.CodecsAudio = []string{tc.audio}
			hdr := &HDRCapabilitiesV3{HDR10: true}
			req.ClientPlaybackContext.Output.HDRDetails = hdr
			direct := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
			direct.AudioDecodeCodecs = req.Capabilities.CodecsAudio
			direct.ValidatedClaims = []string{"client_managed_dynamic_range_hevc_v1"}
			req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = direct
			class := DeliveryClassProgressiveV3
			if tc.nativeHLS {
				class = DeliveryClassHLSV3
			}
			native := DeliveryCapabilityV3{
				Enabled: true, SupportedOnDevice: true, VideoCodecs: []string{"hevc"},
				AudioDecodeCodecs: []string{"aac", "eac3"}, HDRDetails: hdr, Features: []string{"explicit_codec_lists_v1"},
			}
			if tc.nativeHLS {
				native.Features = append(native.Features, ClientNativeHLSPlaybackV3)
			}
			req.ClientPlaybackContext.Deliveries = map[string]DeliveryCapabilityV3{DeliveryClassOriginalHTTPV3: direct, class: native}
			result := planFileV3(req, file)
			if result.Plan == nil || result.Plan.Delivery != tc.want || result.TranscodeAudio {
				t.Fatalf("want %s with original audio, got %s", tc.want, ExplainPlannerResultV3(result))
			}
		})
	}
}

func TestPlanPlaybackV3ClientManagedDynamicRangeClaimDoesNotTransferToPackagedDeliveries(t *testing.T) {
	for _, deliveryClass := range []string{DeliveryClassProgressiveV3, DeliveryClassHLSV3} {
		t.Run(deliveryClass, func(t *testing.T) {
			file := detailedFixtureFileV3()
			request := validStartRequestV3()
			request.Capabilities.VideoEvidence = EvidenceDeclaredV3
			request.Capabilities.AudioEvidence = EvidenceDeclaredV3
			request.Capabilities.HDR = false
			request.Capabilities.HDRDetails = &HDRCapabilitiesV3{}
			request.ClientPlaybackContext.Output.HDRDetails = &HDRCapabilitiesV3{}

			original := request.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
			original.ValidatedClaims = nil
			request.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = original
			packaged := request.ClientPlaybackContext.Deliveries[deliveryClass]
			packaged.ValidatedClaims = append(packaged.ValidatedClaims, ClaimClientManagedDynamicRangeV3)
			request.ClientPlaybackContext.Deliveries[deliveryClass] = packaged

			result := planFileV3(request, file)
			if result.Plan != nil {
				t.Fatalf("packaged delivery inherited the original-file claim: %s", ExplainPlannerResultV3(result))
			}
			if result.Terminal == nil || result.Terminal.Reason != "hdr_transcode_unsupported" {
				t.Fatalf("result = %s, want honest HDR terminal", ExplainPlannerResultV3(result))
			}
		})
	}
}

func TestPlanPlaybackV3ClientManagedDynamicRangeFailureDoesNotLoop(t *testing.T) {
	file := detailedFixtureFileV3()
	request := clientManagedSDRRequestV3()
	input := PlannerInputV3{
		Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
		Registry: testTransformationRegistryV3(),
	}

	first := PlanPlaybackV3(input)
	if first.Plan == nil || first.Plan.Delivery != DeliveryOriginalHTTPV3 {
		t.Fatalf("first = %s", ExplainPlannerResultV3(first))
	}
	input.AttemptedKeys = []string{PlanAttemptKeyV3(*first.Plan, request.ClientPlaybackContext.Output.OutputContextID, nil)}
	second := PlanPlaybackV3(input)
	if second.Terminal == nil || second.Terminal.Reason != "hdr_transcode_unsupported" {
		t.Fatalf("failed original route must terminate honestly until server tone mapping exists: %s", ExplainPlannerResultV3(second))
	}
}

func TestPlanPlaybackV3ClientManagedDynamicRangeFollowsDV7TransformationLadder(t *testing.T) {
	file := dv7WithELFixtureV3()
	hdr := &HDRCapabilitiesV3{HDR10: true, DolbyVisionProfiles: []int{8}}
	request := clientManagedDV7RequestV3(hdr, hdr, hdr,
		TransformationV3{Name: ClientDV7ToDV81V3, Executor: ExecutorClientV3, RecipeVersion: ClientDVTransformVersionV3},
		TransformationV3{Name: ClientDV7ToHDR10V3, Executor: ExecutorClientV3, RecipeVersion: ClientDVTransformVersionV3},
	)
	input := PlannerInputV3{
		Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
		Registry: NewTransformationRegistryV3(nil),
	}

	first := PlanPlaybackV3(input)
	if first.Plan == nil || first.Plan.DecisionReason != "client_dv7_to_dv81" {
		t.Fatalf("first = %s", ExplainPlannerResultV3(first))
	}
	input.AttemptedKeys = append(input.AttemptedKeys, first.Plan.PlanAttemptKey)

	second := PlanPlaybackV3(input)
	if second.Plan == nil || second.Plan.DecisionReason != "client_dv7_to_hdr10" {
		t.Fatalf("second = %s", ExplainPlannerResultV3(second))
	}
	input.AttemptedKeys = append(input.AttemptedKeys, second.Plan.PlanAttemptKey)

	third := PlanPlaybackV3(input)
	if third.Plan == nil || third.Plan.DecisionReason != decisionReasonClientManagedDynamicRangeV3 || len(third.Plan.Transformations) != 0 {
		t.Fatalf("third = %s", ExplainPlannerResultV3(third))
	}
	input.AttemptedKeys = append(input.AttemptedKeys, third.Plan.PlanAttemptKey)

	fourth := PlanPlaybackV3(input)
	if fourth.Terminal == nil || fourth.Terminal.Reason != "hdr_transcode_unsupported" {
		t.Fatalf("fourth = %s, want exhausted HDR terminal", ExplainPlannerResultV3(fourth))
	}
}

func TestPlanPlaybackV3ClientManagedDynamicRangeDoesNotBypassTransformationOutputLimits(t *testing.T) {
	file := dv7WithELFixtureV3()
	request := clientManagedDV7RequestV3(&HDRCapabilitiesV3{HDR10: true}, &HDRCapabilitiesV3{HDR10: true},
		&HDRCapabilitiesV3{HDR10: true, HDR10MaxWidth: 1920, HDR10MaxHeight: 1080},
		TransformationV3{Name: ClientDV7ToHDR10V3, Executor: ExecutorClientV3, RecipeVersion: ClientDVTransformVersionV3})

	result := PlanPlaybackV3(PlannerInputV3{
		Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
		Registry: NewTransformationRegistryV3(nil),
	})
	if result.Plan == nil || result.Plan.DecisionReason != decisionReasonClientManagedDynamicRangeV3 {
		t.Fatalf("delivery-level HDR limits did not reject the explicit HDR10 transformation: %s", ExplainPlannerResultV3(result))
	}
	if len(result.Plan.Transformations) != 0 {
		t.Fatalf("client-managed fallback unexpectedly retained a rejected transformation: %#v", result.Plan.Transformations)
	}
}

func validStartRequestV3() StartRequestV3 {
	return StartRequestV3{
		ProtocolVersion:            ProtocolV3,
		ClientFeatures:             []string{FeaturePlaybackPlanV3},
		FileID:                     42,
		ProfileID:                  "profile-1",
		PlaybackAttemptID:          "attempt-0001",
		QualityPreference:          "original",
		SubtitleFidelityPreference: SubtitleFidelityCompatibleV3,
		Capabilities:               ClientCodecCapabilitiesV3{VideoEvidence: EvidenceExactV3, AudioEvidence: EvidenceExactV3, CodecsVideo: []string{"hevc"}, CodecsAudio: []string{"aac"}, Containers: []string{"mkv"}, MaxResolution: "2160p"},
		ClientPlaybackContext: ClientPlaybackContextV3{ProtocolVersion: ProtocolV3, FormFactor: "tv", AppVersion: "test", Device: DeviceContextV3{Platform: "android", OSVersion: "15"}, Output: OutputContextV3{OutputContextID: "route-1"}, Deliveries: map[string]DeliveryCapabilityV3{
			DeliveryClassOriginalHTTPV3: {Enabled: true, SupportedOnDevice: true, Subtitles: DeliverySubtitleCapabilitiesV3{EmbeddedText: true, SidecarText: true}},
			DeliveryClassProgressiveV3:  {Enabled: true, SupportedOnDevice: true},
			DeliveryClassHLSV3:          {Enabled: true, SupportedOnDevice: true},
		}},
	}
}

func detailedFixtureFileV3() *models.MediaFile {
	return &models.MediaFile{ID: 42, FilePath: "/media/movie.mkv", Container: "mkv", CodecVideo: "hevc", CodecAudio: "aac", Resolution: "2160p", Bitrate: 60_000, AudioChannels: 2, VideoTracks: []models.VideoTrack{{Codec: "hevc", Profile: "Main 10", Level: 153, Width: 3840, Height: 2160, FrameRate: "24000/1001", Bitrate: 60_000, BitDepth: 10, VideoRange: "HDR", VideoRangeType: "HDR10", ColorRange: "tv"}}, AudioTracks: []models.AudioTrack{{Codec: "aac", Channels: 2, Layout: "stereo"}}}
}

func testTransformationRegistryV3() *TransformationRegistryV3 {
	return NewTransformationRegistryV3([]TransformationSpecV3{
		{Name: "audio_to_aac", Available: true},
		{Name: "video_to_h264", Available: true},
		{Name: "server_dv7_to_hdr10", Available: true},
	})
}

// replanFixtureV3 is a valid failure-recovery replan of validStartRequestV3
// whose replan, plan and plan-attempt ids carry the given suffix.
func replanFixtureV3(id string) ReplanRequestV3 {
	start := validStartRequestV3()
	return ReplanRequestV3{
		ProtocolVersion:       ProtocolV3,
		PlaybackAttemptID:     start.PlaybackAttemptID,
		ReplanRequestID:       "replan-" + id,
		FailedPlanID:          "plan:" + id,
		PlanAttemptID:         "plan-attempt-" + id,
		PlanAttemptKey:        "v3:0000000000000001",
		AttemptCount:          1,
		QualityPreference:     start.QualityPreference,
		Failure:               FailureV3{Classification: "parser_failure"},
		Capabilities:          start.Capabilities,
		ClientPlaybackContext: start.ClientPlaybackContext,
	}
}

// hevcMain10DecodeV3 is an exact hardware HEVC Main 10 decoder that covers
// the 4K detailedFixtureFileV3 source.
func hevcMain10DecodeV3() []VideoDecodeCapabilityV3 {
	return []VideoDecodeCapabilityV3{{Codec: "hevc", Profiles: []string{"main 10"}, Levels: []int{153}, BitDepths: []int{10}, MaxWidth: 3840, MaxHeight: 2160, MaxFrameRate: 60, MaxBitrateKbps: 80_000, Hardware: true}}
}

// hdr10ClientRequestV3 is validStartRequestV3 with hevcMain10DecodeV3 and
// HDR10 capability; withOutput also declares an HDR10 output.
func hdr10ClientRequestV3(withOutput bool) StartRequestV3 {
	req := validStartRequestV3()
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()
	req.Capabilities.HDRDetails = &HDRCapabilitiesV3{HDR10: true}
	if withOutput {
		req.ClientPlaybackContext.Output.HDRDetails = &HDRCapabilitiesV3{HDR10: true}
	}
	return req
}

// toneMapTestRegistryV3 advertises the versioned AAC, H.264 and HDR-to-SDR
// tone-map recipes.
func toneMapTestRegistryV3() *TransformationRegistryV3 {
	return NewTransformationRegistryV3([]TransformationSpecV3{
		{Name: TransformationAudioToAACV3, RecipeVersion: TransformationAudioToAACRecipeVersionV3, Available: true},
		{Name: TransformationVideoToH264V3, RecipeVersion: TransformationVideoToH264RecipeVersionV3, Available: true},
		{Name: TransformationHDRToSDRToneMapV3, RecipeVersion: TransformationHDRToSDRToneMapRecipeVersionV3, Available: true},
	})
}

// declaredRemuxFixtureV3 returns an SDR HEVC source with one audio track and a
// declared-evidence request that decodes AAC and the track's codec, offers no
// original_http, and limits progressive to mp4/HEVC and HLS to hlsVideo.
func declaredRemuxFixtureV3(track models.AudioTrack, progressiveAudio, hlsVideo, hlsAudio string) (*models.MediaFile, StartRequestV3) {
	file := detailedFixtureFileV3()
	file.CodecAudio = track.Codec
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.AudioTracks[0] = track

	req := validStartRequestV3()
	req.Capabilities.VideoEvidence = EvidenceDeclaredV3
	req.Capabilities.AudioEvidence = EvidenceDeclaredV3
	req.Capabilities.CodecsAudio = []string{"aac", track.Codec}
	delete(req.ClientPlaybackContext.Deliveries, DeliveryClassOriginalHTTPV3)
	progressive := req.ClientPlaybackContext.Deliveries[DeliveryClassProgressiveV3]
	progressive.Containers = []string{"mp4"}
	progressive.VideoCodecs = []string{"hevc"}
	progressive.AudioDecodeCodecs = []string{progressiveAudio}
	req.ClientPlaybackContext.Deliveries[DeliveryClassProgressiveV3] = progressive
	hls := req.ClientPlaybackContext.Deliveries[DeliveryClassHLSV3]
	hls.Containers = []string{"hls"}
	hls.VideoCodecs = []string{hlsVideo}
	hls.AudioDecodeCodecs = []string{hlsAudio}
	req.ClientPlaybackContext.Deliveries[DeliveryClassHLSV3] = hls
	return file, req
}

// firefoxPackagedRequestV3 is a declared-evidence Firefox desktop request that
// decodes only H.264 and AAC, packaged as progressive mp4 or HLS.
func firefoxPackagedRequestV3(userAgent string) StartRequestV3 {
	req := validStartRequestV3()
	req.Capabilities.VideoEvidence = EvidenceDeclaredV3
	req.Capabilities.AudioEvidence = EvidenceDeclaredV3
	req.ClientPlaybackContext.FormFactor = "desktop"
	req.ClientPlaybackContext.Device = DeviceContextV3{Platform: "web", PlatformDetails: map[string]string{"user_agent": userAgent}}
	req.Capabilities.CodecsVideo = []string{"h264"}
	req.Capabilities.CodecsAudio = []string{"aac"}
	req.Capabilities.Containers = []string{"mp4"}
	delete(req.ClientPlaybackContext.Deliveries, DeliveryClassOriginalHTTPV3)
	for delivery, container := range map[string]string{DeliveryClassProgressiveV3: "mp4", DeliveryClassHLSV3: "hls"} {
		capability := req.ClientPlaybackContext.Deliveries[delivery]
		capability.Containers = []string{container}
		capability.VideoCodecs = []string{"h264"}
		capability.AudioDecodeCodecs = []string{"aac"}
		req.ClientPlaybackContext.Deliveries[delivery] = capability
	}
	return req
}

// clientManagedSDRRequestV3 is a declared-evidence request on an SDR output
// whose original_http delivery (mkv, HEVC, AAC) carries the client-managed
// dynamic-range claim.
func clientManagedSDRRequestV3() StartRequestV3 {
	request := validStartRequestV3()
	request.Capabilities.VideoEvidence = EvidenceDeclaredV3
	request.Capabilities.AudioEvidence = EvidenceDeclaredV3
	request.Capabilities.HDR = false
	request.Capabilities.HDRDetails = &HDRCapabilitiesV3{}
	request.ClientPlaybackContext.Output.HDRDetails = &HDRCapabilitiesV3{}
	direct := request.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
	direct.Containers = []string{"mkv"}
	direct.VideoCodecs = []string{"hevc"}
	direct.AudioDecodeCodecs = []string{"aac"}
	direct.HDRDetails = &HDRCapabilitiesV3{}
	direct.ValidatedClaims = []string{ClaimClientManagedDynamicRangeV3}
	request.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = direct
	return request
}

// dv7WithELFixtureV3 is the 4K fixture as a Dolby Vision Profile 7 source
// whose enhancement layer type is unknown.
func dv7WithELFixtureV3() *models.MediaFile {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].DVProfile = 7
	file.VideoTracks[0].DVBLCompatID = 1
	file.VideoTracks[0].DVConfigPresent = true
	file.VideoTracks[0].DVBLCompatIDPresent = true
	file.VideoTracks[0].DVBLPresent = true
	file.VideoTracks[0].DVELPresent = true
	file.VideoTracks[0].DVEnhancementLayer = "unknown"
	file.VideoTracks[0].VideoRange = "DolbyVision"
	file.VideoTracks[0].VideoRangeType = "DOVIWithEL"
	return file
}

// planFileV3 plans req against file with transcoding (4K included) enabled
// and the standard test registry.
func planFileV3(req StartRequestV3, file *models.MediaFile) PlannerResultV3 {
	return PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3()})
}

// A source whose RPU ffmpeg cannot parse must lose the strip in the plan, not
// at the transport. The plan is what promises HDR10, and the durable session's
// RemuxDVMode — re-read by every later restart, seek and audio switch — is
// derived from it, so a plan that still names server_dv7_to_hdr10 puts the
// hanging filter back no matter what the start path did with it. With no
// tone-map recipe in the tree there is no route left for an HDR10-only client,
// and the terminal has to name the real cause.
func TestPlanPlaybackV3AbandonsStripForAnUnstrippableSource(t *testing.T) {
	file := unstrippableProfile7FixtureV3()
	req := hdr10OnlyProfile7RequestV3()
	registry := NewTransformationRegistryV3([]TransformationSpecV3{{Name: "server_dv7_to_hdr10", Available: true}})
	input := PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: registry}

	// Baseline: with a parseable RPU this is the validated HDR10 remux.
	if healthy := PlanPlaybackV3(input); healthy.Plan == nil || len(healthy.Plan.Transformations) != 1 || healthy.Plan.Transformations[0].Name != "server_dv7_to_hdr10" {
		t.Fatalf("the strip route regressed for a healthy source: %#v", healthy)
	}

	input.DVRPUStrippable = func() bool { return false }
	result := PlanPlaybackV3(input)
	if result.Plan != nil {
		t.Fatalf("a source that cannot be stripped was still planned onto a route: %#v", result.Plan)
	}
	if result.Terminal == nil || result.Terminal.Reason != "dv_conversion_unsupported" {
		t.Fatalf("terminal = %#v, want the Dolby Vision cause rather than a generic HDR message", result.Terminal)
	}
}

func TestPlanPlaybackV3ToneMapEscapeRequiresExecutableTranscode(t *testing.T) {
	file := unstrippableProfile7FixtureV3()
	registry := NewTransformationRegistryV3([]TransformationSpecV3{
		{Name: TransformationServerDV7HDR10V3, RecipeVersion: TransformationServerDV7HDR10RecipeVersionV3, Available: true},
		{Name: TransformationVideoToH264V3, RecipeVersion: TransformationVideoToH264RecipeVersionV3, Available: true},
		{Name: TransformationAudioToAACV3, RecipeVersion: TransformationAudioToAACRecipeVersionV3, Available: true},
		{Name: TransformationHDRToSDRToneMapV3, RecipeVersion: TransformationHDRToSDRToneMapRecipeVersionV3, Available: true},
	})
	capabilities := tonemap.Capabilities{{
		Mode: tonemap.ModeSoftware, Backend: tonemap.BackendSoftware, Filter: tonemap.SoftwareFilterBT2390,
		SourceKinds: []tonemap.SourceKind{tonemap.SourcePQ},
	}}

	for _, test := range []struct {
		name              string
		transcodeEnabled  bool
		removeHLSDelivery bool
		wantPlan          bool
	}{
		{name: "transcoding disabled"},
		{name: "HLS delivery unavailable", transcodeEnabled: true, removeHLSDelivery: true},
		{name: "usable transcode route", transcodeEnabled: true, wantPlan: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := hdr10OnlyProfile7RequestV3()
			if test.removeHLSDelivery {
				delete(req.ClientPlaybackContext.Deliveries, DeliveryClassHLSV3)
			}
			result := PlanPlaybackV3(PlannerInputV3{
				Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
				Settings: PlannerSettingsV3{
					TranscodeEnabled: test.transcodeEnabled, Allow4KTranscode: true, SoftwareToneMapEnabled: true,
				},
				Registry: registry, ToneMapCapabilities: capabilities,
				DVRPUStrippable: func() bool { return false },
			})
			if test.wantPlan {
				if result.Plan == nil || result.Plan.Delivery != DeliveryTranscodeHLSV3 {
					t.Fatalf("result = %s, want executable tone-map transcode", ExplainPlannerResultV3(result))
				}
				return
			}
			if result.Terminal == nil || result.Terminal.Reason != TerminalDVConversionUnsupportedV3 {
				t.Fatalf("terminal = %#v, want Dolby Vision conversion cause", result.Terminal)
			}
		})
	}
}

// The strip is a server capability, not the only one: a client that can do the
// conversion itself must still get its route, with the reason the server route
// was dropped attached.
func TestPlanPlaybackV3KeepsTheClientTransformWhenTheSourceCannotBeStripped(t *testing.T) {
	file := unstrippableProfile7FixtureV3()
	req := hdr10OnlyProfile7RequestV3()
	req.ClientFeatures = append(req.ClientFeatures, FeatureClientVideoTransforms)
	direct := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
	direct.Transformations = []TransformationV3{{Name: ClientDV7ToHDR10V3, Executor: "client", RecipeVersion: ClientDVTransformVersionV3}}
	req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = direct
	registry := NewTransformationRegistryV3([]TransformationSpecV3{{Name: "server_dv7_to_hdr10", Available: true}})

	result := PlanPlaybackV3(PlannerInputV3{
		Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: registry,
		DVRPUStrippable: func() bool { return false },
	})
	if result.Plan == nil {
		t.Fatalf("terminal = %#v, want the client-side transformation route", result.Terminal)
	}
	for _, transformation := range result.Plan.Transformations {
		if transformation.Name == "server_dv7_to_hdr10" {
			t.Fatalf("the unusable server strip survived: %#v", result.Plan.Transformations)
		}
	}
	if !hasDegradationWarningV3(result.Plan.DegradationWarnings, "dolby_vision_strip_unsupported_by_source") {
		t.Fatalf("the client was not told why the server route was dropped: %#v", result.Plan.DegradationWarnings)
	}
}

func unstrippableProfile7FixtureV3() *models.MediaFile {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].DVProfile = 7
	file.VideoTracks[0].DVBLCompatID = 6
	file.VideoTracks[0].DVConfigPresent = true
	file.VideoTracks[0].DVBLCompatIDPresent = true
	file.VideoTracks[0].DVBLPresent = true
	file.VideoTracks[0].DVRPUPresent = true
	file.VideoTracks[0].DVELPresent = false
	file.VideoTracks[0].DVEnhancementLayer = ""
	file.VideoTracks[0].VideoRange = "DolbyVision"
	file.VideoTracks[0].VideoRangeType = "DOVIWithEL"
	return file
}

func hdr10OnlyProfile7RequestV3() StartRequestV3 {
	req := validStartRequestV3()
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()
	req.Capabilities.HDRDetails = &HDRCapabilitiesV3{HDR10: true, DolbyVisionProfiles: []int{5, 8}}
	req.ClientPlaybackContext.Output.HDRDetails = req.Capabilities.HDRDetails
	return req
}

// The probe is expensive, so it must sit behind every cheap gate: a source
// nobody would strip anyway must never spawn one.
func TestPlanPlaybackV3DoesNotProbeWhenNoStripIsOnTheTable(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].BitDepth = 8
	req := validStartRequestV3()
	probed := false
	result := PlanPlaybackV3(PlannerInputV3{
		Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings:        PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
		Registry:        testTransformationRegistryV3(),
		DVRPUStrippable: func() bool { probed = true; return true },
	})
	if result.Plan == nil {
		t.Fatalf("terminal = %#v", result.Terminal)
	}
	if probed {
		t.Fatal("an ordinary SDR source paid for a Dolby Vision RPU probe")
	}
}

// availableQualities must publish useful same-class bitrate steps and every
// lower resolution step alongside the source-preserving "original" entry, and
// shrink to "original" alone when the transcode route cannot execute.
func TestPlanPlaybackV3PublishesAvailableQualities(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.VideoTracks[0].BitDepth = 8
	req := validStartRequestV3()
	req.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{Codec: "hevc", Profiles: []string{"main 10"}, Levels: []int{153}, BitDepths: []int{8}, MaxWidth: 3840, MaxHeight: 2160, MaxFrameRate: 60, MaxBitrateKbps: 80_000, Hardware: true}}

	result := planFileV3(req, file)
	if result.Plan == nil {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
	labels := make([]string, 0, len(result.Plan.AvailableQualities))
	for _, quality := range result.Plan.AvailableQualities {
		labels = append(labels, quality.Label)
	}
	want := []string{
		"original",
		QualityRung2160pHighV3, QualityRung2160pMediumV3, QualityRung2160pLowV3,
		QualityRung1080pHighV3, QualityRung1080pMediumV3, QualityRung1080pLowV3,
		QualityRung720pHighV3, QualityRung720pMediumV3, QualityRung720pLowV3,
		"480p", QualityRung480pLowV3, QualityRung360pV3,
	}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("labels = %v, want %v", labels, want)
	}
	if !result.Plan.AvailableQualities[0].PreservesSource || result.Plan.AvailableQualities[0].Height != 2160 {
		t.Fatalf("original entry = %#v", result.Plan.AvailableQualities[0])
	}
	if got := result.Plan.AvailableQualities[2]; got.BitrateKbps != 20_000 || got.DisplayName != "4K Medium" {
		t.Fatalf("4K Medium = %#v", got)
	}

	// Without an HLS delivery the ladder cannot execute: menu shrinks to
	// original only.
	noHLS := validStartRequestV3()
	noHLS.Capabilities.VideoDecode = req.Capabilities.VideoDecode
	delete(noHLS.ClientPlaybackContext.Deliveries, DeliveryClassHLSV3)
	result = PlanPlaybackV3(PlannerInputV3{Request: noHLS, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3()})
	if result.Plan == nil || len(result.Plan.AvailableQualities) != 1 || result.Plan.AvailableQualities[0].Label != "original" {
		t.Fatalf("no-HLS qualities = %#v (%s)", result.Plan, ExplainPlannerResultV3(result))
	}
}

// A 4K version that may not be transcoded offers the qualities its
// lower-resolution version serves: that version as it is, then the rungs a
// transcode of it can reach. Original stays the 4K version.
func TestAvailableQualitiesV3LowerVersionServes4KWithout4KTranscode(t *testing.T) {
	requested := SourceDescriptorV3{VideoCodec: "hevc", Width: 3840, Height: 2160, BitrateKbps: 69_000, DynamicRange: DynamicRangeHDR10V3}
	lower := SourceDescriptorV3{VideoCodec: "h264", Width: 1920, Height: 1080, BitrateKbps: 26_000, DynamicRange: DynamicRangeSDRV3}
	input := PlannerInputV3{
		Request:      validStartRequestV3(),
		Settings:     PlannerSettingsV3{TranscodeEnabled: true, HardwareToneMapEnabled: true},
		LowerVersion: &LowerVersionV3{Requested: requested, Lower: lower},
	}
	labels := func(qualities []AvailableQualityV3) []string {
		out := make([]string, 0, len(qualities))
		for _, quality := range qualities {
			out = append(out, quality.Label)
		}
		return out
	}

	// The planner may be planning either version; the menu is the same.
	for _, source := range []SourceDescriptorV3{requested, lower} {
		got := availableQualitiesV3(input, source)
		want := []string{
			QualityOriginalV3, "1080p",
			QualityRung1080pHighV3, QualityRung1080pMediumV3, QualityRung1080pLowV3,
			QualityRung720pHighV3, QualityRung720pMediumV3, QualityRung720pLowV3,
			"480p", QualityRung480pLowV3, QualityRung360pV3,
		}
		if !reflect.DeepEqual(labels(got), want) {
			t.Fatalf("labels = %v, want %v", labels(got), want)
		}
		if got[0].Height != 2160 || got[0].BitrateKbps != 69_000 || !got[0].PreservesSource {
			t.Fatalf("original entry = %#v, want the 4K version", got[0])
		}
		if got[1] != (AvailableQualityV3{Label: "1080p", DisplayName: "1080p", Height: 1080, BitrateKbps: 26_000}) {
			t.Fatalf("lower version entry = %#v", got[1])
		}
	}

	// A viewer who may not transcode can still switch to the lower version.
	restricted := input
	restricted.Settings.ViewerTranscodeDisabled = true
	if got := labels(availableQualitiesV3(restricted, requested)); !reflect.DeepEqual(got, []string{QualityOriginalV3, "1080p"}) {
		t.Fatalf("restricted viewer labels = %v", got)
	}

	// The 4K source's own ladder applies whenever the lower version is not
	// how lower qualities are reached.
	for name, mutate := range map[string]func(*PlannerInputV3){
		"4K transcode allowed": func(in *PlannerInputV3) { in.Settings.Allow4KTranscode = true },
		"transcode disabled":   func(in *PlannerInputV3) { in.Settings.TranscodeEnabled = false },
		"no HLS": func(in *PlannerInputV3) {
			in.Request = validStartRequestV3()
			delete(in.Request.ClientPlaybackContext.Deliveries, DeliveryClassHLSV3)
		},
	} {
		changed := input
		mutate(&changed)
		withoutLower := changed
		withoutLower.LowerVersion = nil
		if got, want := availableQualitiesV3(changed, requested), availableQualitiesV3(withoutLower, requested); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: qualities = %v, want the source ladder %v", name, labels(got), labels(want))
		}
	}
}

// The lower version is offered at the plain resolution that plays it
// unchanged, which needs a class whose height does not scale it down and a
// requested version tall enough that the same preference does not keep it.
func TestLowerVersionLabelV3(t *testing.T) {
	uhd := SourceDescriptorV3{Width: 3840, Height: 2160}
	cases := []struct {
		requested     SourceDescriptorV3
		width, height int
		want          string
	}{
		{uhd, 1920, 1080, "1080p"},
		{uhd, 1920, 800, "1080p"},
		{uhd, 1280, 720, "720p"},
		{uhd, 2560, 1440, ""},
		{uhd, 854, 480, ""},
		{uhd, 0, 0, ""},
		// A width-only 4K source fits a 1080p preference itself.
		{SourceDescriptorV3{Width: 3840, Height: 1080}, 1920, 1080, ""},
		{SourceDescriptorV3{Width: 3840, Height: 1080}, 1280, 720, "720p"},
	}
	for _, tc := range cases {
		got, ok := lowerVersionLabelV3(tc.requested, SourceDescriptorV3{Width: tc.width, Height: tc.height})
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("lowerVersionLabelV3(%dx%d, %dx%d) = %q, %v, want %q", tc.requested.Width, tc.requested.Height, tc.width, tc.height, got, ok, tc.want)
		}
	}
}

func TestAvailableQualitiesV3UnknownSourceHeightPublishesNoFixedRungs(t *testing.T) {
	request := validStartRequestV3()
	qualities := availableQualitiesV3(PlannerInputV3{
		Request:  request,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
	}, SourceDescriptorV3{VideoCodec: "h264", BitrateKbps: 8_000})
	if len(qualities) != 1 || qualities[0].Label != QualityOriginalV3 || !qualities[0].PreservesSource {
		t.Fatalf("unknown-height qualities = %#v, want original only", qualities)
	}
}

// TestAvailableQualitiesV3KeepsDirectHDRPlanningCapabilityLazy verifies direct
// HDR playback advertises configured lower-quality choices without probing an
// executor until the user selects one.
func TestAvailableQualitiesV3KeepsDirectHDRPlanningCapabilityLazy(t *testing.T) {
	capabilityCalls := 0
	input := PlannerInputV3{
		Request:  validStartRequestV3(),
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true, SoftwareToneMapEnabled: true},
		HLSRegistry: func() *TransformationRegistryV3 {
			capabilityCalls++
			return testTransformationRegistryV3()
		},
		HLSToneMapCapabilities: func() tonemap.Capabilities {
			capabilityCalls++
			return nil
		},
	}
	source := SourceDescriptorV3{Width: 3840, Height: 2160, BitrateKbps: 80_000, DynamicRange: DynamicRangeHDR10V3}
	if got := availableQualitiesV3(input, source); len(got) != 13 || got[0].Label != QualityOriginalV3 || got[1].Label != QualityRung2160pHighV3 {
		t.Fatalf("direct HDR qualities = %#v, want original plus compound ladder", got)
	}
	if capabilityCalls != 0 {
		t.Fatalf("direct HDR quality planning performed %d lazy capability lookups", capabilityCalls)
	}

	input.Settings.SoftwareToneMapEnabled = false
	if got := availableQualitiesV3(input, source); len(got) != 1 || got[0].Label != QualityOriginalV3 {
		t.Fatalf("disabled HDR tone-map qualities = %#v, want original only", got)
	}
	if capabilityCalls != 0 {
		t.Fatalf("disabled HDR quality planning performed %d lazy capability lookups", capabilityCalls)
	}
}

func TestAvailableQualitiesV3Cropped4KPublishesOnlyUsefulSameClassRungs(t *testing.T) {
	input := PlannerInputV3{
		Request:  validStartRequestV3(),
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
	}
	source := SourceDescriptorV3{Width: 3840, Height: 1540, BitrateKbps: 25_200}
	qualities := availableQualitiesV3(input, source)
	labels := make([]string, 0, len(qualities))
	for _, quality := range qualities {
		labels = append(labels, quality.Label)
	}
	want := []string{
		QualityOriginalV3,
		QualityRung2160pMediumV3, QualityRung2160pLowV3,
		QualityRung1080pHighV3, QualityRung1080pMediumV3, QualityRung1080pLowV3,
		QualityRung720pHighV3, QualityRung720pMediumV3, QualityRung720pLowV3,
		"480p", QualityRung480pLowV3, QualityRung360pV3,
	}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("cropped 4K labels = %v, want %v", labels, want)
	}
}

func audioOnlyFixtureFileV3() *models.MediaFile {
	return &models.MediaFile{ID: 77, BaseType: "audiobook", FilePath: "/media/audiobook.m4b", Container: "mp4", CodecAudio: "aac", Bitrate: 128, AudioChannels: 2, Duration: 39_600, AudioTracks: []models.AudioTrack{{Codec: "aac", Channels: 2, Layout: "stereo"}}}
}

func TestPlanPlaybackV3NonDefaultAudioSelectionRequiresScopedOriginalClaim(t *testing.T) {
	file := detailedFixtureFileV3()
	file.VideoTracks[0].VideoRange = "SDR"
	file.VideoTracks[0].VideoRangeType = "SDR"
	file.AudioTracks = []models.AudioTrack{
		{Codec: "aac", Channels: 2, Layout: "stereo", Default: true},
		{Codec: "aac", Channels: 2, Layout: "stereo"},
	}
	req := validStartRequestV3()
	req.Capabilities.VideoDecode = hevcMain10DecodeV3()

	result := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 1, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3()})
	if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxProgressiveV3 || result.PlayMethod != PlayRemux || result.TranscodeAudio {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
	packaged := req.ClientPlaybackContext.Deliveries[DeliveryClassProgressiveV3]
	packaged.ValidatedClaims = append(packaged.ValidatedClaims, ClaimClientSelectedAudioTrackV3)
	req.ClientPlaybackContext.Deliveries[DeliveryClassProgressiveV3] = packaged
	result = PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 1, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3()})
	if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxProgressiveV3 {
		t.Fatalf("packaged claim leaked into original eligibility: %s", ExplainPlannerResultV3(result))
	}
	direct := req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
	direct.ValidatedClaims = append(direct.ValidatedClaims, ClaimClientSelectedAudioTrackV3)
	req.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = direct
	result = PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 1, Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true}, Registry: testTransformationRegistryV3()})
	if result.Plan == nil || result.Plan.Delivery != DeliveryOriginalHTTPV3 || result.PlayMethod != PlayDirect || result.TranscodeAudio {
		t.Fatalf("claimed original selection = %s", ExplainPlannerResultV3(result))
	}
	if result.Plan.SelectedTracks.Audio == nil || result.Plan.SelectedTracks.Audio.Index == nil || *result.Plan.SelectedTracks.Audio.Index != 1 {
		t.Fatalf("selected audio = %#v", result.Plan.SelectedTracks.Audio)
	}
}

func TestPlanPlaybackV3AndroidMedia3FFmpegPayloadUsesOriginalMKV(t *testing.T) {
	codecs := []struct {
		name     string
		codec    string
		channels int
	}{
		{name: "TrueHD", codec: "truehd", channels: 8},
		{name: "DTS-HD", codec: "dts_hd", channels: 8},
		{name: "ALAC", codec: "alac", channels: 2},
	}
	for _, formFactor := range []string{"tv"} {
		for _, codec := range codecs {
			t.Run(formFactor+"/"+codec.name, func(t *testing.T) {
				tracks := []models.AudioTrack{{Codec: codec.codec, Channels: codec.channels, Default: true}}
				file, request := androidMedia3FFmpegFixtureV3(formFactor, tracks, []string{"aac", codec.codec}, codec.channels)
				selectAndroidAudioTrackV3(&request, file.ID, 0)

				result := planFileV3(request, file)
				if result.Plan == nil || result.Plan.Delivery != DeliveryOriginalHTTPV3 || result.PlayMethod != PlayDirect || result.TranscodeAudio {
					t.Fatalf("Android Media3/FFmpeg result = %s", ExplainPlannerResultV3(result))
				}
			})
		}
	}
}

func TestPlanPlaybackV3AndroidMedia3SelectsNonDefaultAudioAndSkipsFailedOriginal(t *testing.T) {
	tracks := []models.AudioTrack{
		{Codec: "aac", Channels: 2, Layout: "stereo", Language: "en", Default: true},
		{Codec: "truehd", Channels: 8, Layout: "7.1", Language: "ja"},
	}
	file, request := androidMedia3FFmpegFixtureV3("tv", tracks, []string{"aac", "truehd"}, 8)
	selectAndroidAudioTrackV3(&request, file.ID, 1)
	input := PlannerInputV3{
		Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 1,
		Settings: PlannerSettingsV3{TranscodeEnabled: true, Allow4KTranscode: true},
		Registry: testTransformationRegistryV3(),
	}

	direct := PlanPlaybackV3(input)
	if direct.Plan == nil || direct.Plan.Delivery != DeliveryOriginalHTTPV3 || direct.PlayMethod != PlayDirect {
		t.Fatalf("non-default Android audio did not direct play: %s", ExplainPlannerResultV3(direct))
	}
	if direct.Plan.SelectedTracks.Audio == nil || direct.Plan.SelectedTracks.Audio.Index == nil || *direct.Plan.SelectedTracks.Audio.Index != 1 {
		t.Fatalf("selected audio = %#v", direct.Plan.SelectedTracks.Audio)
	}

	input.AttemptedKeys = []string{direct.Plan.PlanAttemptKey}
	fallback := PlanPlaybackV3(input)
	if fallback.Plan == nil || fallback.Plan.Delivery != DeliveryRemuxHLSV3 || fallback.PlayMethod != PlayRemux || fallback.TargetVideoCodec != "copy" {
		t.Fatalf("typed-failure fallback = %s", ExplainPlannerResultV3(fallback))
	}
	if fallback.Plan.PlanAttemptKey == direct.Plan.PlanAttemptKey {
		t.Fatalf("fallback reused rejected route %q", fallback.Plan.PlanAttemptKey)
	}
	if fallback.Plan.SelectedTracks.Audio == nil || fallback.Plan.SelectedTracks.Audio.Index == nil || *fallback.Plan.SelectedTracks.Audio.Index != 1 {
		t.Fatalf("fallback selected audio = %#v", fallback.Plan.SelectedTracks.Audio)
	}
}

func TestPlanPlaybackV3AndroidMedia3AudioConstraintsFallBackToAAC(t *testing.T) {
	for _, test := range []struct {
		name           string
		maxChannels    int
		originalCodecs []string
		hlsCodecs      []string
		wantChannels   int
	}{
		{name: "output channel ceiling", maxChannels: 2, originalCodecs: []string{"aac", "truehd"}, hlsCodecs: []string{"aac", "truehd"}, wantChannels: 2},
		{name: "missing source decoder", maxChannels: 8, originalCodecs: []string{"aac"}, hlsCodecs: []string{"aac"}, wantChannels: 8},
	} {
		t.Run(test.name, func(t *testing.T) {
			tracks := []models.AudioTrack{{Codec: "truehd", Channels: 8, Layout: "7.1", Default: true}}
			file, request := androidMedia3FFmpegFixtureV3("mobile", tracks, []string{"aac", "truehd"}, test.maxChannels)
			original := request.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3]
			original.AudioDecodeCodecs = test.originalCodecs
			request.ClientPlaybackContext.Deliveries[DeliveryClassOriginalHTTPV3] = original
			hls := request.ClientPlaybackContext.Deliveries[DeliveryClassHLSV3]
			hls.AudioDecodeCodecs = test.hlsCodecs
			request.ClientPlaybackContext.Deliveries[DeliveryClassHLSV3] = hls
			selectAndroidAudioTrackV3(&request, file.ID, 0)

			result := planFileV3(request, file)
			if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxHLSV3 || result.PlayMethod != PlayRemux || result.TargetVideoCodec != "copy" || !result.TranscodeAudio || result.TargetAudioCodec != "aac" {
				t.Fatalf("constrained Android audio result = %s", ExplainPlannerResultV3(result))
			}
			if result.TargetAudioChannels <= 0 || result.TargetAudioChannels > test.wantChannels {
				t.Fatalf("target channels = %d, want <= %d", result.TargetAudioChannels, test.wantChannels)
			}
		})
	}
}

// A decodable, HLS-native surround track that only exceeds the delivery's
// channel ceiling needs an audio downmix, not a video transcode. The AAC
// conversion runs on the remux route, so it stays available with transcoding
// disabled.
func TestPlanPlaybackV3ChannelCeilingAdaptsAudioAndCopiesVideo(t *testing.T) {
	for _, test := range []struct {
		name         string
		codec        string
		channels     int
		layout       string
		maxChannels  int
		wantChannels int
	}{
		{name: "EAC3 5.1 to stereo", codec: "eac3", channels: 6, layout: "5.1(side)", maxChannels: 2, wantChannels: 2},
		{name: "EAC3 7.1 to 5.1", codec: "eac3", channels: 8, layout: "7.1", maxChannels: 6, wantChannels: 6},
	} {
		for _, transcodeEnabled := range []bool{true, false} {
			t.Run(test.name+"/transcode="+strconv.FormatBool(transcodeEnabled), func(t *testing.T) {
				tracks := []models.AudioTrack{{Codec: test.codec, Channels: test.channels, Layout: test.layout, Default: true}}
				file, request := androidMedia3FFmpegFixtureV3("tv", tracks, []string{"aac", test.codec}, test.maxChannels)
				selectAndroidAudioTrackV3(&request, file.ID, 0)

				result := PlanPlaybackV3(PlannerInputV3{
					Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
					Settings: PlannerSettingsV3{TranscodeEnabled: transcodeEnabled, Allow4KTranscode: true},
					Registry: testTransformationRegistryV3(),
				})
				if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxHLSV3 || result.PlayMethod != PlayRemux || result.TargetVideoCodec != codecCopyV3 {
					t.Fatalf("channel-limited result = %s", ExplainPlannerResultV3(result))
				}
				if !result.TranscodeAudio || result.TargetAudioCodec != audioCodecAACV3 || result.TargetAudioChannels != test.wantChannels {
					t.Fatalf("audio = transcode %t codec %q channels %d, want AAC %d", result.TranscodeAudio, result.TargetAudioCodec, result.TargetAudioChannels, test.wantChannels)
				}
				if names := SortedTransformationNamesV3(result.Plan.Transformations); len(names) != 1 || names[0] != TransformationAudioToAACV3 {
					t.Fatalf("transformations = %v, want only %s", names, TransformationAudioToAACV3)
				}
			})
		}
	}
}

// Under a server bitrate cap the audio-only adaptation stays a video copy when
// the source plus the AAC output provably fits, and otherwise needs the
// budgeted transcode.
func TestPlanPlaybackV3ChannelCeilingRemuxUnderServerBitrateCap(t *testing.T) {
	tracks := []models.AudioTrack{{Codec: "eac3", Channels: 6, Layout: "5.1(side)", Default: true}}
	file, request := androidMedia3FFmpegFixtureV3("tv", tracks, []string{"aac", "eac3"}, 2)
	// The file total counts the E-AC-3 track the video track's rate omits.
	file.VideoTracks[0].Bitrate = 11_000
	selectAndroidAudioTrackV3(&request, file.ID, 0)
	input := PlannerInputV3{
		Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: false}, Registry: testTransformationRegistryV3(),
		ServerBitrateCapKbps: 12_200, // 12,000 kbps file total + 192 kbps stereo AAC
	}
	result := PlanPlaybackV3(input)
	if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxHLSV3 || result.TargetVideoCodec != codecCopyV3 || result.TargetAudioChannels != 2 {
		t.Fatalf("fitting cap result = %s", ExplainPlannerResultV3(result))
	}

	input.ServerBitrateCapKbps = 12_100
	input.Settings.TranscodeEnabled = true
	result = PlanPlaybackV3(input)
	if result.Plan == nil || result.PlayMethod != PlayTranscode {
		t.Fatalf("tight cap result = %s, want budgeted transcode", ExplainPlannerResultV3(result))
	}
}

// A zero ceiling means unset everywhere: before planning, in the AAC layout
// choice, and in the finished-plan check.
// The server folds a lower client bandwidth cap into the effective cap, so an
// audio-converting remux has to fit that one, not only the administrator's.
func TestPlanPlaybackV3ChannelCeilingRemuxHonorsLowerClientCap(t *testing.T) {
	tracks := []models.AudioTrack{{Codec: "eac3", Channels: 6, Layout: "5.1(side)", Default: true}}
	file, request := androidMedia3FFmpegFixtureV3("tv", tracks, []string{"aac", "eac3"}, 2)
	file.VideoTracks[0].Bitrate = 11_000
	selectAndroidAudioTrackV3(&request, file.ID, 0)
	for _, test := range []struct {
		name      string
		clientCap int
		want      PlayMethod
	}{
		{name: "client cap fits", clientCap: 12_200, want: PlayRemux},
		{name: "client cap too tight", clientCap: 12_100, want: PlayTranscode},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := request
			request.BandwidthCapKbps = &test.clientCap
			result := PlanPlaybackV3(PlannerInputV3{
				Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
				Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3(),
				ServerBitrateCapKbps: 20_000,
			})
			if result.Plan == nil || result.PlayMethod != test.want {
				t.Fatalf("result = %s, want %s", ExplainPlannerResultV3(result), test.want)
			}
		})
	}
}

// A conversion forced only by the channel ceiling must not end playback when
// the remux executors lack AAC: the video transcode pool can still downmix.
func TestPlanPlaybackV3ChannelCeilingFallsBackToTranscodeWithoutRemuxAAC(t *testing.T) {
	tracks := []models.AudioTrack{{Codec: "eac3", Channels: 6, Layout: "5.1(side)", Default: true}}
	file, request := androidMedia3FFmpegFixtureV3("tv", tracks, []string{"aac", "eac3"}, 2)
	selectAndroidAudioTrackV3(&request, file.ID, 0)
	noAAC := NewTransformationRegistryV3([]TransformationSpecV3{{Name: "video_to_h264", Available: true}})
	result := PlanPlaybackV3(PlannerInputV3{
		Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: noAAC,
		ProgressiveRemuxRegistry: staticHLSRegistryV3(noAAC), HLSRemuxRegistry: staticHLSRegistryV3(noAAC),
		HLSVideoRegistry: staticHLSRegistryV3(testTransformationRegistryV3()),
	})
	if result.Plan == nil || result.PlayMethod != PlayTranscode || result.TargetAudioChannels > 2 {
		t.Fatalf("result = %s, want a stereo video transcode", ExplainPlannerResultV3(result))
	}
}

func TestPlanPlaybackV3ZeroChannelCeilingIsUnset(t *testing.T) {
	tracks := []models.AudioTrack{{Codec: "eac3", Channels: 6, Layout: "5.1(side)", Default: true}}
	file, request := androidMedia3FFmpegFixtureV3("tv", tracks, []string{"aac", "eac3"}, 2)
	for class, delivery := range request.ClientPlaybackContext.Deliveries {
		zero := 0
		delivery.MaxChannels = &zero
		request.ClientPlaybackContext.Deliveries[class] = delivery
	}
	selectAndroidAudioTrackV3(&request, file.ID, 0)
	result := PlanPlaybackV3(PlannerInputV3{
		Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
		Settings: PlannerSettingsV3{TranscodeEnabled: false}, Registry: testTransformationRegistryV3(),
	})
	if result.Plan == nil || result.Plan.Delivery != DeliveryOriginalHTTPV3 || result.PlayMethod != PlayDirect {
		t.Fatalf("zero ceiling result = %s", ExplainPlannerResultV3(result))
	}
}

// A per-codec ceiling caps only its codec: {"aac": 2} keeps an AAC conversion
// in stereo and refuses to copy multichannel AAC, while E-AC-3 5.1 is copied.
func TestPlanPlaybackV3CodecChannelCeiling(t *testing.T) {
	for _, test := range []struct {
		name         string
		track        models.AudioTrack
		wantDelivery DeliveryV3
		wantCodec    string
		wantChannels int
	}{
		{name: "TrueHD 7.1 converts to stereo AAC", track: models.AudioTrack{Codec: "truehd", Channels: 8, Layout: "7.1", Default: true}, wantDelivery: DeliveryRemuxHLSV3, wantCodec: audioCodecAACV3, wantChannels: 2},
		{name: "AAC 5.1 converts to stereo AAC", track: models.AudioTrack{Codec: "aac", Channels: 6, Layout: "5.1", Default: true}, wantDelivery: DeliveryRemuxHLSV3, wantCodec: audioCodecAACV3, wantChannels: 2},
		{name: "E-AC-3 5.1 plays as is", track: models.AudioTrack{Codec: "eac3", Channels: 6, Layout: "5.1(side)", Default: true}, wantDelivery: DeliveryOriginalHTTPV3, wantCodec: audioCodecEAC3, wantChannels: 6},
	} {
		t.Run(test.name, func(t *testing.T) {
			file, request := androidMedia3FFmpegFixtureV3("tv", []models.AudioTrack{test.track}, []string{"aac", "eac3"}, 0)
			for class, delivery := range request.ClientPlaybackContext.Deliveries {
				delivery.MaxChannelsByCodec = map[string]int{"aac": 2}
				request.ClientPlaybackContext.Deliveries[class] = delivery
			}
			selectAndroidAudioTrackV3(&request, file.ID, 0)
			result := PlanPlaybackV3(PlannerInputV3{
				Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
				Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3(),
			})
			if result.Plan == nil || result.Plan.Delivery != test.wantDelivery {
				t.Fatalf("result = %s, want %s", ExplainPlannerResultV3(result), test.wantDelivery)
			}
			recipe := result.Plan.EffectiveRecipe
			if recipe.AudioCodec != test.wantCodec || recipe.AudioChannels == nil || *recipe.AudioChannels != test.wantChannels {
				t.Fatalf("audio = %q %v, want %q %d", recipe.AudioCodec, recipe.AudioChannels, test.wantCodec, test.wantChannels)
			}
		})
	}
}

// Codec spellings of one codec merge to its lowest ceiling, and a ceiling
// outranks a spelling that leaves it unset.
func TestStartRequestV3NormalizesCodecChannelCeilings(t *testing.T) {
	request := validStartRequestV3()
	hls := request.ClientPlaybackContext.Deliveries[DeliveryClassHLSV3]
	hls.MaxChannelsByCodec = map[string]int{"aac": 2, "AAC": 0, "E-AC-3": 6, "eac3": 4, "ec-3": -1}
	request.ClientPlaybackContext.Deliveries[DeliveryClassHLSV3] = hls
	if _, err := request.NormalizeAndValidate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	got := request.ClientPlaybackContext.Deliveries[DeliveryClassHLSV3].MaxChannelsByCodec
	if want := map[string]int{"aac": 2, "eac3": 4}; !maps.Equal(got, want) {
		t.Fatalf("max_channels_by_codec = %v, want %v", got, want)
	}
}

func TestPlanPlaybackV3ProgressiveChannelCeilingAdaptsAudio(t *testing.T) {
	for _, test := range []struct {
		name         string
		codec        string
		channels     int
		layout       string
		decodable    bool
		maxChannels  int
		wantChannels int
	}{
		{name: "decodable EAC3 5.1 to stereo", codec: "eac3", channels: 6, layout: "5.1(side)", decodable: true, maxChannels: 2, wantChannels: 2},
		{name: "undecodable DTS 7.1 to 5.1", codec: "dts", channels: 8, layout: "7.1", maxChannels: 6, wantChannels: 6},
	} {
		t.Run(test.name, func(t *testing.T) {
			decode := []string{"aac"}
			if test.decodable {
				decode = append(decode, test.codec)
			}
			tracks := []models.AudioTrack{{Codec: test.codec, Channels: test.channels, Layout: test.layout, Default: true}}
			file, request := androidMedia3FFmpegFixtureV3("mobile", tracks, decode, test.maxChannels)
			request.Capabilities.Containers = append(request.Capabilities.Containers, "mp4")
			progressive := request.ClientPlaybackContext.Deliveries[DeliveryClassProgressiveV3]
			progressive.Enabled, progressive.SupportedOnDevice, progressive.FailureReason = true, true, ""
			request.ClientPlaybackContext.Deliveries[DeliveryClassProgressiveV3] = progressive
			selectAndroidAudioTrackV3(&request, file.ID, 0)

			result := PlanPlaybackV3(PlannerInputV3{
				Request: request, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
				Settings: PlannerSettingsV3{TranscodeEnabled: false}, Registry: testTransformationRegistryV3(),
			})
			if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxProgressiveV3 || result.PlayMethod != PlayRemux {
				t.Fatalf("progressive result = %s", ExplainPlannerResultV3(result))
			}
			if !result.TranscodeAudio || result.TargetAudioCodec != audioCodecAACV3 || result.TargetAudioChannels != test.wantChannels {
				t.Fatalf("audio = transcode %t codec %q channels %d, want AAC %d", result.TranscodeAudio, result.TargetAudioCodec, result.TargetAudioChannels, test.wantChannels)
			}
		})
	}
}

func androidMedia3FFmpegFixtureV3(
	formFactor string,
	audioTracks []models.AudioTrack,
	audioDecodeCodecs []string,
	maxChannels int,
) (*models.MediaFile, StartRequestV3) {
	file := &models.MediaFile{
		ID: 42, FilePath: "/media/movie.mkv", Container: "mkv", CodecVideo: "h264",
		CodecAudio: audioTracks[0].Codec, Resolution: "1080p", Bitrate: 12_000,
		AudioChannels: audioTracks[0].Channels,
		VideoTracks: []models.VideoTrack{{
			Codec: "h264", Profile: "High", Level: 41, Width: 1920, Height: 1080,
			FrameRate: "24000/1001", Bitrate: 12_000, BitDepth: 8, VideoRange: "SDR", VideoRangeType: "SDR",
		}},
		AudioTracks: audioTracks,
	}
	request := validStartRequestV3()
	request.FileID = file.ID
	request.Capabilities = ClientCodecCapabilitiesV3{
		VideoEvidence: EvidenceExactV3, AudioEvidence: EvidenceExactV3,
		CodecsVideo: []string{"h264"}, CodecsVideoHardware: []string{"h264"},
		CodecsAudio: audioDecodeCodecs, Containers: []string{"mkv", "matroska", "m3u8", "hls"},
		MaxResolution: "1080p",
		VideoDecode: []VideoDecodeCapabilityV3{{
			Codec: "h264", Profiles: []string{"high"}, Levels: []int{41}, BitDepths: []int{8},
			MaxWidth: 1920, MaxHeight: 1080, MaxFrameRate: 60, MaxBitrateKbps: 40_000, Hardware: true,
		}},
	}
	request.ClientPlaybackContext = ClientPlaybackContextV3{
		ProtocolVersion: ProtocolV3, FormFactor: formFactor, AppVersion: "1.0.0", AppBuild: "16", AppChannel: "beta",
		Device: DeviceContextV3{
			Platform: "android", OSVersion: "16", Manufacturer: "Android", Model: "Media3 device",
			PlatformDetails: map[string]string{"sdk_int": "36", "abis": "arm64-v8a"},
		},
		Output: OutputContextV3{CurrentSink: "local_output", SinkType: "local", OutputContextID: "route-1"},
		Deliveries: map[string]DeliveryCapabilityV3{
			DeliveryClassOriginalHTTPV3: {
				Enabled: true, SupportedOnDevice: true, Containers: []string{"mkv", "matroska"},
				VideoCodecs: []string{"h264"}, AudioDecodeCodecs: audioDecodeCodecs, MaxChannels: intPointerV3(maxChannels),
				Subtitles: DeliverySubtitleCapabilitiesV3{EmbeddedText: true, SidecarText: true, EmbeddedBitmap: true, SidecarBitmap: true},
				Features:  []string{"track_switching", "buffer_reporting"}, AuthHeaderRefresh: true,
				ValidatedClaims: []string{ClaimClientSelectedAudioTrackV3},
			},
			DeliveryClassProgressiveV3: {
				Enabled: false, SupportedOnDevice: false, FailureReason: "disabled_pending_seekable_transport",
				Containers:  []string{"mp4", "m4v", "webm", "mkv", "matroska"},
				VideoCodecs: []string{"h264"}, AudioDecodeCodecs: audioDecodeCodecs, MaxChannels: intPointerV3(maxChannels),
			},
			DeliveryClassHLSV3: {
				Enabled: true, SupportedOnDevice: true, Containers: []string{"m3u8", "hls"},
				VideoCodecs: []string{"h264"}, AudioDecodeCodecs: audioDecodeCodecs, MaxChannels: intPointerV3(maxChannels),
				Subtitles: DeliverySubtitleCapabilitiesV3{EmbeddedText: true, SidecarText: true, EmbeddedBitmap: true, SidecarBitmap: true},
				Features:  []string{"hls", ClientNativeHLSPlaybackV3, "track_switching", "buffer_reporting"}, AuthHeaderRefresh: true,
			},
		},
	}
	return file, request
}

func TestPlanPlaybackV3VideoRemuxHLSAudioCodecRouting(t *testing.T) {
	for _, test := range []struct {
		name               string
		hlsVideo           string
		wantDelivery       DeliveryV3
		wantTranscodeAudio bool
		wantAudioCodec     string
	}{
		{name: "HLS-only audio codec is preserved", hlsVideo: "hevc", wantDelivery: DeliveryRemuxHLSV3, wantAudioCodec: "copy"},
		{name: "progressive adapts when HLS video is unsupported", hlsVideo: "h264", wantDelivery: DeliveryRemuxProgressiveV3, wantTranscodeAudio: true, wantAudioCodec: "aac"},
	} {
		t.Run(test.name, func(t *testing.T) {
			file, req := declaredRemuxFixtureV3(models.AudioTrack{Codec: "eac3", Channels: 6, Layout: "5.1"}, "aac", test.hlsVideo, "eac3")

			result := PlanPlaybackV3(PlannerInputV3{
				Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0,
				Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3(),
			})
			if result.Plan == nil || result.Plan.Delivery != test.wantDelivery || result.TranscodeAudio != test.wantTranscodeAudio || result.TargetAudioCodec != test.wantAudioCodec {
				t.Fatalf("result = %s", ExplainPlannerResultV3(result))
			}
		})
	}
}

// A container mismatch on decodable audio is a remux, not a conversion, and a
// client with neither route left gets an honest terminal. An audio-only file
// with no probed audio codec keeps its own metadata terminal.
func TestPlanPlaybackV3AudioOnlyRemuxesForeignContainerAndTerminals(t *testing.T) {
	file := audioOnlyFixtureFileV3()
	file.Container = "ogg"
	file.FilePath = "/media/audiobook.ogg"
	req := validStartRequestV3()
	req.FileID = file.ID
	req.Capabilities.Containers = []string{"mp4"}

	result := PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3()})
	if result.Plan == nil || result.Plan.Delivery != DeliveryRemuxProgressiveV3 || result.TranscodeAudio {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
	if result.Plan.DecisionReason != "container_normalization" {
		t.Fatalf("decision reason = %q", result.Plan.DecisionReason)
	}

	progressiveless := validStartRequestV3()
	progressiveless.FileID = file.ID
	progressiveless.Capabilities.Containers = []string{"mkv"}
	delete(progressiveless.ClientPlaybackContext.Deliveries, DeliveryClassProgressiveV3)
	result = PlanPlaybackV3(PlannerInputV3{Request: progressiveless, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3()})
	if result.Terminal == nil || result.Terminal.Reason != "adaptation_unavailable" {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}

	unprobed := audioOnlyFixtureFileV3()
	unprobed.CodecAudio = ""
	unprobed.AudioTracks = nil
	result = PlanPlaybackV3(PlannerInputV3{Request: req, RequestedFile: unprobed, EffectiveFile: unprobed, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3()})
	if result.Terminal == nil || result.Terminal.Reason != "source_metadata_incomplete" {
		t.Fatalf("result = %s", ExplainPlannerResultV3(result))
	}
}

// Loop prevention applies to audio-only routes exactly like video routes: an
// attempted original route falls to the conversion remux, and an exhausted
// route family terminals.
func TestPlanPlaybackV3AudioOnlyHonorsAttemptedKeys(t *testing.T) {
	file := audioOnlyFixtureFileV3()
	req := validStartRequestV3()
	req.FileID = file.ID
	req.Capabilities.Containers = []string{"mp4"}
	input := PlannerInputV3{Request: req, RequestedFile: file, EffectiveFile: file, AudioTrackIndex: 0, Settings: PlannerSettingsV3{TranscodeEnabled: true}, Registry: testTransformationRegistryV3()}

	first := PlanPlaybackV3(input)
	if first.Plan == nil || first.Plan.Delivery != DeliveryOriginalHTTPV3 {
		t.Fatalf("first = %s", ExplainPlannerResultV3(first))
	}
	input.AttemptedKeys = []string{first.Plan.PlanAttemptKey}
	second := PlanPlaybackV3(input)
	if second.Plan == nil || second.Plan.Delivery != DeliveryRemuxProgressiveV3 {
		t.Fatalf("second = %s", ExplainPlannerResultV3(second))
	}
	input.AttemptedKeys = append(input.AttemptedKeys, second.Plan.PlanAttemptKey)
	third := PlanPlaybackV3(input)
	if third.Terminal == nil || third.Terminal.Reason != "adaptation_exhausted" {
		t.Fatalf("third = %s", ExplainPlannerResultV3(third))
	}
}

// A rounded width can exceed the decoder limit by two pixels. In that
// case keep both the requested ceiling and the decoder's bitrate limit.
func TestExplicitQualityDescribesEncodedFrame(t *testing.T) {
	for _, tc := range []struct {
		quality                              string
		sourceWidth, sourceHeight, fps       int
		maxWidth, maxHeight, maxFPS, maxKbps int
		width, height                        int
	}{
		{"480p", 1920, 1080, 24, 1920, 1080, 60, 8000, 854, 480},
		{QualityRung480pLowV3, 1920, 1080, 24, 852, 480, 30, 600, 850, 478},
		{QualityRung360pV3, 1920, 1078, 24, 640, 360, 30, 3000, 638, 358},
		{QualityRung1080pLowV3, 1920, 1079, 24, 1920, 1080, 60, 8000, 1918, 1078},
		{QualityRung2160pLowV3, 4096, 2161, 24, 4096, 2160, 30, 40000, 3840, 2026},
		{"480p", 1912, 1080, 60, 1280, 640, 30, 900, 846, 478},
		{"480p", 1920, 1080, 24, 640, 360, 30, 300, 640, 360},
	} {
		t.Run(tc.quality, func(t *testing.T) {
			in := hevcTranscodePlannerInputV3(false, false, false)
			in.Settings.Allow4KTranscode = true
			in.EffectiveFile.Bitrate = 30000
			track := &in.EffectiveFile.VideoTracks[0]
			track.Width, track.Height, track.Bitrate = tc.sourceWidth, tc.sourceHeight, 30000
			track.FrameRate = fmt.Sprintf("%d/1", tc.fps)
			in.Request.QualityPreference = tc.quality
			in.Request.Capabilities.CodecsVideo = []string{"h264"}
			in.Request.Capabilities.VideoEvidence = EvidenceExactV3
			in.Request.Capabilities.VideoDecode = []VideoDecodeCapabilityV3{{
				Codec: "h264", Profiles: []string{"high"}, BitDepths: []int{8}, Hardware: true,
				MaxWidth: tc.maxWidth, MaxHeight: tc.maxHeight, MaxFrameRate: float64(tc.maxFPS), MaxBitrateKbps: tc.maxKbps,
			}}
			result := PlanPlaybackV3(in)
			if result.Plan == nil || result.PlayMethod != PlayTranscode {
				t.Fatal(ExplainPlannerResultV3(result))
			}
			recipe := result.Plan.EffectiveRecipe
			if optionalValueV3(recipe.Width) != tc.width || optionalValueV3(recipe.Height) != tc.height || result.TargetResolution != heightLabel(tc.height) {
				t.Errorf("planned %dx%d at %q, want %dx%d", optionalValueV3(recipe.Width), optionalValueV3(recipe.Height), result.TargetResolution, tc.width, tc.height)
			}
			if tc.maxKbps == 300 && result.Plan.ActiveQuality != QualityRung360pV3 {
				t.Errorf("expected the delivered 360p menu entry, got %q", result.Plan.ActiveQuality)
			}
			if result.TargetBitrateKbps > tc.maxKbps {
				t.Errorf("video rate %d exceeds decoder limit %d", result.TargetBitrateKbps, tc.maxKbps)
			}
		})

	}
}
