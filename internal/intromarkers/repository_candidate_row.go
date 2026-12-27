package intromarkers

import (
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Silo-Server/silo-server/internal/models"
)

// candidateRow scans one candidate row. The JSON columns are read in the
// driver's memory and decoded into slices each row reuses, keeping only the
// fields detection reads: a page holds thousands of rows, and their probe
// metadata is many times larger than what is kept of it.
type candidateRow struct {
	candidate                                   Candidate
	chapters, audio, subtitles, sidecars, video pgtype.DriverBytes
	chapterBounds                               []chapterBounds
	audioTracks                                 []audioTrackLanguage
	embeddedSubtitles                           []embeddedSubtitle
	sidecarSubtitles                            []sidecarSubtitle
	inventory                                   signatureParts
}

// destinations are the scan destinations of the candidate columns, which stay
// valid for every row.
func (r *candidateRow) destinations() []any {
	c := &r.candidate
	return []any{
		&c.FileID,
		&c.EpisodeID,
		&c.SeasonID,
		&c.MediaFolderID,
		&c.FilePath,
		&c.FileHash,
		&c.FileSize,
		&c.DurationSeconds,
		&c.PresentationGroupKey,
		&c.EditionKey,
		&r.chapters,
		&r.audio,
		&r.subtitles,
		&r.sidecars,
		&c.IntroStart,
		&c.IntroEnd,
		&c.IntroMarkersSource,
		&c.IntroMarkersConfidence,
		&c.IntroMarkersAlgorithm,
		&c.IntroMarkersDetectedAt,
		&c.ProviderIntros,
		&c.CreditsStart,
		&c.CreditsEnd,
		&c.CreditsMarkersSource,
		&c.CreditsMarkersConfidence,
		&c.CreditsMarkersAlgorithm,
		&c.PreviewStart,
		&c.MarkersSource,
		&c.ContentID,
		&c.ExtraID,
		&c.SeasonNumber,
		&c.EpisodeNumber,
		&c.FileModifiedAt,
		&c.MarkersInvalidatedAt,
		&c.CodecVideo,
		&c.CodecAudio,
		&r.video,
	}
}

// decode fills the candidate from the row's JSON columns.
func (r *candidateRow) decode() error {
	c := &r.candidate
	c.ChaptersHash = chaptersHash(r.chapters)
	if err := decodeReused(r.chapters, &r.chapterBounds); err != nil {
		return fmt.Errorf("unmarshaling chapters for file %d: %w", c.FileID, err)
	}
	if len(r.chapterBounds) > 0 {
		c.Chapters = make([]models.MediaChapter, len(r.chapterBounds))
		for i, chapter := range r.chapterBounds {
			c.Chapters[i] = models.MediaChapter{Title: chapter.Title, StartSeconds: chapter.StartSeconds, EndSeconds: chapter.EndSeconds}
		}
	}
	if err := decodeReused(r.audio, &r.audioTracks); err != nil {
		return fmt.Errorf("unmarshaling audio tracks for file %d: %w", c.FileID, err)
	}
	c.AudioLanguage = effectiveAudioLanguage(r.audioTracks)
	// The bit depth only shapes a hardware decode, so a video track that
	// does not parse leaves it unknown rather than failing the scan.
	var video struct {
		BitDepth    int    `json:"bit_depth"`
		PixelFormat string `json:"pixel_format"`
		Profile     string `json:"profile"`
	}
	if len(r.video) > 0 && json.Unmarshal(r.video, &video) == nil {
		c.VideoBitDepth = models.NormalizeVideoBitDepth(video.BitDepth, video.PixelFormat, video.Profile)
	}
	if err := decodeReused(r.subtitles, &r.embeddedSubtitles); err != nil {
		return fmt.Errorf("unmarshaling subtitle tracks for file %d: %w", c.FileID, err)
	}
	if err := decodeReused(r.sidecars, &r.sidecarSubtitles); err != nil {
		return fmt.Errorf("unmarshaling external subtitles for file %d: %w", c.FileID, err)
	}
	c.SubtitleInventory = subtitleInventory(&r.inventory, r.embeddedSubtitles, r.sidecarSubtitles)
	return nil
}

// chapterBounds are the fields of a stored models.MediaChapter detection and
// the marker writer's chapter check read.
type chapterBounds struct {
	Title        string  `json:"title"`
	StartSeconds float64 `json:"start_seconds"`
	EndSeconds   float64 `json:"end_seconds"`
}

// decodeReused decodes a JSON array into the memory of values, which is left
// empty when raw holds no array. It clears that memory first: the decoder
// leaves a field an element does not name as it found it.
func decodeReused[T any](raw []byte, values *[]T) error {
	clear((*values)[:cap(*values)])
	*values = (*values)[:0]
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, values)
}

// scanCandidates scans candidates from rows. A query that selects more
// columns after the candidate columns passes their destinations as extra;
// after the scan they hold the last row's values.
