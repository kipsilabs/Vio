package playback

import (
	"testing"

	"github.com/Silo-Server/silo-server/internal/models"
)

// A catalog row that advertises subrip is served by a release that carries the
// requested language as ASS. Both are text and both extract through the WebVTT
// muxer for a .vtt URL, so the cross-class fallback must find the German ASS
// track among a live layout with no webvtt-class entry at all instead of
// leaving the viewer on a retry loop.
func TestMatchEmbeddedSubtitleTextTrackFindsTheLanguageUnderAnotherTextClass(t *testing.T) {
	plan := models.SubtitleTrack{Codec: "subrip", Language: "de"}
	live := []models.SubtitleTrack{
		{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "en"},
		{Index: 1, Codec: "ass", Language: "en"},
		{Index: 2, Codec: "ass", Language: "fr"},
		{Index: 3, Codec: "ass", Language: "de"},
		{Index: 4, Codec: "ssa", Language: "es"},
		{Index: 5, Codec: "hdmv_pgs_subtitle", Language: "fr"},
		{Index: 6, Codec: "ssa", Language: "it"},
		{Index: 7, Codec: "hdmv_pgs_subtitle", Language: "de"},
		{Index: 8, Codec: "ass", Language: "ja"},
		{Index: 9, Codec: "ssa", Language: "pt"},
		{Index: 10, Codec: "hdmv_pgs_subtitle", Language: "es"},
	}
	for _, track := range live {
		if subtitleLayoutClass(track.Codec) == "webvtt" {
			t.Fatalf("fixture is not the defect: %q is a webvtt-class track", track.Codec)
		}
	}

	ordinal, matched, ok := MatchEmbeddedSubtitleTextTrack(plan, live)
	if !ok {
		t.Fatal("no cross-class text match for the German ASS track")
	}
	if ordinal != 3 || matched.Codec != "ass" || matched.Language != "de" {
		t.Fatalf("match = ordinal %d codec %q language %q, want ordinal 3 ASS/de", ordinal, matched.Codec, matched.Language)
	}
}

// Bitmap codecs carry no text. A live layout that only exposes the language as
// PGS/DVD/VOB cannot satisfy a text conversion, so the fallback stays a miss and
// the caller keeps its retryable answer.
func TestMatchEmbeddedSubtitleTextTrackMissesBitmapOnlyLayouts(t *testing.T) {
	plan := models.SubtitleTrack{Codec: "subrip", Language: "de"}
	live := []models.SubtitleTrack{
		{Index: 0, Codec: "hdmv_pgs_subtitle", Language: "de"},
		{Index: 1, Codec: "dvd_subtitle", Language: "de"},
		{Index: 2, Codec: "dvb_subtitle", Language: "de"},
	}
	if _, _, ok := MatchEmbeddedSubtitleTextTrack(plan, live); ok {
		t.Fatal("a bitmap-only live layout matched a text conversion")
	}
}

// An unnamed or `und`-tagged live track is unknown, not the requested language.
// The fallback must not guess that it is the German track.
func TestMatchEmbeddedSubtitleTextTrackMissesUndeterminedLanguage(t *testing.T) {
	plan := models.SubtitleTrack{Codec: "subrip", Language: "de"}
	for _, live := range [][]models.SubtitleTrack{
		{{Index: 0, Codec: "ass", Language: "und"}},
		{{Index: 0, Codec: "ass"}},
		{{Index: 0, Codec: "ass", Language: "und"}, {Index: 1, Codec: "ssa", Language: "und"}},
	} {
		if _, _, ok := MatchEmbeddedSubtitleTextTrack(plan, live); ok {
			t.Fatalf("undetermined live language matched the German request: %#v", live)
		}
	}
}

// Two tracks that agree on language, forced, and hearing-impaired cannot be told
// apart. Serving either would be a guess, so the fallback fails closed.
func TestMatchEmbeddedSubtitleTextTrackMissesAmbiguousLanguageTies(t *testing.T) {
	plan := models.SubtitleTrack{Codec: "subrip", Language: "de"}
	live := []models.SubtitleTrack{
		{Index: 0, Codec: "ass", Language: "de"},
		{Index: 1, Codec: "ssa", Language: "de"},
	}
	if _, _, ok := MatchEmbeddedSubtitleTextTrack(plan, live); ok {
		t.Fatal("two equally ranked German text tracks matched")
	}
}

// The same single-candidate discipline as the same-class matcher: forced then
// hearing-impaired narrow a set that language alone leaves ambiguous.
func TestMatchEmbeddedSubtitleTextTrackNarrowsByForcedThenHearingImpaired(t *testing.T) {
	live := []models.SubtitleTrack{
		{Index: 0, Codec: "ass", Language: "de", Forced: true},
		{Index: 1, Codec: "ssa", Language: "de"},
	}
	ordinal, matched, ok := MatchEmbeddedSubtitleTextTrack(
		models.SubtitleTrack{Codec: "subrip", Language: "de", Forced: true}, live)
	if !ok || ordinal != 0 || matched.Codec != "ass" {
		t.Fatalf("forced match = ordinal %d codec %q ok %v, want ordinal 0 ASS", ordinal, matched.Codec, ok)
	}

	ordinal, matched, ok = MatchEmbeddedSubtitleTextTrack(
		models.SubtitleTrack{Codec: "subrip", Language: "de"}, live)
	if !ok || ordinal != 1 || matched.Codec != "ssa" {
		t.Fatalf("non-forced match = ordinal %d codec %q ok %v, want ordinal 1 SSA", ordinal, matched.Codec, ok)
	}

	hiLive := []models.SubtitleTrack{
		{Index: 0, Codec: "ass", Language: "de"},
		{Index: 1, Codec: "ssa", Language: "de", HearingImpaired: true},
	}
	ordinal, matched, ok = MatchEmbeddedSubtitleTextTrack(
		models.SubtitleTrack{Codec: "subrip", Language: "de", HearingImpaired: true}, hiLive)
	if !ok || ordinal != 1 || !matched.HearingImpaired {
		t.Fatalf("heard-impaired match = ordinal %d ok %v, want the HI track at ordinal 1", ordinal, ok)
	}
}

// The fallback is for text requests only. A bitmap plan asks for a different
// representation and must not be remapped onto a text track.
func TestMatchEmbeddedSubtitleTextTrackIgnoresBitmapPlans(t *testing.T) {
	live := []models.SubtitleTrack{{Index: 0, Codec: "ass", Language: "de"}}
	for _, plan := range []models.SubtitleTrack{
		{Codec: "hdmv_pgs_subtitle", Language: "de"},
		{Codec: "dvd_subtitle", Language: "de"},
	} {
		if _, _, ok := MatchEmbeddedSubtitleTextTrack(plan, live); ok {
			t.Fatalf("bitmap plan %q matched a text track", plan.Codec)
		}
	}
}

// A plan with no usable language cannot pin a live text track; with only one
// text survivor the fallback may still carry it, but a second survivor is
// ambiguous and fails closed.
func TestMatchEmbeddedSubtitleTextTrackWithoutALanguageNeedsASoleSurvivor(t *testing.T) {
	plan := models.SubtitleTrack{Codec: "subrip"}
	single := []models.SubtitleTrack{{Index: 0, Codec: "ass", Language: "de"}}
	if ordinal, _, ok := MatchEmbeddedSubtitleTextTrack(plan, single); !ok || ordinal != 0 {
		t.Fatalf("sole text survivor = ordinal %d ok %v, want ordinal 0", ordinal, ok)
	}
	ambiguous := []models.SubtitleTrack{
		{Index: 0, Codec: "ass", Language: "de"},
		{Index: 1, Codec: "ssa", Language: "fr"},
	}
	if _, _, ok := MatchEmbeddedSubtitleTextTrack(plan, ambiguous); ok {
		t.Fatal("two text tracks matched an unlanguage request")
	}
}
