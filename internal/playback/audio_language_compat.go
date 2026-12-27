package playback

import (
	"strings"

	"github.com/Silo-Server/silo-server/internal/lang"
	"github.com/Silo-Server/silo-server/internal/models"
)

// langMatch accepts compatible languages for previously saved track selections,
// rejecting explicitly conflicting scripts.
func langMatch(a, b string) bool {
	rank := langMatchRank(a, b)
	return rank >= 0 && rank < lang.RankScriptConflict
}

// trackLanguageRank returns the best language rank for a track against the
// preferred language, considering both the primary code and the MULTi
// language list. -1 when nothing matches.
func trackLanguageRank(track models.AudioTrack, preferred string) int {
	best := -1
	if rank := rankedLanguageMatch(track.Language, preferred); rank >= 0 {
		best = rank
		if best == 0 {
			return best
		}
	}
	for _, code := range track.Languages {
		if rank := rankedLanguageMatch(code, preferred); rank >= 0 && (best < 0 || rank < best) {
			best = rank
			if best == 0 {
				break
			}
		}
	}
	return best
}

// rankedLanguageMatch ranks one language token against the preference, or -1
// when there is no match. Tokens that only declare MULTI/DUAL/unknown
// membership are neutral.
func rankedLanguageMatch(candidate, preferred string) int {
	if unknownLanguageMembership(candidate) {
		return -1
	}
	return langMatchRank(candidate, preferred)
}

const (
	langLongMulti     = "multi"
	langLongMultiple  = "multiple"
	langLongDual      = "dual"
	langLongUnknown   = "unknown"
	langLongUndefined = "undefined"
)

// unknownLanguageMembership reports whether a language token declares only
// MULTI/DUAL/undetermined membership (or nothing at all) instead of a
// concrete language.
func unknownLanguageMembership(token string) bool {
	switch lang.Canonical(strings.TrimSpace(token)) {
	case "", langUndetermined, langMulti:
		return true
	}
	switch strings.ToLower(strings.TrimSpace(token)) {
	case langLongMulti, langLongMultiple, langLongDual, langLongUnknown, langLongUndefined:
		return true
	}
	return false
}

// TrackCarriesLanguage is the exported membership authority: it reports
// whether the track carries the preferred language via its primary code or
// its MULTi member list.
func TrackCarriesLanguage(track models.AudioTrack, preferred string) bool {
	return trackHasLanguage(track, preferred)
}

func langMatchRank(candidate, preferred string) int {
	return lang.MatchRank(candidate, preferred)
}
