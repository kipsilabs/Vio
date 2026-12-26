package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Silo-Server/silo-server/internal/tonemap"
)

// copyFragmentTimelineManifest has three variable-length copy fragments from
// media sequence 9.
const copyFragmentTimelineManifest = "#EXTM3U\n" +
	"#EXT-X-VERSION:7\n" +
	"#EXT-X-TARGETDURATION:3\n" +
	"#EXT-X-MEDIA-SEQUENCE:9\n" +
	"#EXT-X-MAP:URI=\"init.mp4\"\n" +
	"#EXTINF:2.669000,\n" +
	"seg_00009.m4s\n" +
	"#EXTINF:1.669000,\n" +
	"seg_00010.m4s\n" +
	"#EXTINF:1.668000,\n" +
	"seg_00011.m4s\n"

// writeManifestFixture writes stream.m3u8 into dir, plus a one-byte file for
// each named segment so startupFilesReady passes.
func writeManifestFixture(t *testing.T, dir, manifest string, files ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "stream.m3u8"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if len(files) == 0 {
		autoFiles, _, _, _, _ := manifestStartupFiles([]byte(manifest), 100)
		files = autoFiles
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func TestBuildPlaybackManifest_CopyVideoUsesRealManifest(t *testing.T) {
	realEntries := []string{
		"#EXT-X-MEDIA-SEQUENCE:9",
		"#EXTINF:2.669000,",
		"#EXTINF:1.669000,",
		"#EXT-X-MAP:URI=\"segment/init.mp4?token=test\"",
		"segment/seg_00009.m4s?token=test",
		"segment/seg_00010.m4s?token=test",
	}
	tests := []struct {
		name          string
		totalDuration float64
		want          []string
		forbidden     []string
		tokenless     bool
	}{
		{
			name:          "known duration",
			totalDuration: 10,
			want:          append([]string{"#EXT-X-PLAYLIST-TYPE:EVENT", "#EXT-X-START:TIME-OFFSET=0.001,PRECISE=YES"}, realEntries...),
			// copy-mode manifest should not be synthetic VOD
			forbidden: []string{"#EXT-X-PLAYLIST-TYPE:VOD"},
			tokenless: true,
		},
		{
			// unknown duration — must fall back to real manifest
			name:          "unknown duration",
			totalDuration: 0,
			want:          realEntries,
			// unknown-duration manifest cannot promise append-only EVENT semantics
			forbidden: []string{"#EXT-X-PLAYLIST-TYPE:VOD", "#EXT-X-PLAYLIST-TYPE:EVENT", "#EXT-X-START:"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			writeManifestFixture(t, tempDir, copyFragmentManifest, "init.mp4", "seg_00009.m4s", "seg_00010.m4s")
			session := &TranscodeSession{
				outputDir: tempDir,
				opts: TranscodeOpts{
					TargetCodecVideo: "copy",
					TargetCodecAudio: "aac",
					SegmentDuration:  2,
					TotalDuration:    tt.totalDuration,
				},
			}

			got, err := session.BuildPlaybackManifest("segment/", "token=test")
			if err != nil {
				t.Fatalf("BuildPlaybackManifest: %v", err)
			}
			text := string(got)
			for _, want := range tt.want {
				if !strings.Contains(text, want) {
					t.Fatalf("manifest missing %q:\n%s", want, text)
				}
			}
			for _, forbidden := range tt.forbidden {
				if strings.Contains(text, forbidden) {
					t.Fatalf("manifest unexpectedly contains %q:\n%s", forbidden, text)
				}
			}
			if !tt.tokenless {
				return
			}

			tokenless, err := session.BuildPlaybackManifest("segment/", "")
			if err != nil {
				t.Fatalf("BuildPlaybackManifest tokenless: %v", err)
			}
			for _, want := range []string{
				"#EXT-X-MAP:URI=\"segment/init.mp4\"",
				"segment/seg_00009.m4s",
				"segment/seg_00010.m4s",
			} {
				if !strings.Contains(string(tokenless), want) {
					t.Fatalf("tokenless manifest missing %q:\n%s", want, tokenless)
				}
			}
			if strings.Contains(string(tokenless), "?st=") || strings.Contains(string(tokenless), "?token=") {
				t.Fatalf("tokenless manifest propagated a credential query:\n%s", tokenless)
			}
		})
	}
}

func TestBuildPlaybackManifest_AdvancedCopyGenerationKeepsHistoricalRemountPosition(t *testing.T) {
	tempDir := t.TempDir()
	const producedSegments = 160
	lines := []string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-TARGETDURATION:2",
		"#EXT-X-MEDIA-SEQUENCE:0",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		"#EXT-X-MAP:URI=\"init.mp4\"",
	}
	for i := range producedSegments {
		lines = append(lines, "#EXTINF:2.000000,", fmt.Sprintf("seg_%05d.m4s", i))
	}
	lines = append(lines, "")
	manifestPath := filepath.Join(tempDir, "stream.m3u8")
	writeManifestFixture(t, tempDir, strings.Join(lines, "\n"), "init.mp4", "seg_00000.m4s", "seg_00001.m4s")

	session := &TranscodeSession{
		outputDir: tempDir,
		opts: TranscodeOpts{
			TargetCodecVideo: "copy",
			TargetCodecAudio: "aac",
			SegmentDuration:  2,
			TotalDuration:    6_519,
		},
	}
	got, err := session.BuildPlaybackManifest("segment/", "token=test")
	if err != nil {
		t.Fatalf("BuildPlaybackManifest: %v", err)
	}
	text := string(got)
	for _, want := range []string{
		"#EXT-X-PLAYLIST-TYPE:EVENT",
		"#EXT-X-START:TIME-OFFSET=0.001,PRECISE=YES",
		"segment/seg_00025.m4s?token=test",
		"segment/seg_00159.m4s?token=test",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("advanced manifest missing %q:\n%s", want, text)
		}
	}
	timeline, err := parseManifestTimeline(got)
	if err != nil {
		t.Fatalf("parse advanced manifest: %v", err)
	}

	// Manifest stabilization is a pure presentation rewrite: when FFmpeg adds
	// the next segment, cadence advances by exactly one and the same stable tags
	// remain without duplication.
	lines = append(lines[:len(lines)-1], "#EXTINF:2.000000,", "seg_00160.m4s", "")
	if err := os.WriteFile(manifestPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("advance manifest: %v", err)
	}
	advanced, err := session.BuildPlaybackManifest("segment/", "token=test")
	if err != nil {
		t.Fatalf("BuildPlaybackManifest after cadence advance: %v", err)
	}
	advancedTimeline, err := parseManifestTimeline(advanced)
	if err != nil {
		t.Fatalf("parse advanced cadence: %v", err)
	}
	if len(advancedTimeline.entries) != len(timeline.entries)+1 || advancedTimeline.entries[len(advancedTimeline.entries)-1].number != 160 {
		t.Fatalf("advanced cadence = %d entries ending at %d", len(advancedTimeline.entries), advancedTimeline.entries[len(advancedTimeline.entries)-1].number)
	}
	if strings.Count(string(advanced), "#EXT-X-PLAYLIST-TYPE:EVENT") != 1 || strings.Count(string(advanced), "#EXT-X-START:") != 1 {
		t.Fatalf("stable tags duplicated after manifest advance:\n%s", advanced)
	}
}

func TestBuildPlaybackManifest_EncodedTranscodeUsesSyntheticVODManifest(t *testing.T) {
	session := &TranscodeSession{
		opts: TranscodeOpts{
			TargetCodecVideo: "h264",
			TargetCodecAudio: "aac",
			SegmentDuration:  2,
			TotalDuration:    5.1,
		},
	}

	got, err := session.BuildPlaybackManifest("segment/", "token=test")
	if err != nil {
		t.Fatalf("BuildPlaybackManifest: %v", err)
	}

	text := string(got)
	for _, want := range []string{
		"#EXT-X-PLAYLIST-TYPE:VOD",
		"#EXT-X-MEDIA-SEQUENCE:0",
		"#EXTINF:2.000000,",
		"#EXTINF:1.100000,",
		"segment/seg_00000.ts?token=test",
		"segment/seg_00002.ts?token=test",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("manifest missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "#EXT-X-MAP:") {
		t.Fatalf("encoded manifest should not use fMP4 init map:\n%s", text)
	}
}

// A resume generation starts at the segment boundary before the requested
// position. Listing the segments before it advertised media the generation
// cannot produce; a player prefetching the playlist's first entry requested
// one, and the segment layer restarted a healthy encoder for it.
func TestGenerateFullManifestStartsAtSeekAnchor(t *testing.T) {
	session := &TranscodeSession{opts: TranscodeOpts{
		TargetCodecVideo: "h264",
		TargetCodecAudio: "aac",
		SegmentDuration:  2,
		TotalDuration:    9010,
		SeekSeconds:      1632,
		// The v3 resume plan publishes the seek anchor as the transport origin.
		StreamOriginSeconds: 1632,
		StartSegmentNumber:  816,
	}}

	text := string(session.GenerateFullManifest("segment/", "token=test"))
	for _, want := range []string{
		"#EXT-X-PLAYLIST-TYPE:VOD",
		"#EXT-X-MEDIA-SEQUENCE:816",
		"segment/seg_00816.ts?token=test",
		"segment/seg_04504.ts?token=test",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("resume manifest missing %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"seg_00000", "seg_00815"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("resume manifest advertises unproducible segment %q:\n%s", unwanted, text)
		}
	}

	timeline, err := parseManifestTimeline([]byte(text))
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if len(timeline.entries) != 4505-816 || timeline.entries[0].number != 816 {
		t.Fatalf("manifest lists %d entries starting at %d, want %d from 816",
			len(timeline.entries), timeline.entries[0].number, 4505-816)
	}
}

// A session that began at the source start restarts at a later segment when the
// player seeks; its playlist must keep the whole source timeline so those
// positions stay addressable.
func TestGenerateFullManifestKeepsWholeTimelineAfterSourceZeroRestart(t *testing.T) {
	session := &TranscodeSession{opts: TranscodeOpts{
		TargetCodecVideo:   "h264",
		TargetCodecAudio:   "aac",
		SegmentDuration:    2,
		TotalDuration:      20,
		SeekSeconds:        16,
		StartSegmentNumber: 8,
	}}

	text := string(session.GenerateFullManifest("", ""))
	for _, want := range []string{"#EXT-X-MEDIA-SEQUENCE:0", "seg_00000.ts", "seg_00009.ts"} {
		if !strings.Contains(text, want) {
			t.Fatalf("source-zero restart manifest missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "#EXT-X-MEDIA-SEQUENCE:8") {
		t.Fatalf("source-zero restart manifest moved its timeline to the restart segment:\n%s", text)
	}
}

func TestSegmentRecoveryDecisionLeavesBeforeAnchorRequestsToTheClient(t *testing.T) {
	session := &TranscodeSession{
		outputDir: t.TempDir(),
		running:   true,
		opts: TranscodeOpts{
			TargetCodecVideo:    "h264",
			SegmentDuration:     2,
			TotalDuration:       9010,
			StartSegmentNumber:  816,
			StreamOriginSeconds: 1632,
		},
	}

	before := session.SegmentRecoveryDecision(0, time.Now())
	if before.Wait || before.RestartOnTimeout || before.Reason != "before_playlist_start" {
		t.Fatalf("before-anchor decision = %#v, want no wait and no restart", before)
	}

	resume := session.SegmentRecoveryDecision(816, time.Now())
	if !resume.Wait || resume.RestartOnTimeout || resume.Reason != "startup_manifest_not_ready" {
		t.Fatalf("resume-segment decision = %#v, want a startup wait", resume)
	}
}

// A whole-timeline session keeps the historical recovery: a backward request
// restarts FFmpeg at that segment, because its playlist still lists it.
func TestSegmentRecoveryDecisionRestartsBackwardSeekOnWholeTimeline(t *testing.T) {
	session := &TranscodeSession{
		outputDir: t.TempDir(),
		running:   true,
		opts: TranscodeOpts{
			TargetCodecVideo:   "h264",
			SegmentDuration:    2,
			TotalDuration:      9010,
			StartSegmentNumber: 600,
		},
	}

	decision := session.SegmentRecoveryDecision(0, time.Now())
	if !decision.RestartOnTimeout || decision.Reason != "before_start_segment" {
		t.Fatalf("backward-seek decision = %#v, want a seek restart", decision)
	}
}

// TestLongTitlePlaylistsCarryTheSignedQueryOnce renders each path that builds
// or rewrites a v3 media playlist, for a client that negotiated
// hls_variable_substitution_v1, and checks a four-hour title stays well under
// the 4 MiB a Roku player accepts while every segment URI resolves to exactly
// the URL the literal form names. The query is the size of a transcode's
// signed stream token (about 1.7 KB). A growing EVENT playlist must use the
// substituted form from its first fetch, even when the final duration is
// unknown, so its form never changes while it grows.
func TestLongTitlePlaylistsCarryTheSignedQueryOnce(t *testing.T) {
	const (
		fourHours = 4 * 60 * 60.0
		maxBytes  = 1 << 20
	)
	rawQuery := "st=" + strings.Repeat("eyJzaWQiOi", 165)
	encoded := TranscodeOpts{TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2, TotalDuration: fourHours, HLSVariableSubstitution: true}
	copyOpts := TranscodeOpts{TargetCodecVideo: "copy", TargetCodecAudio: "copy", SegmentDuration: 2, TotalDuration: fourHours, KeyframePlaylist: true, HLSVariableSubstitution: true}
	growing := copyOpts
	growing.TotalDuration = 0
	ext := hlsSegmentExtension(copyOpts)

	tests := []struct {
		name   string
		render func(t *testing.T) []byte
		want   []string
	}{
		{
			name: "encoded transcode, synthetic VOD",
			render: func(t *testing.T) []byte {
				return buildManifestForTest(t, &TranscodeSession{opts: encoded}, rawQuery)
			},
			want: literalSegmentURIs(7200, "segment/", ".ts", "?"+rawQuery, false),
		},
		{
			// A quote cannot sit in a definition's quoted-string value.
			name: "encoded transcode, query with a double quote",
			render: func(t *testing.T) []byte {
				return buildManifestForTest(t, &TranscodeSession{opts: encoded}, rawQuery+`&x="`)
			},
			want: literalSegmentURIs(7200, "segment/", ".ts", "?"+rawQuery+"&x=%22", false),
		},

		{
			name: "node playlist relayed by the API",
			render: func(t *testing.T) []byte {
				node := relayedNodePlaylist(t, ffmpegPlaylistFixture(7200, ext, true))
				manifest, err := AppendManifestQueryParamWithSubstitution(node, "st", strings.TrimPrefix(rawQuery, "st="))
				if err != nil {
					t.Fatal(err)
				}
				return manifest
			},
			want: literalSegmentURIs(7200, "segment/", ext, "?"+rawQuery, true),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest := tt.render(t)
			if len(manifest) >= maxBytes {
				t.Fatalf("playlist is %d bytes, want under %d", len(manifest), maxBytes)
			}
			if !bytes.Contains(manifest, []byte("#EXT-X-DEFINE:")) {
				t.Fatal("playlist carries no variable definition")
			}
			got := resolvePlaylistURIs(t, string(manifest))
			if len(got) != len(tt.want) {
				t.Fatalf("playlist resolves %d URIs, want %d", len(got), len(tt.want))
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("URI %d resolves to %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func realPlaylistSession(t *testing.T, opts TranscodeOpts, playlist string) *TranscodeSession {
	t.Helper()
	dir := t.TempDir()
	writeManifestFixture(t, dir, playlist)
	return &TranscodeSession{outputDir: dir, opts: opts}
}

// TestPlaylistsStayLiteralWithoutSubstitutionFeature pins the playlists the
// server builds or rewrites for a client that did not negotiate
// hls_variable_substitution_v1 (AetherEngine on Apple platforms parses them
// itself, and the webOS and Tizen AVPlay native players do not resolve
// EXT-X-DEFINE): however long the title, every URI keeps the literal query,
// byte for byte.
func TestPlaylistsStayLiteralWithoutSubstitutionFeature(t *testing.T) {
	token := strings.Repeat("eyJzaWQiOi", 165)
	opts := TranscodeOpts{TargetCodecVideo: "copy", TargetCodecAudio: "copy", SegmentDuration: 2, TotalDuration: 4 * 60 * 60}
	ext := hlsSegmentExtension(opts)

	encoded := TranscodeOpts{TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2, TotalDuration: 4 * 60 * 60}
	keyframeOpts := opts
	keyframeOpts.KeyframePlaylist = true
	for name, session := range map[string]*TranscodeSession{
		"encoded transcode, synthetic VOD":       {opts: encoded},
		"copy remux, complete keyframe playlist": {opts: keyframeOpts, copyPlan: &copySegmentPlan{durations: slices.Repeat([]float64{2.002}, 7200)}},
	} {
		manifest := buildManifestForTest(t, session, "st="+token)
		if bytes.Contains(manifest, []byte("#EXT-X-DEFINE")) || bytes.Contains(manifest, []byte("#EXT-X-VERSION:8")) {
			t.Fatalf("%s: playlist uses EXT-X-DEFINE without the feature", name)
		}
		if got := bytes.Count(manifest, []byte("?st="+token+"\n")); got != 7200 {
			t.Fatalf("%s: %d segment URIs carry the literal query, want 7200", name, got)
		}
	}
	fixture := ffmpegPlaylistFixture(7200, ext, true)
	literal := func(playlist, prefix, suffix string) string {
		lines := strings.Split(playlist, "\n")
		for i, line := range lines {
			switch {
			case strings.HasPrefix(line, "#EXT-X-MAP:URI=\""):
				lines[i] = `#EXT-X-MAP:URI="` + prefix + strings.TrimSuffix(strings.TrimPrefix(line, `#EXT-X-MAP:URI="`), `"`) + suffix + `"`
			case line != "" && line[0] != '#':
				lines[i] = prefix + line + suffix
			}
		}
		return strings.Join(lines, "\n")
	}

	event := buildManifestForTest(t, realPlaylistSession(t, opts, fixture), "st="+token)
	if want := literal(string(stabilizeCopyHLSRemountTimeline([]byte(fixture), opts)), "segment/", "?st="+token); string(event) != want {
		t.Fatal("copy EVENT playlist differs from the literal form")
	}
	relayed, err := AppendManifestQueryParam(relayedNodePlaylist(t, fixture), "st", token)
	if err != nil {
		t.Fatal(err)
	}
	if want := literal(fixture, "segment/", "?st="+token); string(relayed) != want {
		t.Fatal("relayed node playlist differs from the literal form")
	}
}

// literalSegmentURIs lists a playlist's URIs as the literal form names them.
func literalSegmentURIs(n int, prefix, ext, suffix string, init bool) []string {
	uris := make([]string, 0, n+1)
	if init {
		uris = append(uris, prefix+"init.mp4"+suffix)
	}
	for i := range n {
		uris = append(uris, fmt.Sprintf("%sseg_%05d%s%s", prefix, i, ext, suffix))
	}
	return uris
}

func buildManifestForTest(t *testing.T, session *TranscodeSession, rawQuery string) []byte {
	t.Helper()
	manifest, err := session.BuildPlaybackManifest("segment/", rawQuery)
	if err != nil {
		t.Fatalf("BuildPlaybackManifest: %v", err)
	}
	return manifest
}

// ffmpegPlaylistFixture is FFmpeg's fMP4 copy playlist after n segments.
func ffmpegPlaylistFixture(n int, ext string, ended bool) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:3\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-MAP:URI=\"init.mp4\"\n")
	for i := range n {
		fmt.Fprintf(&b, "#EXTINF:2.002000,\nseg_%05d%s\n", i, ext)
	}
	if ended {
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	return b.String()
}

// relayedNodePlaylist is what a transcode node serves the API's relay for a
// request without a query: FFmpeg's playlist under segment/.
func relayedNodePlaylist(t *testing.T, playlist string) []byte {
	t.Helper()
	manifest, err := RewriteManifestPaths([]byte(playlist), "segment/", "")
	if err != nil {
		t.Fatalf("RewriteManifestPaths: %v", err)
	}
	return manifest
}

var (
	playlistDefinePattern    = regexp.MustCompile(`^#EXT-X-DEFINE:NAME="([A-Za-z0-9_-]+)",VALUE="([^"]*)"$`)
	playlistReferencePattern = regexp.MustCompile(`\{\$([A-Za-z0-9_-]+)\}`)
	playlistMapURIPattern    = regexp.MustCompile(`URI="([^"]*)"`)
)

// resolvePlaylistURIs returns a media playlist's init and segment URIs after
// HLS variable substitution, failing on a definition that precedes protocol
// version 8, a duplicate definition, or an undefined reference.
func resolvePlaylistURIs(t *testing.T, manifest string) []string {
	t.Helper()
	version := 1
	vars := map[string]string{}
	var uris []string
	for line := range strings.SplitSeq(manifest, "\n") {
		var uri string
		switch {
		case strings.HasPrefix(line, "#EXT-X-VERSION:"):
			version, _ = strconv.Atoi(strings.TrimPrefix(line, "#EXT-X-VERSION:"))
			continue
		case strings.HasPrefix(line, "#EXT-X-DEFINE:"):
			m := playlistDefinePattern.FindStringSubmatch(line)
			if m == nil || version < 8 {
				t.Fatalf("invalid definition %.80q at protocol version %d", line, version)
			}
			if _, dup := vars[m[1]]; dup {
				t.Fatalf("variable %q defined twice", m[1])
			}
			vars[m[1]] = m[2]
			continue
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			m := playlistMapURIPattern.FindStringSubmatch(line)
			if m == nil {
				t.Fatalf("map without URI: %q", line)
			}
			uri = m[1]
		case line == "" || line[0] == '#':
			continue
		default:
			uri = line
		}
		uris = append(uris, playlistReferencePattern.ReplaceAllStringFunc(uri, func(ref string) string {
			value, ok := vars[ref[2:len(ref)-1]]
			if !ok {
				t.Fatalf("undefined variable reference %q", ref)
			}
			return value
		}))
	}
	return uris
}

// TestLongestTitleRefusesOnlyAnOversizedQuery: a query within
// maxManifestQueryBytes still adds up to 800 MB on the longest title for a
// client that gets it on every URI, so the playlist is refused instead of
// built. The largest real query fits there, and a client that gets the query
// once through EXT-X-DEFINE is never refused for a size it doesn't receive.
func TestLongestTitleRefusesOnlyAnOversizedQuery(t *testing.T) {
	const segments = maxSyntheticManifestSegments
	oversized := "token=" + strings.Repeat("a", 16_000)
	session := &TranscodeSession{opts: TranscodeOpts{TargetCodecVideo: "h264", TargetCodecAudio: "aac", SegmentDuration: 2, TotalDuration: 2 * segments}}
	if manifest, err := session.BuildPlaybackManifest("segment/", oversized); !errors.Is(err, ErrManifestQueryTooLong) {
		t.Errorf("oversized query = %d bytes, %v; want ErrManifestQueryTooLong", len(manifest), err)
	}
	// A stream token with every claim set and a 400-byte media path. Only the
	// size is worked out: the playlist itself would be 128 MB.
	if _, _, _, err := syntheticManifestQuery(segments, "st="+strings.Repeat("a", 2_500), false); err != nil {
		t.Errorf("largest real query: %v", err)
	}
	session.opts.HLSVariableSubstitution = true
	if _, err := session.BuildPlaybackManifest("segment/", oversized); err != nil {
		t.Errorf("oversized query carried once: %v", err)
	}
}

func TestBuildSourceAlignedPlaybackManifestAnchorsSeekedRealPlaylist(t *testing.T) {
	tempDir := t.TempDir()
	manifest := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:3",
		"#EXT-X-TARGETDURATION:2",
		"#EXT-X-MEDIA-SEQUENCE:8",
		"#EXTINF:2.000000,",
		"seg_00008.ts",
		"#EXTINF:2.000000,",
		"seg_00009.ts",
		"",
	}, "\n")
	writeManifestFixture(t, tempDir, manifest)

	session := &TranscodeSession{
		outputDir: tempDir,
		opts: TranscodeOpts{
			TargetCodecVideo:   "h264",
			TargetCodecAudio:   "aac",
			SegmentDuration:    2,
			TotalDuration:      1_000_000,
			SeekSeconds:        17.3,
			StartSegmentNumber: 8,
			FastStart:          true,
			HWAccel:            transcodeHWQSV,
		},
	}

	got, err := session.BuildSourceAlignedPlaybackManifest("segment/", "source_timeline=1")
	if err != nil {
		t.Fatalf("BuildSourceAlignedPlaybackManifest: %v", err)
	}
	text := string(got)
	for _, want := range []string{
		"#EXT-X-VERSION:8",
		"#EXT-X-TARGETDURATION:3",
		"#EXT-X-MEDIA-SEQUENCE:0",
		"#EXT-X-GAP\n#EXTINF:2.162500,\nsegment/source_timeline_gap.ts?source_timeline=1",
		"segment/seg_00008.ts?source_timeline=1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("source-aligned manifest missing %q:\n%s", want, text)
		}
	}
	if gap := strings.Index(text, "source_timeline_gap.ts"); gap < 0 || gap > strings.Index(text, "seg_00008.ts") {
		t.Fatalf("timeline gap must precede the first real segment:\n%s", text)
	}
	if count := strings.Count(text, "#EXT-X-GAP"); count != 8 {
		t.Fatalf("timeline gap count = %d, want 8:\n%s", count, text)
	}
}

func TestTranscodeSession_SegmentStartTimeUsesManifestTimeline(t *testing.T) {
	tempDir := t.TempDir()
	writeManifestFixture(t, tempDir, copyFragmentTimelineManifest)

	session := &TranscodeSession{
		outputDir: tempDir,
		opts: TranscodeOpts{
			SeekSeconds:      18.261,
			TargetCodecVideo: "copy",
		},
	}

	tests := []struct {
		segment int
		want    float64
	}{
		{segment: 9, want: 18.261},
		{segment: 10, want: 20.93},
		{segment: 11, want: 22.599},
	}

	for _, tc := range tests {
		got, ok, err := session.SegmentStartTime(tc.segment)
		if err != nil {
			t.Fatalf("SegmentStartTime(%d): %v", tc.segment, err)
		}
		if !ok {
			t.Fatalf("SegmentStartTime(%d) reported segment missing", tc.segment)
		}
		if math.Abs(got-tc.want) > 0.0001 {
			t.Fatalf("SegmentStartTime(%d) = %.6f, want %.6f", tc.segment, got, tc.want)
		}
	}

	if _, ok, err := session.SegmentStartTime(12); err != nil {
		t.Fatalf("SegmentStartTime(12): %v", err)
	} else if ok {
		t.Fatal("SegmentStartTime(12) should report missing segment")
	}
}

func TestResolveSegmentRecoveryTarget_CopyMapsActualAnchorToManifestNumber(t *testing.T) {
	tests := []struct {
		name             string
		anchorMillis     int
		wantStartSegment int
		wantOrigin       float64
	}{
		{name: "Matroska pre-roll uses preceding manifest slot", anchorMillis: 18000, wantStartSegment: 9, wantOrigin: 18},
		{name: "MP4 exact seek keeps requested manifest slot", anchorMillis: 20669, wantStartSegment: 10, wantOrigin: 20.669},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			writeManifestFixture(t, tempDir, copyFragmentTimelineManifest)
			ffmpegPath := filepath.Join(tempDir, "ffmpeg")
			probe := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '#tb 0: 1/1000'\nprintf '%%s\\n' '0, %d, %d, 41, 1024, 0x12345678'\n", tt.anchorMillis, tt.anchorMillis)
			if err := os.WriteFile(ffmpegPath, []byte(probe), 0o755); err != nil {
				t.Fatalf("write fake ffmpeg: %v", err)
			}

			session := &TranscodeSession{
				outputDir: tempDir,
				opts: TranscodeOpts{
					InputPath:              "/media/movie.mkv",
					FFmpegPath:             ffmpegPath,
					SeekSeconds:            18.261,
					StreamOriginSeconds:    18,
					CopySeekAnchorResolved: true,
					TargetCodecVideo:       "copy",
					SegmentDuration:        2,
					StartSegmentNumber:     9,
				},
			}

			target, ok, err := session.ResolveSegmentRecoveryTarget(context.Background(), 10)
			if err != nil {
				t.Fatalf("ResolveSegmentRecoveryTarget: %v", err)
			}
			if !ok {
				t.Fatal("ResolveSegmentRecoveryTarget returned ok=false")
			}
			if math.Abs(target.SeekSeconds-20.669) > 0.0001 {
				t.Fatalf("SeekSeconds = %.6f, want 20.669", target.SeekSeconds)
			}
			if target.StartSegmentNumber != tt.wantStartSegment {
				t.Fatalf("StartSegmentNumber = %d, want %d", target.StartSegmentNumber, tt.wantStartSegment)
			}
			if math.Abs(target.StreamOriginSeconds-tt.wantOrigin) > 0.0001 || !target.CopySeekAnchorResolved {
				t.Fatalf("copy anchor = %.6f resolved=%v, want %.6f resolved=true", target.StreamOriginSeconds, target.CopySeekAnchorResolved, tt.wantOrigin)
			}
		})
	}
}

func TestRestartSeekTarget(t *testing.T) {
	tests := []struct {
		name     string
		manifest string // written to the output dir when non-empty
		opts     TranscodeOpts
		segment  int
		wantOK   bool
		want     float64
	}{
		// Copy-mode fragments have variable durations, so a segment the manifest
		// can't yet place must NOT fall back to fixed-duration seg×dur math (which
		// would seek FFmpeg to the wrong source time and desync A/V). Instead it
		// reports the seek target as unresolved (0, false, nil).
		{
			name: "copy segment outside manifest is unresolved",
			manifest: strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-VERSION:7",
				"#EXT-X-TARGETDURATION:3",
				"#EXT-X-MEDIA-SEQUENCE:9",
				"#EXT-X-MAP:URI=\"init.mp4\"",
				"#EXTINF:2.669000,",
				"seg_00009.m4s",
				"#EXTINF:1.669000,",
				"seg_00010.m4s",
				"",
			}, "\n"),
			opts:    TranscodeOpts{SeekSeconds: 18.261, TargetCodecVideo: "copy", SegmentDuration: 2},
			segment: 50,
		},
		{
			name:    "encoded uses fixed duration math",
			opts:    TranscodeOpts{TargetCodecVideo: "h264", SegmentDuration: 2},
			segment: 50,
			wantOK:  true,
			want:    100,
		},
		// A freshly reconstructed copy-mode window has a near-empty/absent manifest
		// (ErrManifestNotReady). The seek target must be reported unresolved
		// (0, false, nil) so the caller retries instead of seeking to a fabricated
		// seg×dur position.
		{
			name:    "copy manifest not ready is unresolved",
			opts:    TranscodeOpts{TargetCodecVideo: "copy", SegmentDuration: 2},
			segment: 10,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session := &TranscodeSession{outputDir: t.TempDir(), opts: tt.opts}
			if tt.manifest != "" {
				writeManifestFixture(t, session.outputDir, tt.manifest)
			}
			got, ok, err := session.RestartSeekTarget(tt.segment)
			if err != nil {
				t.Fatalf("RestartSeekTarget: %v", err)
			}
			if ok != tt.wantOK || got != tt.want {
				t.Fatalf("RestartSeekTarget(%d) = %f, %v; want %f, %v", tt.segment, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestWaitForSegment_RestartingSessionReturnsNotFoundInsteadOfTranscodeFailed(t *testing.T) {
	session := &TranscodeSession{
		outputDir:  t.TempDir(),
		restarting: &restartFlight{done: make(chan struct{})},
		waitErr:    errors.New("signal: killed"),
	}

	_, err := session.WaitForSegment("seg_00010.m4s", 5*time.Millisecond)
	if !errors.Is(err, ErrSegmentNotFound) {
		t.Fatalf("WaitForSegment error = %v, want ErrSegmentNotFound", err)
	}
}

// A segment wait ends as soon as its request does, whether FFmpeg is running
// or restarting, instead of polling until the timeout for a client that left.
func TestWaitForOpenSegmentContextEndsWithTheRequest(t *testing.T) {
	for _, tt := range []struct {
		name       string
		restarting bool
	}{
		{name: "running"},
		{name: "restarting", restarting: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				session := &TranscodeSession{outputDir: t.TempDir(), running: true}
				if tt.restarting {
					session.restarting = &restartFlight{done: make(chan struct{})}
				}
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(50*time.Millisecond, cancel)

				started := time.Now()
				_, err := session.WaitForOpenSegmentContext(ctx, "seg_00010.ts", 30*time.Second)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("WaitForOpenSegmentContext error = %v, want context.Canceled", err)
				}
				if waited := time.Since(started); waited > 50*time.Millisecond {
					t.Fatalf("wait returned %v after it started, want when the request ended at 50ms", waited)
				}
			})
		})
	}
}

func noRestart(t *testing.T, d SegmentRecoveryDecision) {
	t.Helper()
	if d.RestartOnTimeout {
		t.Fatal("RestartOnTimeout = true, want false")
	}
}

func waitsWithoutRestart(t *testing.T, d SegmentRecoveryDecision) {
	t.Helper()
	if d.WaitTimeout != 12*time.Second {
		t.Fatalf("WaitTimeout = %s, want 12s", d.WaitTimeout)
	}
	noRestart(t, d)
}

var segmentRecoveryDecisionCases = []struct {
	name                 string
	setup                func(t *testing.T, dir string, now time.Time)
	running, restarting  bool
	lastRequestedSegment int
	startSegment         int
	// requestFrontier is the highest segment previously requested. waiting
	// lists registered requests, including the current one for duplicate checks.
	requestFrontier int
	waiting         []int
	// restartStart is where the restart under way starts FFmpeg.
	restartStart int
	request      int
	wantWait     bool
	wantReason   string
	check        func(*testing.T, SegmentRecoveryDecision)
}{
	{
		name: "waits for fresh next segment",
		setup: func(t *testing.T, dir string, now time.Time) {
			writeManifestRange(t, dir, 224, 227, ".ts")
			writeSegmentFile(t, dir, "seg_00224.ts", []byte("x"), now.Add(-2*time.Second))
			writeSegmentFile(t, dir, "seg_00225.ts", []byte("x"), now.Add(-time.Second))
			writeSegmentFile(t, dir, "seg_00226.ts", nil, now)
		},
		running: true, lastRequestedSegment: 225, startSegment: 224, request: 226,
		wantWait: true, wantReason: "near_produced_head",
		check: func(t *testing.T, d SegmentRecoveryDecision) {
			waitsWithoutRestart(t, d)
			if p := d.Progress; p.ProducedHead != 225 || !p.HasManifest {
				t.Fatalf("progress = %+v, want ready files ending at 225 with a manifest", p)
			}
		},
	},
	{
		name:    "uses longer wait for startup segment",
		running: true, startSegment: 0, request: 0,
		wantWait: true, wantReason: "startup_manifest_not_ready",
		check: waitsWithoutRestart,
	},
	{
		name:    "restarts for a forward seek when the first segment is stale and rate is unknown",
		setup:   producedRun(41, 41, 7*time.Second, 6*time.Second),
		running: true, startSegment: 41, requestFrontier: 41, request: 44,
		wantReason: "request_beyond_produced_window",
	},

	{
		name:    "waits for a repeated request while a slow encode keeps pace",
		setup:   producedRun(0, 3, 7*time.Second, 6*time.Second),
		running: true, waiting: []int{4}, request: 4,
		wantWait: true, wantReason: "near_produced_head", check: waitsWithoutRestart,
	},
	{
		name: "restarts when produced output is stale",
		setup: func(t *testing.T, dir string, now time.Time) {
			writeManifestRange(t, dir, 224, 226, ".ts")
			writeSegmentFile(t, dir, "seg_00224.ts", []byte("x"), now.Add(-12*time.Second))
			writeSegmentFile(t, dir, "seg_00225.ts", []byte("x"), now.Add(-10*time.Second))
		},
		running: true, lastRequestedSegment: 225, startSegment: 224, request: 226,
		wantReason: "produced_output_stale",
		check: func(t *testing.T, d SegmentRecoveryDecision) {
			if !d.RestartOnTimeout {
				t.Fatal("RestartOnTimeout = false, want true")
			}
		},
	},
	{
		name: "does not use stale request history as produced head",
		setup: func(t *testing.T, dir string, now time.Time) {
			writeManifestRange(t, dir, 833, 833, ".ts")
			writeSegmentFile(t, dir, "seg_00833.ts", []byte("x"), now.Add(-time.Second))
		},
		running: true, lastRequestedSegment: 2446, startSegment: 833, request: 1597,
		wantReason: "request_beyond_produced_window",
		check: func(t *testing.T, d SegmentRecoveryDecision) {
			if d.Progress.ProducedHead != 833 {
				t.Fatalf("ProducedHead = %d, want 833", d.Progress.ProducedHead)
			}
		},
	},
	// Half of issue #243's seek-freeze: while a restart is already in
	// flight, a concurrent segment request must WAIT for the restart's
	// output rather than trigger another restart. Without this, pipelined
	// HLS segment requests spawn dueling ffmpeg restarts that keep
	// preempting the segment the player is blocked on. A timed-out wait
	// must re-decide, not blindly restart.
	{
		name:       "waits while restarting",
		restarting: true, startSegment: 0, request: 10,
		wantWait: true, wantReason: "transcode_restarting",
		check: noRestart,
	},
	// A player sent this request with the one that restarted FFmpeg, but it
	// arrived later and the new run starts past it: it restarts FFmpeg
	// lower once that restart is done, rather than wait for a segment no
	// run writes.
	{
		name:       "restarts below the restart under way",
		restarting: true, restartStart: 14, request: 12,
		wantReason: "below_restart_start",
	},
	// A player fetching in order over parallel connections (Roku keeps up
	// to five requests open) asks past the two-segment window when the
	// encoder is behind it. Restarting FFmpeg at the farthest request
	// strands the nearer ones, so it waits.
	{
		name:    "waits behind a waiting request however slow the encoder",
		setup:   producedRun(0, 11, 3*time.Second, 0),
		running: true, requestFrontier: 15, waiting: []int{12, 13, 15}, request: 17,
		wantWait: true, wantReason: "parallel_prefetch", check: waitsWithoutRestart,
	},
	{
		name:    "restarts for a seek past the player's fetch",
		setup:   producedRun(0, 11, time.Second, 0),
		running: true, requestFrontier: 13, request: 40,
		wantReason: "request_beyond_produced_window",
	},

	{
		name:  "copy video keeps the two-segment window",
		setup: producedRun(0, 11, time.Second, 0),
		codec: "copy", running: true, requestFrontier: 13, request: 14,
		wantReason: "request_beyond_produced_window",
	},
}

func TestSegmentRecoveryDecision(t *testing.T) {
	for _, tt := range segmentRecoveryDecisionCases {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			if tt.setup != nil {
				tt.setup(t, dir, now)
			}
			session := &TranscodeSession{
				outputDir:            dir,
				running:              tt.running,
				lastRequestedSegment: tt.lastRequestedSegment,
				opts: TranscodeOpts{
					TargetCodecVideo:   "h264",
					SegmentDuration:    2,
					StartSegmentNumber: tt.startSegment,
				},
			}
			if tt.restarting {
				session.restarting = &restartFlight{done: make(chan struct{})}
			}

			decision := session.SegmentRecoveryDecision(tt.request, now)
			if decision.Wait != tt.wantWait {
				t.Fatalf("Wait = %v, want %v (reason=%s)", decision.Wait, tt.wantWait, decision.Reason)
			}
			if decision.Reason != tt.wantReason {
				t.Fatalf("Reason = %q, want %s", decision.Reason, tt.wantReason)
			}
			tt.check(t, decision)
		})
	}
}

// fakeFFmpegSession is an encoded transcode of a 160 s file whose FFmpeg is
// a shell script: each run writes segments 72-74 when writeSegments is set,
// prints stderr and exits with exitCode.
func fakeFFmpegSession(t *testing.T, codec string, writeSegments bool, stderr string, exitCode int) *TranscodeSession {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(t.TempDir(), "ffmpeg")
	ext := hlsSegmentExtension(TranscodeOpts{TargetCodecVideo: codec})
	body := "#!/bin/sh\n"
	if writeSegments {
		body += "for n in 72 73 74; do printf x > seg_000$n" + ext + "; done\n" +
			"printf '#EXTM3U\\n#EXT-X-TARGETDURATION:2\\n#EXT-X-MEDIA-SEQUENCE:72\\n" +
			"#EXTINF:2.0,\\nseg_00072" + ext + "\\n#EXTINF:2.0,\\nseg_00073" + ext + "\\n#EXTINF:1.5,\\nseg_00074" + ext + "\\n#EXT-X-ENDLIST\\n' > stream.m3u8\n"
	}
	body += fmt.Sprintf("echo '%s' >&2\nexit %d\n", stderr, exitCode)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &TranscodeSession{
		outputDir: dir,
		opts: TranscodeOpts{
			SessionID:        "sess-eof",
			FFmpegPath:       script,
			OutputDir:        dir,
			TargetCodecVideo: codec,
			SegmentDuration:  2,
			TotalDuration:    160,
		},
	}
	t.Cleanup(func() {
		s.StopThrottler()
		_ = s.Close()
	})
	return s
}

// runFakeFFmpeg restarts s at segment and waits for its FFmpeg to exit.
func runFakeFFmpeg(t *testing.T, s *TranscodeSession, segment int) {
	t.Helper()
	if err := s.Restart(context.Background(), float64(segment*2), segment); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("fake FFmpeg did not exit")
	}
}

// A file whose container outlasts its streams lists segments FFmpeg never
// writes. FFmpeg finishing the input cleanly is the end of the stream: a
// request past its last segment must end playback rather than seek-restart
// FFmpeg past the end, which writes nothing and is requested again. A
// failed FFmpeg is a crash and still restarts, and so is one that exits 0
// after its input failed (a source read cut short), which ends its output
// early. Copy-video serves FFmpeg's own playlist, whose segments a seek
// re-cuts, and another audio track can run longer: neither uses the end.
func TestSegmentRecoveryAfterFFmpegExits(t *testing.T) {
	const demuxError = "[in#0/matroska,webm @ 0x1] Error during demuxing: Input/output error"
	for _, tt := range []struct {
		name        string
		exitCode    int
		stderr      string
		switchAudio bool
		request     int
		wantEnd     bool
		wantReason  string
	}{
		{"clean exit ends the stream past its last segment", 0, "", false, 75, true, "past_end_of_stream"},
		{"clean exit still restarts before its first segment", 0, "", false, 10, false, "transcode_not_running"},
		{"failed exit restarts past its last segment", 1, "", false, 75, false, "transcode_not_running"},
		{"exit after a demux error restarts past its last segment", 0, demuxError, false, 75, false, "transcode_not_running"},
		{"another audio track restarts past the end", 0, "", true, 75, false, "transcode_not_running"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := fakeFFmpegSession(t, "h264", true, tt.stderr, tt.exitCode)
			runFakeFFmpeg(t, s, 72)
			if tt.switchAudio {
				s.SetAudioTrackIndex(1)
			}

			decision := s.SegmentRecoveryDecision(tt.request, time.Now())
			if decision.Reason != tt.wantReason {
				t.Fatalf("Reason = %q, want %q", decision.Reason, tt.wantReason)
			}
			if decision.Wait {
				t.Fatalf("decision = %+v, want no wait", decision)
			}
			name := segmentFilename(tt.request, s.Opts())
			restarted := false
			_, err := OpenSegmentWithRecovery(context.Background(), s, name, SegmentRecoveryOptions{
				Restart: func(context.Context, int, time.Time) (SegmentRecoveryTarget, bool, error) {
					restarted = true
					return SegmentRecoveryTarget{}, false, nil
				},
			})
			if restarted == tt.wantEnd {
				t.Fatalf("restarted = %v, want a restart only when the stream has not ended", restarted)
			}
			rec := httptest.NewRecorder()
			served := s.ServePastEndOfStream(rec, name, err)
			if served != tt.wantEnd {
				t.Fatalf("ServePastEndOfStream(%d, %v) = %v, want %v", tt.request, err, served, tt.wantEnd)
			}
			if !served && !errors.Is(err, ErrSegmentNotFound) {
				t.Fatalf("err = %v, want ErrSegmentNotFound", err)
			}
			if served && (rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "video/mp2t" ||
				!bytes.Equal(rec.Body.Bytes(), genericTSProgramTables())) {
				t.Fatalf("end of stream = %d %q (% x), want 200 video/mp2t with a PAT and PMT", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes())
			}
			if end, ok := s.LearnedStreamEnd(); tt.wantEnd && (!ok || end.Seconds != 149.5 || end.PlannedSeconds != 160 || end.ReadSince.IsZero()) {
				t.Fatalf("LearnedStreamEnd() = %+v, %v; want 149.5 (the run from 144 s wrote 5.5 s), planned 160, read since the run started", end, ok)
			}
		})
	}
}

// A run that wrote nothing only shows that the media ends before the segment
// it started at. A seek straight into the tail learns the end that way, and
// the request answers the end of the stream rather than not found, which the
// player retries into another restart. Such a run never moves a known end
// later, and one that started at segment 0 shows nothing about the media.
// A request waiting on the restart lock checks the end again.
func TestEmptyRunsBoundTheStreamEnd(t *testing.T) {
	t.Run("a seek into the tail ends the stream", func(t *testing.T) {
		s := fakeFFmpegSession(t, "h264", false, "", 0)
		restarts := 0
		name := "seg_00076.ts"
		_, err := OpenSegmentWithRecovery(context.Background(), s, name, SegmentRecoveryOptions{
			Restart: func(ctx context.Context, segNum int, _ time.Time) (SegmentRecoveryTarget, bool, error) {
				restarts++
				return s.RestartSegmentSince(ctx, segNum, time.Time{})
			},
		})
		if restarts != 1 {
			t.Fatalf("restarts = %d, want 1", restarts)
		}
		rec := httptest.NewRecorder()
		if !s.ServePastEndOfStream(rec, name, err) || rec.Code != http.StatusOK {
			t.Fatalf("err = %v, answer %d; want the end of the stream", err, rec.Code)
		}
		if _, ok := s.LearnedStreamEnd(); ok {
			t.Fatal("LearnedStreamEnd() ok from a run that wrote nothing, want no seconds")
		}
		if _, _, err := s.RestartSegmentSince(context.Background(), 77, time.Time{}); !errors.Is(err, ErrPastEndOfStream) {
			t.Fatalf("RestartSegmentSince(77) = %v, want ErrPastEndOfStream without a restart", err)
		}
	})
}

type recordingWriteCloser struct {
	writes string
}

func (w *recordingWriteCloser) Write(p []byte) (int, error) {
	w.writes += string(p)
	return len(p), nil
}

func (w *recordingWriteCloser) Close() error {
	return nil
}

func writeManifestRange(t testing.TB, dir string, first int, last int, ext string) {
	t.Helper()

	lines := []string{
		"#EXTM3U",
		"#EXT-X-VERSION:3",
		"#EXT-X-TARGETDURATION:2",
		"#EXT-X-MEDIA-SEQUENCE:" + strconv.Itoa(first),
		"#EXT-X-INDEPENDENT-SEGMENTS",
	}
	for i := first; i <= last; i++ {
		lines = append(lines, "#EXTINF:2.000000,", fmt.Sprintf("seg_%05d%s", i, ext))
	}
	lines = append(lines, "")

	if err := os.WriteFile(filepath.Join(dir, "stream.m3u8"), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func writeSegmentFile(t *testing.T, dir string, name string, data []byte, modTime time.Time) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatalf("write segment %s: %v", name, err)
	}
	if err := os.Chtimes(filepath.Join(dir, name), modTime, modTime); err != nil {
		t.Fatalf("chtimes segment %s: %v", name, err)
	}
}

func TestSegmentProgressFindsNewestListedSegment(t *testing.T) {
	// Each playlist lists segments 0-9. Segments in present are written in
	// order, two seconds apart, as FFmpeg writes them; empty ones after them.
	tests := []struct {
		name     string
		start    int
		present  []int
		empty    []int
		wantHead int
		wantLast int // the segment whose write time is reported, or -1 for none
	}{
		{name: "pruned prefix", present: []int{6, 7, 8, 9}, wantHead: 9, wantLast: 9},
		{
			name:    "missing and zero-byte tail, gap, unlisted newer file",
			present: []int{0, 1, 2, 5, 6, 12}, empty: []int{7},
			wantHead: 6, wantLast: 6,
		},
		{name: "playlist left behind a later start", start: 40, present: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, wantHead: 39, wantLast: 9},
		{name: "nothing listed on disk", start: 3, wantHead: 2, wantLast: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifestRange(t, dir, 0, 9, ".ts")
			written := time.Now().Add(-time.Hour).Truncate(time.Second)
			writtenAt := map[int]time.Time{}
			write := func(n int, data []byte) {
				written = written.Add(2 * time.Second)
				writeSegmentFile(t, dir, fmt.Sprintf("seg_%05d.ts", n), data, written)
				writtenAt[n] = written
			}
			for _, n := range tt.present {
				write(n, []byte("x"))
			}
			for _, n := range tt.empty {
				write(n, nil)
			}
			session := &TranscodeSession{outputDir: dir, running: true, opts: TranscodeOpts{
				TargetCodecVideo: "h264", SegmentDuration: 2, StartSegmentNumber: tt.start,
			}}

			got := session.SegmentProgress(time.Now())
			if got.ProducedHead != tt.wantHead || !got.LastProducedAt.Equal(writtenAt[tt.wantLast]) || !got.HasManifest {
				t.Fatalf("progress head %d, last produced %v, manifest %t; want head %d, last produced %v (segment %d), manifest true",
					got.ProducedHead, got.LastProducedAt, got.HasManifest, tt.wantHead, writtenAt[tt.wantLast], tt.wantLast)
			}
		})
	}
}

// BenchmarkSegmentProgress reads progress from a playlist whose segments are
// all still on disk: 3,600 entries is a two-hour title at the default segment
// length, and 50,000 is the playlist cap FFmpeg is started with.
func BenchmarkSegmentProgress(b *testing.B) {
	for _, entries := range []int{3_600, maxSyntheticManifestSegments} {
		b.Run(strconv.Itoa(entries), func(b *testing.B) {
			dir := b.TempDir()
			writeManifestRange(b, dir, 0, entries-1, ".ts")
			for n := range entries {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("seg_%05d.ts", n)), []byte("x"), 0o644); err != nil {
					b.Fatal(err)
				}
			}
			session := &TranscodeSession{outputDir: dir, running: true, opts: TranscodeOpts{TargetCodecVideo: "h264", SegmentDuration: 2}}
			b.ReportAllocs()
			for b.Loop() {
				if progress := session.SegmentProgress(time.Now()); progress.ProducedHead != entries-1 {
					b.Fatalf("ProducedHead = %d, want %d", progress.ProducedHead, entries-1)
				}
			}
		})
	}
}

func TestCleanStaleOutputForRestart_CopyToToneMapEncodeRemovesStaleOutput(t *testing.T) {
	tempDir := t.TempDir()

	files := map[string]bool{
		"something.txt": true,
		"init.mp4":      true,  // codec config is source-derived — survives
		"stream.m3u8":   false, // describes the copy stream — removed
		"seg_00005.m4s": true,  // before the restart point — survives
		"seg_00006.m4s": true,  // before the restart point — survives
		"seg_00007.m4s": false, // copy bitstream at/after restart — removed
		"seg_00120.m4s": false, // copy bitstream far ahead — removed
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(tempDir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	previous := TranscodeOpts{TargetCodecVideo: "copy", SegmentDuration: 2}
	next := TranscodeOpts{
		TargetCodecVideo: "h264",
		SegmentDuration:  2,
		HWAccel:          "qsv",
		ToneMapMode:      tonemap.ModeHardware,
		ToneMapFilter:    "tonemap_opencl",
	}

	session := &TranscodeSession{outputDir: tempDir, opts: previous, runningRecipe: emittedRecipeOf(previous)}

	if !session.cleanStaleOutputForRestart(emittedRecipeOf(next), 7) {
		t.Fatal("cleanStaleOutputForRestart = false, want true for a copy -> tone-map restart")
	}

	for name, shouldExist := range files {
		_, err := os.Stat(filepath.Join(tempDir, name))
		if exists := err == nil; exists != shouldExist {
			if shouldExist {
				t.Errorf("expected %s to survive cleanup, but it was removed", name)
			} else {
				t.Errorf("expected %s to be removed, but it still exists", name)
			}
		}
	}
}
