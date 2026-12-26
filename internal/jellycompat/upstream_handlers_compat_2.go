package jellycompat

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/httpstream"
	"github.com/Silo-Server/silo-server/internal/lang"
	"github.com/Silo-Server/silo-server/internal/mediatrack"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

type audioRoutePlanner struct {
	handler               *PlaybackHandler
	profile               DeviceProfile
	req                   playbackInfoRequest
	base                  PlaybackMediaSource
	bitrateRequiresEncode bool
	allowHLS              bool
}

// plan evaluates the same routes for automatic and explicit track choices.
// The base holds the file's video encode settings, shared across tracks.

func (p *audioRoutePlanner) planHLSRemux(source *PlaybackMediaSource, canCopyAudio, allowStream bool) {
	version, index := source.Version, source.SelectedAudioStreamIndex
	// Try an unchanged copy in fMP4 first, then MPEG-TS.
	if canCopyAudio {
		if p.profile.SupportsHLSRemuxForAudioStream(version, index) {
			source.HLSRemux = true
			return
		}
		if playback.HLSCopyFitsMPEGTS(version.CodecVideo, compatAudioCodec(version, index)) &&
			p.profile.supportsHLSRemuxIn(version, index, compatContainerTS) {
			source.HLSRemux, source.hlsRemuxInTS = true, true
			return
		}
	}
	// A retry with DirectStream off still allows copying the video, but
	// re-encoding AAC within the channel target would repeat the failure.
	if p.req.accountAudioTranscodingDisabled || p.req.serverBitrateCapKbps != 0 {
		return
	}
	audio := compatAudioTrack(version, index)
	if !allowStream && (compatHasNoAudio(version) || (strings.EqualFold(audio.Codec, "aac") && audio.Channels <= source.TargetAudioChannels)) {
		return
	}
	if !p.profile.supportsHLSRemuxWithAudioTranscodeForAudioStream(version, index, source.TargetAudioChannels) {
		if !playback.HLSCopyFitsMPEGTS(version.CodecVideo, "") ||
			!p.profile.supportsHLSRemuxWithAudioTranscodeIn(version, index, source.TargetAudioChannels, compatContainerTS) {
			return
		}
		source.hlsRemuxInTS = true
	}
	source.HLSRemux, source.TranscodeAudio = true, true
}

// compatMinEncodeKbps is the lowest video bitrate an encode can target.

const compatMinEncodeKbps = 64

// compatEncodeTarget returns the video bitrate and TargetResolution an encode
// to videoCodec aims for, and the ceiling they were fit to: the client's limit
// less audio and mux overhead, capped by the profile's own limits for that
// codec. The resolution class follows that ceiling, so a limit near a class
// floor does not earn a class its video bitrate cannot fill, and the source's
// rate never lowers the class. The bitrate stops at what the source can use
// (compatSourceEncodeKbps), since a re-encode cannot add what the source does
// not have.

func compatSourceEncodeKbps(version catalog.FileVersion, sourceVideo models.VideoTrack, videoCodec string) int {
	fileKbps := playback.SourceVideoKbps(version.Bitrate, 0)
	videoKbps := playback.SourceVideoKbps(version.Bitrate, sourceVideo.Bitrate)
	if fileKbps > 0 && (videoKbps > fileKbps || videoKbps < fileKbps/4) {
		videoKbps = fileKbps
	}
	return playback.EncodeEquivalentKbps(videoKbps, cmp.Or(sourceVideo.Codec, version.CodecVideo), videoCodec)
}

// supportedHLSRemuxAudioStreamIndexes freezes the copy-safe switch targets. A
// copy playlist reuses the same playlist and EXT-X-MAP URLs across a track
// switch, so the client's SourceBuffer keeps the init segment negotiated for
// the initial track; only tracks whose fMP4 init is interchangeable with it
// (same codec and channel layout) are safe to switch without renegotiation.

type audioFallbackScore struct {
	sameLanguage bool
	directPlay   bool
	directStream bool
	codecRank    int
}

func (s audioFallbackScore) better(other audioFallbackScore) bool {
	if s.sameLanguage != other.sameLanguage {
		return s.sameLanguage
	}
	if s.directPlay != other.directPlay {
		return s.directPlay
	}
	if s.directStream != other.directStream {
		return s.directStream
	}
	return s.codecRank < other.codecRank
}

// needsPassthroughFallback avoids offering TrueHD or MLP to a device that
// has not explicitly declared support, even if it accepts a wildcard.

func (p DeviceProfile) needsPassthroughFallback(codec string) bool {
	codec = normalizeCompatToken(codec)
	if !losslessPassthroughCodecs[codec] {
		return false
	}
	for _, profile := range p.DirectPlayProfiles {
		if !matchesVideoType(profile.Type) {
			continue
		}
		for part := range strings.SplitSeq(profile.AudioCodec, ",") {
			if normalizeCompatToken(part) == codec {
				return false
			}
		}
	}
	return true
}

// planAudioFallback returns the selected plan when it checks audio routes.
// With conversion off, try a playable mix in the selected language before
// refusing the start. A valid stream index in the request still wins.

func (planner *audioRoutePlanner) planAudioFallback(defaultIdx *int) (PlaybackMediaSource, bool) {
	version := planner.base.Version
	if len(version.AudioTracks) < 2 || defaultIdx == nil || !isValidCompatAudioStreamIndex(version, *defaultIdx) {
		return PlaybackMediaSource{}, false
	}
	defaultTrackIdx := *defaultIdx - len(version.VideoTracks)
	defaultTrack := version.AudioTracks[defaultTrackIdx]
	allowConversion := planner.allowHLS && !planner.req.accountTranscodingDisabled
	if !planner.profile.needsPassthroughFallback(defaultTrack.Codec) {
		if allowConversion {
			return PlaybackMediaSource{}, false
		}
		source := planner.plan(defaultIdx)
		if source.SupportsDirectPlay || source.SupportsDirectStream || source.HLSRemux {
			return source, true
		}
	}

	var bestSource PlaybackMediaSource
	var best audioFallbackScore
	for i, track := range version.AudioTracks {
		if i == defaultTrackIdx || !sameAudioRole(defaultTrack, track) {
			continue
		}
		sameLanguage := strings.EqualFold(strings.TrimSpace(track.Language), strings.TrimSpace(defaultTrack.Language)) ||
			mediatrack.LangMatch(track.Language, defaultTrack.Language)
		// A saved commentary or description always keeps its language.
		if !sameLanguage && (!allowConversion || !mediatrack.IsMainAudioTrack(defaultTrack)) {
			continue
		}
		if planner.profile.needsPassthroughFallback(track.Codec) {
			continue
		}
		index := len(version.VideoTracks) + i
		source := planner.plan(&index)
		if !source.SupportsDirectPlay && !source.SupportsDirectStream && !source.SupportsTranscoding {
			continue
		}
		score := audioFallbackScore{
			sameLanguage: sameLanguage,
			directPlay:   source.SupportsDirectPlay,
			directStream: source.SupportsDirectStream || (source.SupportsTranscoding && source.HLSRemux && !source.TranscodeAudio),
			codecRank:    cmp.Or(compatFallbackCodecRank[normalizeCompatToken(track.Codec)], math.MaxInt),
		}
		if bestSource.SelectedAudioStreamIndex == nil || score.better(best) {
			bestSource, best = source, score
		}
	}
	return bestSource, bestSource.SelectedAudioStreamIndex != nil
}

func sameAudioRole(a, b models.AudioTrack) bool {
	return mediatrack.IsMainAudioTrack(a) == mediatrack.IsMainAudioTrack(b) &&
		mediatrack.IsCommentaryTrack(a) == mediatrack.IsCommentaryTrack(b)
}

// compatAudioStreamUndecodable reports whether streamIndex names an audio
// track FFmpeg cannot decode (playback.AudioTrackDecodable).

func videoTrackDisplayTitle(track models.VideoTrack, versionHDR bool) string {
	parts := make([]string, 0, 3)
	if resolution := compatVideoResolutionLabel(track.Width, track.Height, track.Interlaced); resolution != "" {
		parts = append(parts, resolution)
	}
	if codec := strings.TrimSpace(track.Codec); codec != "" {
		parts = append(parts, strings.ToUpper(codec))
	}
	rangeType := compatVideoRangeType(track, versionHDR)
	hdr10Plus := strings.HasSuffix(rangeType, compatRangeHDR10Plus)
	dolbyVision := ""
	if strings.HasPrefix(rangeType, compatRangeDOVI) {
		// The range type has no HDR10+ form for profiles other than 7, 8 and
		// 10, so read the track's own flag as well.
		dolbyVision = compatDolbyVisionTitle(track, hdr10Plus || track.HDR10Plus)
	}
	switch {
	case dolbyVision != "":
		parts = append(parts, dolbyVision)
	case hdr10Plus:
		parts = append(parts, "HDR10+")
	default:
		if videoRange := compatVideoRange(track, versionHDR); videoRange != compatRangeUnknown {
			parts = append(parts, videoRange)
		}
	}
	return strings.Join(parts, " ")
}

// compatVideoResolutionLabel follows Jellyfin's MediaStream.GetResolutionText:
// each label covers frames up to its 16:9 size, with room for ultrawide and
// 4:3 frames, so 2560x1080 is 1080p and 3840x1600 is 4K.

func compatVideoResolutionLabel(width, height int, interlaced bool) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	scan := "p"
	if interlaced {
		scan = "i"
	}
	for _, step := range []struct {
		maxWidth, maxHeight int
		lines               string
	}{
		{256, 144, "144"},
		{426, 240, "240"},
		{640, 360, "360"},
		{682, 384, "384"},
		{720, 404, "404"},
		{854, 480, "480"},
		{960, 544, "540"},
		{1024, 576, "576"},
		{1280, 962, "720"},
		{2560, 1440, "1080"},
	} {
		if width <= step.maxWidth && height <= step.maxHeight {
			return step.lines + scan
		}
	}
	switch {
	case width <= 4096 && height <= 3072:
		return "4K"
	case width <= 8192 && height <= 6144:
		return "8K"
	default:
		return ""
	}
}

// compatDolbyVisionTitle follows Jellyfin's MediaStream.VideoDoViTitle
// ("Dolby Vision Profile 8.1 (HDR10)"), naming an HDR10+ base layer as
// "(HDR10+)". A track with no recorded profile, which older probes and seeded
// rows name Dolby Vision only through the range type, is "Dolby Vision". It
// is empty for profiles Jellyfin does not label.

func compatDolbyVisionTitle(track models.VideoTrack, hdr10Plus bool) string {
	title := "Dolby Vision"
	switch profile := compatDolbyVisionProfile(track); profile {
	case 0:
	case 4, 5, 7, 8, 9, 10:
		title += " Profile " + strconv.Itoa(profile)
		if track.DVBLCompatID > 0 {
			title += "." + strconv.Itoa(track.DVBLCompatID)
		}
	default:
		return ""
	}
	if hdr10Plus {
		return title + " (HDR10+)"
	}
	switch track.DVBLCompatID {
	case 1, 6: // 6 is Blu-ray, which in practice is HDR10.
		return title + " (HDR10)"
	case 2:
		return title + " (SDR)"
	case 4:
		return title + " (HLG)"
	default:
		return title
	}
}

func compatChannelLayout(layout string) string {
	base, _, _ := strings.Cut(layout, "(")
	return base
}

func audioLabelRepeatsTitle(label, displayTitle string, track models.AudioTrack) bool {
	// A tag that is itself a language tag with a subtag, such as "de-DE" on a
	// de-AT track, is compared whole: a different region says something new.
	if strings.Contains(label, "-") {
		if tag := lang.CanonicalTag(label); tag != "" && lang.PrimaryLanguage(tag) != "" &&
			lang.PrimaryLanguage(tag) == lang.PrimaryLanguage(track.Language) {
			return strings.EqualFold(tag, lang.CanonicalTag(track.Language))
		}
	}
	known := map[string]bool{}
	switch {
	case track.Channels == 1:
		known["mono"], known["1.0"] = true, true
	case track.Channels == 2:
		known["stereo"], known["2.0"] = true, true
	case track.Channels > 2:
		known["surround"] = true
	}
	sources := []string{displayTitle, track.Language, track.Codec, compatChannelLayout(track.Layout)}
	sources = append(sources, lang.CodeAliases(lang.PrimaryLanguage(track.Language))...)
	for _, s := range sources {
		for _, word := range audioLabelWords(s) {
			known[word] = true
		}
	}
	for _, word := range audioLabelWords(label) {
		if !known[word] {
			return false
		}
	}
	return true
}

// audioCodecSpellings joins hyphenated codec names so "AC-3" and "E-AC-3"
// match the stored codecs ac3 and eac3.

var audioCodecSpellings = strings.NewReplacer("e-ac-3", "eac3", "ac-3", "ac3")

func audioLabelWords(s string) []string {
	words := strings.FieldsFunc(audioCodecSpellings.Replace(strings.ToLower(s)), func(r rune) bool {
		switch r {
		case '-', '_', '/', ',', '(', ')', '[', ']', ':', '|':
			return true
		}
		return unicode.IsSpace(r)
	})
	out := words[:0]
	for _, word := range words {
		// A trailing full stop ("English.") is punctuation; "5.1" keeps its dot.
		if word = strings.TrimRight(word, "."); word != "" {
			out = append(out, word)
		}
	}
	return out
}

func compatRegionalLanguageName(code string) string {
	canonical := lang.CanonicalTag(code)
	if !strings.Contains(canonical, "-") || lang.PrimaryLanguage(canonical) == "" {
		return ""
	}
	tag, err := language.Parse(canonical)
	// CanonicalTag keeps a three-letter second subtag as written, but Parse
	// reads it as an extended language and names that one instead: "es-lat"
	// would become "Latin" and "en-sdh" "Southern Kurdish".
	if err != nil || tag.String() != canonical || len(tag.Variants()) > 0 || len(tag.Extensions()) > 0 {
		return ""
	}
	base, _ := tag.Base()
	script, scriptConfidence := tag.Script()
	region, regionConfidence := tag.Region()
	scriptName, regionName := "", ""
	if scriptConfidence == language.Exact {
		scriptName = display.English.Scripts().Name(script)
	}
	if regionConfidence == language.Exact {
		regionName = display.English.Regions().Name(region)
	}
	// A subtag CLDR can't name would vanish from the label, so "ur-Aran-PK"
	// would read the same as "ur-PK" and "sr-Latn-CS" the same as "sr-Latn".
	if (scriptConfidence == language.Exact && scriptName == "") || (regionConfidence == language.Exact && regionName == "") {
		return ""
	}
	if base.String() == "sr" && script.String() == "Latn" && scriptConfidence == language.Exact {
		// CLDR names sr-Latn through its "sh" alias, "Serbo-Croatian",
		// which hides both the language and the script.
		qualifiers := []string{scriptName}
		if regionName != "" {
			qualifiers = append(qualifiers, regionName)
		}
		return display.English.Languages().Name(base) + " (" + strings.Join(qualifiers, ", ") + ")"
	}
	return display.English.Tags().Name(tag)
}

func storedSubtitleDeliveryURL(routeItemID, mediaSourceID string, streamIndex int, format, playSessionID string, storedID int) string {
	query := url.Values{storedSubtitleIDQuery: {strconv.Itoa(storedID)}}
	if playSessionID != "" {
		query.Set("PlaySessionId", playSessionID)
	}
	return subtitleStreamPath(routeItemID, mediaSourceID, streamIndex, format) + "?" + query.Encode()
}

// subtitleStreamPath is the subtitle stream route without a query. An external
// subtitle's Path is this route, sidecar or stored alike, so a client that
// fetches by Path gets the subtitle. A stored subtitle's Path resolves by its
// stream index against the current stored list; only its DeliveryUrl pins it
// by ID, because a query would hide the route's extension.

func subtitleStreamPath(routeItemID, mediaSourceID string, streamIndex int, format string) string {
	return fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/stream.%s", routeItemID, mediaSourceID, streamIndex, format)
}

func compatCompressor() func(http.Handler) http.Handler {
	types := slices.DeleteFunc(httpstream.DefaultCompressibleTypes(), func(t string) bool {
		return t == "text/vtt" || t == "image/svg+xml"
	})
	return httpstream.CompressExcept(skipCompatMediaCompression, types...)
}
