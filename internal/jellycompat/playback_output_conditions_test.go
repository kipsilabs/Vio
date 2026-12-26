package jellycompat

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
)

// An encode is sized by the source, not by a client's generous ceiling, but
// only a ceiling the source really exceeds is reported as a bitrate problem or
// lowers the resolution.
func TestEncodeTargetStopsAtTheSourceRate(t *testing.T) {
	h := &PlaybackHandler{codec: NewResourceIDCodec()}
	for _, tc := range []struct {
		name           string
		codec          string
		sourceKbps     int
		videoKbps      int
		maxBitrate     int64
		wantKbps       int
		wantResolution string
		wantReason     string
	}{
		{name: "ceiling far above the source", codec: "mpeg2video", sourceKbps: 23_400, maxBitrate: 120_000_000, wantKbps: 23_400, wantReason: videoCodecNotSupportedReason},
		{name: "the video track's rate leaves out the audio", codec: "mpeg2video", sourceKbps: 7000, videoKbps: 2900, maxBitrate: 120_000_000, wantKbps: 2900, wantReason: videoCodecNotSupportedReason},
		{name: "a track rate above the file's is ignored", codec: "mpeg2video", sourceKbps: 9000, videoKbps: 38_000, maxBitrate: 120_000_000, wantKbps: 9000, wantReason: videoCodecNotSupportedReason},
		{name: "a track rate far below the file's is ignored", codec: "mpeg2video", sourceKbps: 20_000, videoKbps: 50, maxBitrate: 120_000_000, wantKbps: 20_000, wantReason: videoCodecNotSupportedReason},
		{name: "a tiny source stops at the encoder's minimum", codec: "mpeg2video", sourceKbps: 30, maxBitrate: 120_000_000, wantKbps: compatMinEncodeKbps, wantReason: videoCodecNotSupportedReason},
		{name: "low-bitrate source keeps its size", codec: "mpeg2video", sourceKbps: 1500, maxBitrate: 120_000_000, wantKbps: 1500, wantReason: videoCodecNotSupportedReason},
		{name: "HEVC source gets H.264 headroom", codec: "hevc", sourceKbps: 6000, maxBitrate: 120_000_000, wantKbps: 10_000, wantReason: videoCodecNotSupportedReason},
		{name: "ceiling below the source still wins", codec: "mpeg2video", sourceKbps: 23_400, maxBitrate: 8_820_000, wantKbps: 8187, wantReason: "VideoBitrateNotSupported"},
		{name: "unknown source rate targets the ceiling", codec: "mpeg2video", maxBitrate: 8_820_000, wantKbps: 8187, wantReason: videoCodecNotSupportedReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version := catalog.FileVersion{
				FileID: 42, Container: "mkv", CodecVideo: tc.codec, CodecAudio: "aac", Bitrate: tc.sourceKbps, Resolution: "1080p",
				VideoTracks: []models.VideoTrack{{Codec: tc.codec, Width: 1920, Height: 1080, FrameRate: "24", Bitrate: tc.videoKbps}},
				AudioTracks: []models.AudioTrack{{Codec: "aac", Channels: 2}},
			}
			profile := DeviceProfile{
				TranscodingProfiles: []TranscodingProfile{{Type: "Video", Protocol: "hls", Container: "ts", VideoCodec: "h264", AudioCodec: "aac"}},
			}
			req := playbackInfoRequest{EnableDirectPlay: new(false), EnableDirectStream: new(false), MaxStreamingBitrate: tc.maxBitrate}
			source := h.buildPlaybackSource("item", "play", version, profile, req, true)
			if !source.SupportsTranscoding || source.TargetBitrateKbps != tc.wantKbps || source.TargetResolution != tc.wantResolution {
				t.Fatalf("transcoding=%v target=%d kbps at %q, want %d kbps at %q", source.SupportsTranscoding, source.TargetBitrateKbps, source.TargetResolution, tc.wantKbps, tc.wantResolution)
			}
			if reasons := compatTranscodeReasons(source); reasons[0] != tc.wantReason {
				t.Fatalf("reasons = %v, want %s", reasons, tc.wantReason)
			}
		})
	}
}

// A client that lists the source codecs only for MPEG-TS gets a copy in MPEG-TS
// instead of an encode. fMP4 stays the default when the client offers it.
func TestHLSCopyPackagesForTheContainerTheClientLists(t *testing.T) {
	const tsOnly, mp4Too = "ts", "mp4,ts"
	h := &PlaybackHandler{codec: NewResourceIDCodec()}
	for _, tc := range []struct {
		name         string
		video, audio string
		fileAudio    string
		containers   string
		wantCopy     bool
		wantTS       bool
		wantAudioAAC bool
	}{
		{name: "TS only", video: "h264", audio: "aac", containers: tsOnly, wantCopy: true, wantTS: true},
		{name: "fMP4 offered", video: "h264", audio: "aac", containers: mp4Too, wantCopy: true},
		{name: "HEVC in TS", video: "hevc", audio: "aac", containers: tsOnly, wantCopy: true, wantTS: true},
		{name: "TS cannot carry the audio", video: "h264", audio: "flac", containers: tsOnly, wantCopy: true, wantTS: true, wantAudioAAC: true},
		{name: "untagged track is judged by the file codec", video: "h264", fileAudio: "flac", containers: tsOnly, wantCopy: true, wantTS: true, wantAudioAAC: true},
		{name: "unlisted video encodes", video: "vc1", audio: "aac", containers: tsOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fileAudio := tc.audio
			if tc.fileAudio != "" {
				fileAudio = tc.fileAudio
			}
			version := catalog.FileVersion{
				FileID: 42, Container: "mkv", CodecVideo: tc.video, CodecAudio: fileAudio, Bitrate: 8000, Resolution: "1080p",
				VideoTracks: []models.VideoTrack{{Codec: tc.video, BitDepth: 8, Width: 1920, Height: 1080, FrameRate: "24"}},
				AudioTracks: []models.AudioTrack{{Codec: tc.audio, Channels: 2, Default: true}},
			}
			var profile DeviceProfile
			for _, container := range strings.Split(tc.containers, ",") {
				profile.TranscodingProfiles = append(profile.TranscodingProfiles, TranscodingProfile{
					Type: "Video", Protocol: "hls", Container: container, VideoCodec: "h264,hevc", AudioCodec: "aac,flac",
				})
			}
			source := h.buildPlaybackSource("item", "play", version, profile, playbackInfoRequest{EnableDirectPlay: new(false)}, true)
			if !source.SupportsTranscoding {
				t.Fatal("no playable route")
			}
			if source.HLSRemux != tc.wantCopy || source.hlsRemuxInTS != tc.wantTS || source.TranscodeAudio != tc.wantAudioAAC {
				t.Fatalf("copy=%v ts=%v audio encode=%v, want %v %v %v", source.HLSRemux, source.hlsRemuxInTS, source.TranscodeAudio, tc.wantCopy, tc.wantTS, tc.wantAudioAAC)
			}
		})
	}
}
