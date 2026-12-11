package abs

import (
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

func TestBuildAudioFilesReadsProbeDetails(t *testing.T) {
	t.Parallel()

	modified := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	file := &models.MediaFile{
		FilePath:         "/library/Ada Lab/The Book/CD2/03 - Part Three.mp3",
		ObservedRootPath: "/library/Ada Lab/The Book",
		FileSize:         1234,
		FileModifiedAt:   &modified,
		Duration:         40,
		Bitrate:          64,
		CodecAudio:       "mp3",
		AudioChannels:    2,
		Chapters: []models.MediaChapter{
			{StartSeconds: 0, EndSeconds: 20, Title: "Embedded", Source: "embedded"},
			{StartSeconds: 0, EndSeconds: 40, Title: "03 - Part Three", Source: "synthesized"},
		},
		AudioDetails: &models.AudioFileDetails{
			Version:       models.AudioFileDetailsVersion,
			Format:        "MP2/3 (MPEG audio layer 2/3)",
			BitRate:       96000,
			TimeBase:      "1/44100",
			ChannelLayout: "mono",
			Language:      "eng",
			Tags: map[string]string{
				"title":  "Part Three",
				"track":  "3/10",
				"disc":   "2",
				"artist": "Ada Lab",
			},
		},
	}

	got := buildAudioFiles("book-1", file.ObservedRootPath, []*models.MediaFile{file}, "The Book", "2026", time.Now())
	if len(got) != 1 {
		t.Fatalf("got %d audio files, want 1", len(got))
	}
	af := got[0]
	if af.Ino != trackInoFor("book-1", 0) || af.Index != 1 {
		t.Errorf("Ino=%q Index=%d, want %q 1", af.Ino, af.Index, trackInoFor("book-1", 0))
	}
	if af.Metadata.Filename != "03 - Part Three.mp3" || af.Metadata.RelPath != "CD2/03 - Part Three.mp3" || af.Metadata.Size != 1234 || af.Metadata.MtimeMs != modified.UnixMilli() {
		t.Errorf("Metadata = %+v", af.Metadata)
	}
	if af.Duration != 40 || af.Format != "MP2/3 (MPEG audio layer 2/3)" || af.BitRate != 96000 || af.TimeBase != "1/44100" {
		t.Errorf("Duration=%v Format=%q BitRate=%d TimeBase=%q", af.Duration, af.Format, af.BitRate, af.TimeBase)
	}
	if derefString(af.ChannelLayout) != "mono" || derefString(af.Language) != "eng" || derefString(af.Codec) != "mp3" {
		t.Errorf("ChannelLayout=%v Language=%v Codec=%v", af.ChannelLayout, af.Language, af.Codec)
	}
	if af.MimeType != mimeMPEG || af.MetaTags["tagTitle"] != "Part Three" || af.MetaTags["tagArtist"] != "Ada Lab" {
		t.Errorf("MimeType=%q MetaTags=%v", af.MimeType, af.MetaTags)
	}
	if af.TrackNumFromMeta == nil || *af.TrackNumFromMeta != 3 || af.DiscNumFromMeta == nil || *af.DiscNumFromMeta != 2 {
		t.Errorf("meta numbers = %v/%v, want 3/2", af.TrackNumFromMeta, af.DiscNumFromMeta)
	}
	if af.TrackNumFromFilename == nil || *af.TrackNumFromFilename != 3 {
		t.Errorf("TrackNumFromFilename = %v, want 3", af.TrackNumFromFilename)
	}
	if af.DiscNumFromFilename == nil || *af.DiscNumFromFilename != 2 {
		t.Errorf("DiscNumFromFilename = %v, want 2 (CD2 folder)", af.DiscNumFromFilename)
	}
	if len(af.Chapters) != 1 || af.Chapters[0].Title != "Embedded" {
		t.Errorf("Chapters = %+v, want only the embedded chapter", af.Chapters)
	}
}

// Rows probed before the details existed still produce the fallbacks ABS
// receives from the flat columns.
func TestBuildAudioFilesFallsBackWithoutDetails(t *testing.T) {
	t.Parallel()

	file := &models.MediaFile{
		FilePath:      "/library/book.m4b",
		Duration:      100,
		Bitrate:       128,
		CodecAudio:    "aac",
		AudioChannels: 6,
		Container:     "m4b",
	}
	got := buildAudioFiles("book-2", file.FilePath, []*models.MediaFile{file}, "Book", "", time.Now())
	af := got[0]
	if af.Duration != 100 || af.BitRate != 128000 || af.Format != formatQuickTime {
		t.Errorf("Duration=%v BitRate=%d Format=%q", af.Duration, af.BitRate, af.Format)
	}
	if af.TimeBase != "" || derefString(af.ChannelLayout) != "5.1" || derefString(af.Codec) != "aac" {
		t.Errorf("TimeBase=%q ChannelLayout=%v Codec=%v", af.TimeBase, af.ChannelLayout, af.Codec)
	}
	if af.Metadata.RelPath != "book.m4b" {
		t.Errorf("RelPath = %q, want the loose file name", af.Metadata.RelPath)
	}
}

func TestBuildChaptersUsesEmbeddedChaptersAndSkipsSynthesized(t *testing.T) {
	t.Parallel()

	files := []*models.MediaFile{
		{FilePath: "01.mp3", PreciseDuration: 40.25, Chapters: []models.MediaChapter{
			{StartSeconds: 0, EndSeconds: 20, Title: "One", Source: "embedded"},
			{StartSeconds: 20, EndSeconds: 40, Title: "Two", Source: "embedded"},
		}},
		{FilePath: "02.mp3", PreciseDuration: 10, Chapters: []models.MediaChapter{
			{StartSeconds: 0, EndSeconds: 10, Title: "02", Source: "synthesized"},
		}},
	}
	audioFiles := buildAudioFiles("book-3", "/library/book", files, "Book", "", time.Now())
	chapters := buildChapters("Book", audioFiles)

	if len(chapters) != 2 {
		t.Fatalf("chapters = %+v, want the two embedded chapters offset", chapters)
	}
	if chapters[0].Start != 0 || chapters[0].End != 20 || chapters[1].Start != 20 || chapters[1].End != 40 {
		t.Errorf("chapters = %+v, want 0-20 and 20-40", chapters)
	}
	for _, c := range chapters {
		if c.Title == "02" {
			t.Errorf("synthesized chapter leaked into %+v", chapters)
		}
	}
}

func TestBuildChaptersFallsBackToOneChapterPerFile(t *testing.T) {
	t.Parallel()

	files := []*models.MediaFile{
		{FilePath: "01.mp3", Duration: 10},
		{FilePath: "02.mp3", Duration: 10},
	}
	audioFiles := buildAudioFiles("book-4", "/library/book", files, "Book", "", time.Now())
	chapters := buildChapters("Book", audioFiles)
	if len(chapters) != 2 || chapters[0].Title != "01" || chapters[1].Title != "02" {
		t.Fatalf("chapters = %+v, want one per file named by the file", chapters)
	}
	if chapters[1].Start != 10 || chapters[1].End != 20 {
		t.Errorf("second chapter = %+v, want 10-20", chapters[1])
	}
}

func TestBuildTracksAddsPlacement(t *testing.T) {
	t.Parallel()

	files := []*models.MediaFile{
		{FilePath: "/library/a.mp3", PreciseDuration: 12.5},
		{FilePath: "/library/b.mp3", PreciseDuration: 7.5},
	}
	audioFiles := buildAudioFiles("book-5", "/library", files, "Book", "", time.Now())
	tracks := buildTracks("book-5", "https://silo.example", audioFiles)
	if len(tracks) != 2 {
		t.Fatalf("got %d tracks, want 2", len(tracks))
	}
	if tracks[0].Title != "a.mp3" || tracks[0].StartOffset != 0 || tracks[1].StartOffset != 12.5 {
		t.Errorf("tracks = %+v", tracks)
	}
	if tracks[0].ContentURL != "https://silo.example/abs/api/items/book-5/file/"+audioFiles[0].Ino {
		t.Errorf("ContentURL = %q", tracks[0].ContentURL)
	}
}
