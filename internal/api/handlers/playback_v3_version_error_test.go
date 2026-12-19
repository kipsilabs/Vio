package handlers

import (
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// When no alternate version plays, start must keep the requested version's
// non-retryable refusal instead of replacing it with a sibling's retryable
// failure.
func TestStartV3KeepsRequestedVersionErrorWhenNoAlternatePlays(t *testing.T) {
	source := v3HandlerFixtureFile(t)
	source.CodecVideo = "hevc"
	source.VideoTracks = []models.VideoTrack{{
		Codec: "hevc", Profile: "main", Level: 41, Width: 1920, Height: 1080,
		FrameRate: "24000/1001", Bitrate: 8_000, BitDepth: 8, VideoRange: videoRangeSDR, VideoRangeType: videoRangeSDR,
	}}
	alternateValue := *source
	alternate := &alternateValue
	alternate.ID = 84
	alternate.CodecVideo = ""
	alternate.VideoTracks = nil

	files := map[int]*models.MediaFile{source.ID: source, alternate.ID: alternate}
	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), mapPlaybackFileResolver{files: files})
	handler.FileVersionFetcher = testPlaybackFileVersionFetcher{byContent: map[string][]*models.MediaFile{
		source.ContentID: {source, alternate},
	}}
	handler.PlaybackConfig = playbackTestConfigNoTranscode(t.TempDir())
	handler.ItemAccess = allowAllPlaybackItemAccess{}

	start := v3HandlerStartRequest()
	start.QualityPreference = "auto"
	start.ClientPlaybackContext.Deliveries[playback.DeliveryClassHLSV3] = playback.DeliveryCapabilityV3{Enabled: true, SupportedOnDevice: true}
	response, err := handler.startPlaybackV2ForTest(t, start)
	if err != nil {
		t.Fatal(err)
	}
	if response.Terminal == nil || response.Terminal.Reason != "transcoding_disabled" || response.Terminal.Retryable {
		t.Fatalf("terminal = %+v, want non-retryable transcoding_disabled", response.Terminal)
	}
}
