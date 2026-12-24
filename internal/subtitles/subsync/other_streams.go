package subsync

import (
	"context"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/subtitles"
)

// otherStream is what alignOtherStreams found on one of the file's streams.
type otherStream struct {
	// heard says a stream could be read, matched that the cues follow it.
	heard, matched bool
	alignment      Alignment
	// alignErr is Align's error for a stream that was heard.
	alignErr   error
	executedOn string
}

// alignOtherStreams aligns the cues against the file's other audio streams,
// in the order fallbackAudioStreams ranks them, and returns the first that
// matches, else the first it could read. A stream the file itself can't
// decode is skipped. Any other read failure (no node, a busy host, a canceled
// run, a storage error loading cached speech) means the subtitle was never
// heard against that stream, so when no stream matches, the first such error
// is returned, with where that stream ran, and the job fails with it rather
// than ending no_match or no_audio. Each stream reports its phases and decode
// progress as the planned stream does.
func (s *Service) alignOtherStreams(ctx context.Context, r *run, file *models.MediaFile, used speechPlan, cues []subtitles.SubtitleCue, decoded func(done, total int)) (otherStream, error) {
	runtime := time.Duration(used.Runtime * float64(time.Second))
	background := r.job.Trigger == TriggerAuto
	var first otherStream
	var unread error
	var unreadOn string
	for _, stream := range fallbackAudioStreams(file.AudioTracks, r.subject.language, used.AudioStream) {
		if err := ctx.Err(); err != nil {
			return otherStream{executedOn: unreadOn}, err
		}
		plan, err := planSpeechStream(file, stream)
		if err != nil {
			break
		}
		r.report(ctx, PhaseAnalyzing, 0)
		windows, _, executedOn, err := s.speechForPlan(ctx, file, plan, background, decoded)
		if err != nil {
			if unread == nil && failureOf(err) != FailureNoAudio {
				unread, unreadOn = err, executedOn
			}
			continue
		}
		r.report(ctx, PhaseMatching, matchingStart)
		alignment, err := Align(windows, cues)
		found := otherStream{heard: true, alignment: alignment, alignErr: err, executedOn: executedOn}
		if err == nil && Decide(alignment, r.subject.timing, runtime) != StatusNoMatch {
			found.matched = true
			return found, nil
		}
		if !first.heard {
			first = found
		}
	}
	if unread != nil {
		return otherStream{executedOn: unreadOn}, unread
	}
	return first, nil
}
