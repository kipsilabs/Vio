package downloadprepare

import (
	"strings"

	"github.com/Silo-Server/silo-server/internal/nodepool"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// JobKind classes the preparation by the work it does.
func (r Request) JobKind() nodepool.JobKind {
	transcodeVideo := !r.AudioOnly && !strings.EqualFold(strings.TrimSpace(r.TargetCodecVideo), "copy")
	transcodeAudio := playback.TranscodesAudio(r.TargetCodecAudio)
	if r.PreparedTracks != nil {
		transcodeAudio = !r.PreparedTracks.AllAudioCopied()
	}
	return nodepool.StreamJobKind(transcodeVideo, transcodeAudio)
}
