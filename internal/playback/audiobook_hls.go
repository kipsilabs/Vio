package playback

// AudiobookFile is one file of a book that TranscodeOpts.AudiobookFiles plays
// as part of a single timeline.
type AudiobookFile struct {
	// MediaFileID is the file's catalog row. A transcode node is granted
	// each file by it; FFmpeg never reads it.
	MediaFileID int `json:"media_file_id,omitempty"`
	// Path is the input FFmpeg reads: the catalog path, or on a transcode
	// node the path or relay URL of the source the core granted.
	Path string `json:"path"`
	// Duration is the file's length on the book's timeline, in seconds. The
	// file is cut, or followed by silence, to exactly this length, so every
	// segment sits where the book's track offsets put it.
	Duration float64 `json:"duration"`
}

// PlayAudiobookHLSV1 is the recipe card play method of an audiobook HLS run
// (RecipeCard.AudiobookFiles). It is its own method, not PlayTranscode, so a
// binary that predates it, which would transcode only the card's InputPath,
// refuses the card rather than rebuilding a stream of the wrong bytes.
const PlayAudiobookHLSV1 PlayMethod = "audiobook_hls_v1"

// IsAudiobookHLSRecipe reports whether c is the card of an audiobook HLS run.
func (c RecipeCard) IsAudiobookHLSRecipe() bool {
	return c.PlayMethod == PlayAudiobookHLSV1 && len(c.AudiobookFiles) > 0
}
