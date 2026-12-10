package scanner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// audioFileDetails reads the fields Audiobookshelf reports per audio file from
// the probe, in the same precedence its prober uses: the default audio stream
// supplies the technical fields, and meta tags come from the format tags or,
// when the format carries none, the audio stream's.
func TestAudioFileDetails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		json string
		want models.AudioFileDetails
	}{
		{
			name: "format tags and default stream",
			json: `{"format":{"format_long_name":"MP2/3 (MPEG audio layer 2/3)","bit_rate":"64000",
				"tags":{"title":"Book","artist":"Ada","album":"Series","GENRE":"Fiction"}},
				"streams":[
					{"codec_type":"audio","codec_name":"mp3","channels":2,"channel_layout":"stereo (side)","time_base":"1/44100","tags":{"language":"eng"}},
					{"codec_type":"audio","codec_name":"aac","channels":1,"channel_layout":"mono","time_base":"1/48000","disposition":{"default":1},"bit_rate":"96000","tags":{"language":"fra"}}]}`,
			want: models.AudioFileDetails{
				Version:       models.AudioFileDetailsVersion,
				Format:        "MP2/3 (MPEG audio layer 2/3)",
				BitRate:       96000,
				TimeBase:      "1/48000",
				ChannelLayout: "mono",
				Language:      "fra",
				Tags:          map[string]string{"title": "Book", "artist": "Ada", "album": "Series", "genre": "Fiction"},
			},
		},
		{
			name: "ogg stream tags fill an empty format",
			json: `{"format":{"format_long_name":"Ogg","tags":{}},
				"streams":[{"codec_type":"audio","codec_name":"opus","channel_layout":"stereo","time_base":"1/48000",
					"tags":{"title":"Book","artist":"Ada","language":"eng"}}]}`,
			want: models.AudioFileDetails{
				Version:       models.AudioFileDetailsVersion,
				Format:        "Ogg",
				BitRate:       112000,
				TimeBase:      "1/48000",
				ChannelLayout: "stereo",
				Language:      "eng",
				Tags:          map[string]string{"title": "Book", "artist": "Ada", "language": "eng"},
			},
		},
		{
			name: "container bit rate fallback and cover art",
			json: `{"format":{"format_long_name":"M4A","bit_rate":"128000"},
				"streams":[
					{"codec_type":"video","codec_name":"mjpeg","disposition":{"attached_pic":1}},
					{"codec_type":"audio","codec_name":"aac","channels":2}]}`,
			want: models.AudioFileDetails{
				Version:          models.AudioFileDetailsVersion,
				Format:           "M4A",
				BitRate:          128000,
				EmbeddedCoverArt: "mjpeg",
			},
		},
		{
			name: "bps statistics tag over container bit rate",
			json: `{"format":{"format_long_name":"MKA","bit_rate":"60000"},
				"streams":[{"codec_type":"audio","codec_name":"flac","tags":{"BPS-eng":"812345","DURATION-eng":"10.5","NUMBER_OF_BYTES-eng":"100"}}]}`,
			want: models.AudioFileDetails{
				Version: models.AudioFileDetailsVersion,
				Format:  "MKA",
				BitRate: 812345,
			},
		},
		{
			name: "no audio stream records format only",
			json: `{"format":{"format_long_name":"WebM","tags":{"title":"Clip"}},"streams":[{"codec_type":"video","codec_name":"vp9"}]}`,
			want: models.AudioFileDetails{
				Version:          models.AudioFileDetailsVersion,
				Format:           "WebM",
				EmbeddedCoverArt: "vp9",
				Tags:             map[string]string{"title": "Clip"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var raw ffprobeOutput
			if err := json.Unmarshal([]byte(tt.json), &raw); err != nil {
				t.Fatal(err)
			}
			got := audioFileDetails(&raw)
			if got.Version != tt.want.Version || got.Format != tt.want.Format || got.BitRate != tt.want.BitRate ||
				got.TimeBase != tt.want.TimeBase || got.ChannelLayout != tt.want.ChannelLayout ||
				got.Language != tt.want.Language || got.EmbeddedCoverArt != tt.want.EmbeddedCoverArt {
				t.Fatalf("audioFileDetails = %+v, want %+v", *got, tt.want)
			}
			if len(got.Tags) != len(tt.want.Tags) {
				t.Fatalf("Tags = %v, want %v", got.Tags, tt.want.Tags)
			}
			for key, want := range tt.want.Tags {
				if got.Tags[key] != want {
					t.Errorf("Tags[%q] = %q, want %q", key, got.Tags[key], want)
				}
			}
		})
	}
}

// A video file's probe carries no per-file audio details: Audiobookshelf
// reports them for audio files only.
func TestConvertProbeDataLeavesVideoFilesWithoutAudioDetails(t *testing.T) {
	t.Parallel()

	var raw ffprobeOutput
	const probe = `{"format":{"duration":"100.0","format_name":"matroska,webm"},"streams":[
		{"codec_type":"video","codec_name":"h264"},
		{"codec_type":"audio","codec_name":"aac"}]}`
	if err := json.Unmarshal([]byte(probe), &raw); err != nil {
		t.Fatal(err)
	}
	if details := convertProbeData(&raw).AudioDetails; details != nil {
		t.Fatalf("AudioDetails = %+v, want nil for a video file", *details)
	}
}

// An audiobook container carrying an unflagged video stream (such as a chapter
// image track lacking disposition.attached_pic=1) must still populate
// AudioDetails and PreciseDuration so audiobookFolderUnchanged stays true on
// subsequent scans instead of re-probing indefinitely.
func TestProbeAudiobookWithUnflaggedVideoTrackRecordsAudioDetails(t *testing.T) {
	t.Parallel()

	const probeJSON = `{"format":{"duration":"123.45","bit_rate":"128000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"},"streams":[
		{"index":0,"codec_type":"audio","codec_name":"aac","channels":2,"bit_rate":"128000","time_base":"1/44100"},
		{"index":1,"codec_type":"video","codec_name":"mjpeg","disposition":{"attached_pic":0}}]}`
	ffprobe := writeFakeFFprobeJSON(t, probeJSON)
	dir := t.TempDir()
	path := filepath.Join(dir, "book.m4b")
	if err := os.WriteFile(path, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	book, err := parseAudiobookParts(t.Context(), ffprobe, dir, []string{path})
	if err != nil {
		t.Fatalf("parseAudiobookParts: %v", err)
	}
	if len(book.Files) != 1 {
		t.Fatalf("got %d files, want 1", len(book.Files))
	}
	got := book.Files[0]
	if got.AudioDetails == nil || got.AudioDetails.Version < models.AudioFileDetailsVersion {
		t.Fatalf("AudioDetails = %+v, want version >= %d", got.AudioDetails, models.AudioFileDetailsVersion)
	}
	if got.PreciseDuration != 123.45 {
		t.Fatalf("PreciseDuration = %v, want 123.45", got.PreciseDuration)
	}
	if got.AudioDetails.EmbeddedCoverArt != "mjpeg" {
		t.Fatalf("AudioDetails.EmbeddedCoverArt = %q, want mjpeg", got.AudioDetails.EmbeddedCoverArt)
	}
	if len(got.Chapters) != 0 {
		t.Fatalf("Chapters = %+v, want none for a single-file book", got.Chapters)
	}

	probed, err := ProbeAudioFile(t.Context(), ffprobe, path)
	if err != nil {
		t.Fatalf("ProbeAudioFile: %v", err)
	}
	mf := &models.MediaFile{
		BaseType:       "audiobook",
		FilePath:       path,
		FileSize:       info.Size(),
		FileModifiedAt: &got.ModifiedAt,
	}
	applyProbeData(mf, probed, "local")
	if mf.HasLegacyAttachedPictureVideo() {
		t.Fatalf("HasLegacyAttachedPictureVideo() = true (codec_video=%q, video_tracks=%d), want false", mf.CodecVideo, len(mf.VideoTracks))
	}
	if !audiobookFolderUnchanged([]*models.MediaFile{mf}, []audiobookDiskFile{{Path: path, Size: info.Size(), ModTime: got.ModifiedAt}}) {
		t.Fatal("audiobookFolderUnchanged = false, want true so the file is not re-probed on every scan")
	}
}

// A part of a multi-file book gets the chapter the scanner synthesizes for it
// ending at the fractional length, not the truncated one, so the last chapter
// does not fall short of the part.
func TestMultiFileAudiobookChapterEndsAtPreciseDuration(t *testing.T) {
	t.Parallel()

	const probeJSON = `{"format":{"duration":"40.25","format_name":"mp3"},"streams":[
		{"index":0,"codec_type":"audio","codec_name":"mp3","channels":1}]}`
	ffprobe := writeFakeFFprobeJSON(t, probeJSON)
	dir := t.TempDir()
	first := filepath.Join(dir, "01 - One.mp3")
	second := filepath.Join(dir, "02 - Two.mp3")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("stub"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	book, err := parseAudiobookParts(t.Context(), ffprobe, dir, []string{first, second})
	if err != nil {
		t.Fatalf("parseAudiobookParts: %v", err)
	}
	if len(book.Files) != 2 {
		t.Fatalf("got %d files, want 2", len(book.Files))
	}
	for _, file := range book.Files {
		if len(file.Chapters) != 1 || file.Chapters[0].EndSeconds != 40.25 {
			t.Fatalf("%s chapters = %+v, want one ending at 40.25", file.Path, file.Chapters)
		}
	}
}

func writeFakeFFprobeJSON(t *testing.T, payload string) string {
	t.Helper()
	script := "#!/bin/sh\ncat <<'EOF'\n" + payload + "\nEOF\n"
	path := filepath.Join(t.TempDir(), "ffprobe")
	writeFakeTool(t, path, script)
	return path
}
