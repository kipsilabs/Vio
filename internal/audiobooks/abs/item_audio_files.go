package abs

import (
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

// optString returns nil for an empty value, so the JSON key is null as ABS
// sends it, rather than an empty string.
func optString(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// itemRootPath is the book's folder, or its file for a loose single-file
// book: the observed root the scanner recorded on the book's files.
func itemRootPath(files []*models.MediaFile) string {
	for _, f := range files {
		if f != nil && f.ObservedRootPath != "" {
			return f.ObservedRootPath
		}
	}
	if len(files) == 1 && files[0] != nil {
		return files[0].FilePath
	}
	return ""
}

// relToRoot is p relative to an item's root with forward slashes, as ABS
// reports relPath. A loose single-file book's file is its own root, so its
// relPath is its name.
func relToRoot(root, p string) string {
	if root == "" || root == p {
		return filepath.Base(p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.Base(p)
	}
	return filepath.ToSlash(rel)
}

func fileMetadataFor(root, p string, size int64, mtime time.Time) FileMetadata {
	ms := int64(0)
	if !mtime.IsZero() {
		ms = mtime.UnixMilli()
	}
	return FileMetadata{
		Filename: filepath.Base(p),
		Ext:      filepath.Ext(p),
		Path:     filepath.ToSlash(p),
		RelPath:  relToRoot(root, p),
		Size:     size,
		// Silo records only the modification time; ctime and birthtime
		// carry it too so the keys keep ABS's number type.
		MtimeMs:     ms,
		CtimeMs:     ms,
		BirthtimeMs: ms,
	}
}

// fileDuration is a file's length in seconds: the probe's fractional length
// when recorded, else the whole seconds older rows carry.
func fileDuration(f *models.MediaFile) float64 {
	if f.PreciseDuration > 0 {
		return f.PreciseDuration
	}
	return float64(f.Duration)
}

const (
	mimeMPEG = "audio/mpeg"
	mimeMP4  = "audio/mp4"
	mimeOgg  = "audio/ogg"
	mimeWebM = "audio/webm"
	mimeAIFF = "audio/x-aiff"
)

// absAudioMimeTypes is ABS's AudioMimeType table (server/utils/constants.js),
// keyed by upper-case extension without the dot.
var absAudioMimeTypes = map[string]string{
	"MP3": mimeMPEG, "M4B": mimeMP4, "M4A": mimeMP4, "MP4": mimeMP4,
	"OGG": mimeOgg, "OGA": mimeOgg, "OPUS": mimeOgg, "AAC": "audio/aac",
	"FLAC": "audio/flac", "WMA": "audio/x-ms-wma", "AIFF": mimeAIFF, "AIF": mimeAIFF,
	"WEBM": mimeWebM, "WEBMA": mimeWebM, "MKA": "audio/x-matroska", "AWB": "audio/amr-wb",
	"CAF": "audio/x-caf", "MPEG": mimeMPEG, "MPG": mimeMPEG,
}

// absAudioMimeType is ABS AudioFile.mimeType: the table entry for the
// extension, else audio/mpeg.
func absAudioMimeType(ext string) string {
	if mt, ok := absAudioMimeTypes[strings.ToUpper(strings.TrimPrefix(ext, "."))]; ok {
		return mt
	}
	return mimeMPEG
}

// ffprobe format_long_name values.
const (
	formatQuickTime = "QuickTime / MOV"
	formatMatroska  = "Matroska / WebM"
	formatOgg       = "Ogg"
	formatUnknown   = "Unknown"
)

// ffprobe's format_long_name per container, for files probed before Silo
// stored it.
var containerFormatNames = map[string]string{
	"mp3":  "MP2/3 (MPEG audio layer 2/3)",
	"mp4":  formatQuickTime,
	"m4a":  formatQuickTime,
	"m4b":  formatQuickTime,
	"mov":  formatQuickTime,
	"flac": "raw FLAC",
	"ogg":  formatOgg,
	"opus": formatOgg,
	"wav":  "WAV / WAVE (Waveform Audio)",
	"aac":  "raw ADTS AAC (Advanced Audio Coding)",
	"mkv":  formatMatroska,
	"mka":  formatMatroska,
	"webm": formatMatroska,
}

// ffmpeg's default layout name per channel count, for files probed before
// Silo stored their audio details.
var defaultChannelLayouts = map[int]string{
	1: "mono", 2: "stereo", 3: "2.1", 4: "quad", 5: "5.0", 6: "5.1", 7: "6.1", 8: "7.1",
}

// fileFormatName is the ffprobe format name ABS reports for f.
func fileFormatName(f *models.MediaFile) string {
	if f.AudioDetails != nil && f.AudioDetails.Format != "" {
		return f.AudioDetails.Format
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(f.FilePath), "."))
	for _, key := range []string{strings.ToLower(f.Container), ext} {
		if name, ok := containerFormatNames[key]; ok {
			return name
		}
	}
	return formatUnknown
}

// fileTimeBase is the audio stream's time base. Files probed before Silo
// stored it fall back to what ffprobe reports for their format: MP3 streams
// carry 1/14112000, the rest their sample rate.
func fileTimeBase(f *models.MediaFile) string {
	if f.AudioDetails != nil && f.AudioDetails.TimeBase != "" {
		return f.AudioDetails.TimeBase
	}
	if strings.EqualFold(f.CodecAudio, "mp3") {
		return "1/14112000"
	}
	if len(f.AudioTracks) > 0 && f.AudioTracks[0].SampleRate > 0 {
		return "1/" + strconv.Itoa(f.AudioTracks[0].SampleRate)
	}
	return ""
}

// metaTagsFor maps the stored format tags onto ABS AudioMetaTags keys,
// taking each key's first source tag that has a value.
func metaTagsFor(d *models.AudioFileDetails) map[string]string {
	out := map[string]string{}
	if d == nil {
		return out
	}
	for _, tag := range models.AudioMetaTagSources {
		for _, src := range tag.Sources {
			if v := strings.TrimSpace(d.Tags[src]); v != "" {
				out[tag.Key] = v
				break
			}
		}
	}
	return out
}

// tagNumber reads the number before any "/" in a track or disc tag ("3/10")
// as ABS AudioMetaTags.trackNumAndTotal does: JavaScript's Number truncated,
// so an empty number ("/10") reads 0. nil when the tag is absent or its
// number is not one.
func tagNumber(tag string) *int {
	if tag == "" {
		return nil
	}
	n := 0
	if first := strings.TrimSpace(strings.SplitN(tag, "/", 2)[0]); first != "" {
		f, err := strconv.ParseFloat(first, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		n = int(f)
	}
	return &n
}

var (
	filenameDiscRE   = regexp.MustCompile(`(?i)\b(disc|cd) ?(\d\d?)\b`)
	discFolderRE     = regexp.MustCompile(`(?i)^(cd|dis[ck])\s*\d{1,3}$`)
	discFolderNameRE = regexp.MustCompile(`(?i)^(cd|dis[ck])\s*`)
	filenameNumberRE = regexp.MustCompile(`\d{1,4}`)
)

// trackAndDiscFromFilename is ABS AudioFileScanner.getTrackAndDiscNumberFromFilename.
// It removes the first occurrence of the title and of the year from the
// file's base name; ABS replaces the year with "undefined" (String.replace
// without a replacement). Then a "disc N"/"cd N" names the disc (a CD1/Disc 2
// folder overrides it) and the first remaining number is the track.
func trackAndDiscFromFilename(p, title, year string) (track, disc *int) {
	base := filepath.Base(p)
	part := strings.TrimSuffix(base, filepath.Ext(base))
	if title != "" {
		part = strings.Replace(part, title, "", 1)
	}
	if year != "" {
		part = strings.Replace(part, year, "undefined", 1)
	}
	if m := filenameDiscRE.FindStringSubmatch(part); m != nil && m[2] != "" {
		if n, err := strconv.Atoi(m[2]); err == nil {
			disc = &n
		}
		part = filenameDiscRE.ReplaceAllStringFunc(part, onlyFirst())
	}
	if dir := filepath.Base(filepath.Dir(p)); discFolderRE.MatchString(dir) {
		if n, err := strconv.Atoi(discFolderNameRE.ReplaceAllString(dir, "")); err == nil {
			disc = &n
		}
	}
	if m := filenameNumberRE.FindString(part); m != "" {
		n, _ := strconv.Atoi(m)
		track = &n
	}
	return track, disc
}

// onlyFirst returns a replacer that removes the first match only, as a
// JavaScript String.replace with a non-global pattern does.
func onlyFirst() func(string) string {
	done := false
	return func(s string) string {
		if done {
			return s
		}
		done = true
		return ""
	}
}

// buildAudioFiles converts an audiobook's files (in presentation order) into
// ABS AudioFile entries. title and year are what the book's tags give; ABS
// removes them from a file name before reading a track number from it. The
// ino stays the fork's index-derived value so the existing file route keeps
// resolving it.
func buildAudioFiles(contentID, root string, files []*models.MediaFile, title, year string, now time.Time) []AudioFile {
	out := make([]AudioFile, 0, len(files))
	for i, f := range files {
		if f == nil {
			continue
		}
		var mtime time.Time
		if f.FileModifiedAt != nil {
			mtime = *f.FileModifiedAt
		}
		meta := fileMetadataFor(root, f.FilePath, f.FileSize, mtime)
		addedAt, updatedAt := f.CreatedAt.UnixMilli(), f.UpdatedAt.UnixMilli()
		if addedAt == 0 {
			addedAt = now.UnixMilli()
		}
		if updatedAt == 0 {
			updatedAt = addedAt
		}
		af := AudioFile{
			Index:     i + 1,
			Ino:       trackInoFor(contentID, i),
			Metadata:  meta,
			AddedAt:   addedAt,
			UpdatedAt: updatedAt,
			Format:    fileFormatName(f),
			Duration:  fileDuration(f),
			BitRate:   int64(f.Bitrate) * 1000,
			Codec:     optString(f.CodecAudio),
			TimeBase:  fileTimeBase(f),
			Channels:  f.AudioChannels,
			Chapters:  embeddedChapters(f),
			MetaTags:  metaTagsFor(f.AudioDetails),
			MimeType:  absAudioMimeType(meta.Ext),
		}
		if d := f.AudioDetails; d != nil {
			if d.BitRate > 0 {
				af.BitRate = d.BitRate
			}
			// ABS sends ffprobe's layout as is: null when it names none.
			af.ChannelLayout = optString(d.ChannelLayout)
			af.Language = optString(d.Language)
			af.EmbeddedCoverArt = optString(d.EmbeddedCoverArt)
			af.TrackNumFromMeta = tagNumber(af.MetaTags["tagTrack"])
			af.DiscNumFromMeta = tagNumber(af.MetaTags["tagDisc"])
		} else if layout, ok := defaultChannelLayouts[f.AudioChannels]; ok {
			af.ChannelLayout = &layout
		}
		af.TrackNumFromFilename, af.DiscNumFromFilename = trackAndDiscFromFilename(f.FilePath, title, year)
		out = append(out, af)
	}
	return out
}

// chapterSourceSynthesized matches scanner's marker for the per-part chapter
// it adds to a multipart book; that chapter is not in the file.
const chapterSourceSynthesized = "synthesized"

// embeddedChapters is a file's own chapters in file-relative seconds (ABS
// AudioFile.chapters). The chapter the scanner adds to each part of a
// multi-file book without chapters is marked synthesized and left out; a
// chapter without a source is an older row's container chapter and stays.
func embeddedChapters(f *models.MediaFile) []ChapterABS {
	out := []ChapterABS{}
	for _, c := range f.Chapters {
		if c.Source == chapterSourceSynthesized {
			continue
		}
		out = append(out, ChapterABS{ID: len(out), Start: c.StartSeconds, End: c.EndSeconds, Title: c.Title})
	}
	return out
}

// buildTracks is ABS Book.getTracklist: each audio file with its title (the
// file name), its offset in the book, and its relative content URL.
func buildTracks(contentID, baseURL string, audioFiles []AudioFile) []AudioTrack {
	tracks := make([]AudioTrack, 0, len(audioFiles))
	offset := 0.0
	for _, af := range audioFiles {
		if af.Exclude {
			continue
		}
		tracks = append(tracks, AudioTrack{
			Index:                af.Index,
			Ino:                  af.Ino,
			Metadata:             &af.Metadata,
			AddedAt:              af.AddedAt,
			UpdatedAt:            af.UpdatedAt,
			TrackNumFromMeta:     af.TrackNumFromMeta,
			DiscNumFromMeta:      af.DiscNumFromMeta,
			TrackNumFromFilename: af.TrackNumFromFilename,
			DiscNumFromFilename:  af.DiscNumFromFilename,
			ManuallyVerified:     af.ManuallyVerified,
			Exclude:              af.Exclude,
			Error:                af.Error,
			Format:               af.Format,
			Duration:             af.Duration,
			BitRate:              int(af.BitRate),
			Language:             af.Language,
			Codec:                derefString(af.Codec),
			TimeBase:             af.TimeBase,
			Channels:             af.Channels,
			ChannelLayout:        derefString(af.ChannelLayout),
			Chapters:             af.Chapters,
			EmbeddedCoverArt:     af.EmbeddedCoverArt,
			MetaTags:             af.MetaTags,
			MimeType:             af.MimeType,
			Title:                af.Metadata.Filename,
			StartOffset:          offset,
			ContentURL:           baseURL + "/abs/api/items/" + contentID + "/file/" + af.Ino,
		})
		offset += af.Duration
	}
	return tracks
}

// buildChapters is ABS AudioFileScanner.getBookChaptersFromAudioFiles, the
// book's chapter list:
//   - when the first file has embedded chapters, a single file's chapters, or
//     every file's chapters (shorter than 0.1 s dropped) offset by the files
//     before it; a second file with the same chapters as the first means the
//     first file's chapters alone;
//   - otherwise, for several files, one chapter per file, titled by the
//     files' title tags when each has one, all differ, and none is the book
//     title, else by the file name without its extension;
//   - otherwise none.
func buildChapters(bookTitle string, audioFiles []AudioFile) []ChapterABS {
	chapters := []ChapterABS{}
	if len(audioFiles) == 0 {
		return chapters
	}
	first := audioFiles[0].Chapters
	if len(first) > 0 {
		if len(audioFiles) == 1 || sameChapters(first, audioFiles[1].Chapters) {
			return append(chapters, first...)
		}
		offset := 0.0
		for _, af := range audioFiles {
			if af.Duration <= 0 {
				continue
			}
			for _, c := range af.Chapters {
				if c.End-c.Start < 0.1 {
					continue
				}
				chapters = append(chapters, ChapterABS{ID: len(chapters), Start: c.Start + offset, End: c.End + offset, Title: c.Title})
			}
			offset += af.Duration
		}
		return chapters
	}
	if len(audioFiles) < 2 {
		return chapters
	}
	titles := map[string]bool{}
	for _, af := range audioFiles {
		if t := af.MetaTags["tagTitle"]; t != "" && t != bookTitle {
			titles[t] = true
		}
	}
	useTags := len(titles) == len(audioFiles)
	offset := 0.0
	for _, af := range audioFiles {
		if af.Duration <= 0 {
			continue
		}
		title := strings.TrimSuffix(af.Metadata.Filename, af.Metadata.Ext)
		if useTags {
			title = af.MetaTags["tagTitle"]
		}
		chapters = append(chapters, ChapterABS{ID: len(chapters), Start: offset, End: offset + af.Duration, Title: title})
		offset += af.Duration
	}
	return chapters
}

func sameChapters(a, b []ChapterABS) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Title != b[i].Title || a[i].Start != b[i].Start {
			return false
		}
	}
	return true
}
