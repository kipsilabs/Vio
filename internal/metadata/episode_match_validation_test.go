//nolint:goconst // Repeated provider IDs and episode titles make these fixtures readable.
package metadata

import (
	"context"
	"errors"
	"maps"
	"testing"
)

type validateSeriesMatchByEpisodesDecisionsCase struct {
	name       string
	episodes   map[string][]EpisodeResult
	errors     map[string]error
	hints      *MatchHints
	candidates []MatchCandidate
	wantWinner bool
	wantTMDB   string
	wantReason string
	checkErrs  bool
	wantErrs   int
	wantCalls  int // 0: not checked
}

var validateSeriesMatchByEpisodesDecisionsCases = func() []validateSeriesMatchByEpisodesDecisionsCase {
	ep := func(season, episode int, title string) EpisodeResult {
		return EpisodeResult{SeasonNumber: season, EpisodeNumber: episode, Title: title}
	}
	hints := func(title string, year int, paths ...string) *MatchHints {
		return &MatchHints{Title: title, Year: year, Type: "series", AllGroupFilePaths: paths}
	}
	tmdbCand := func(title string, year int, id string) MatchCandidate {
		return matchCand(title, year, "series", map[string]string{"tmdb": id}, "tmdb")
	}
	crimsPaths := []string{"/tv/Crims/Crims - S01E01 - Day One.mkv", "/tv/Crims/Crims - S01E02 - Day Thirty-Six.mkv"}
	crimsEpisodes := map[string][]EpisodeResult{"correct": {ep(1, 1, "Day One"), ep(1, 2, "Day Thirty-Six")}}
	crimsCandidates := []MatchCandidate{tmdbCand("Crims", 0, "rival"), tmdbCand("Crims", 0, "correct")}
	weakPaths := []string{"/tv/Shared/Shared - S01E01.mkv", "/tv/Shared/Shared - S01E02.mkv", "/tv/Shared/Shared - S01E03.mkv"}
	weakEpisodes := map[string][]EpisodeResult{"show": {ep(1, 1, "Episode 1"), ep(1, 2, "Episode 2"), ep(1, 3, "Episode 3")}}
	distinctivePaths := []string{"/tv/Shared/Shared - S02E01.mkv", "/tv/Shared/Shared - S02E04.mkv", "/tv/Shared/Shared - S02E08.mkv"}
	distinctiveEpisodes := []EpisodeResult{ep(2, 1, "Episode 1"), ep(2, 4, "Episode 4"), ep(2, 8, "Episode 8")}
	wrongPair := []EpisodeResult{ep(1, 1, "Wrong One"), ep(1, 2, "Wrong Two")}
	const coordinates3of3 = "episode_coordinate_corroboration:3_of_3"

	return []validateSeriesMatchByEpisodesDecisionsCase{
		{
			name: "leaves Memories unmatched",
			episodes: map[string][]EpisodeResult{
				"2018": {ep(1, 1, "A New Beginning"), ep(1, 2, "Home")},
				"1998": {ep(1, 1, "Old Friends"), ep(1, 2, "Reunion")},
			},
			hints: hints("Memories", 0,
				"/anime/Memories/Season 1/Memories - S01E01 - Magnetic Rose[Bluray-1080p].mkv",
				"/anime/Memories/Season 1/Memories - S01E02 - Stink Bomb[Bluray-1080p].mkv"),
			candidates: []MatchCandidate{tmdbCand("Memories", 2018, "2018"), tmdbCand("Memories", 1998, "1998")},
		},
		{
			name: "searches past former top three",
			episodes: map[string][]EpisodeResult{
				"1": wrongPair, "2": wrongPair, "3": wrongPair,
				"4": {ep(1, 1, "Right One"), ep(1, 2, "Right Two")},
			},
			hints: hints("Shared", 0,
				"/tv/Shared/Season 1/Shared - S01E01 - Right One[WEBDL-1080p].mkv",
				"/tv/Shared/Season 1/Shared - S01E02 - Right Two[WEBDL-1080p].mkv"),
			candidates: []MatchCandidate{tmdbCand("Shared", 2000, "1"), tmdbCand("Shared", 2000, "2"), tmdbCand("Shared", 2000, "3"), tmdbCand("Shared", 2000, "4")},
			wantWinner: true, wantTMDB: "4", wantCalls: 4,
		},
		{
			name:     "validates cross-provider exact-year alias",
			episodes: map[string][]EpisodeResult{"show": {ep(1, 1, "The Beginning"), ep(1, 2, "The Journey")}},
			hints: hints("Bunny Drop", 2011,
				"/tv/Bunny Drop/Bunny Drop - S01E01 - The Beginning.mkv",
				"/tv/Bunny Drop/Bunny Drop - S01E02 - The Journey.mkv"),
			candidates: []MatchCandidate{matchCand("Usagi Drop", 2011, "series", map[string]string{"tmdb": "show", "tvdb": "123"}, "tmdb", "tvdb")},
			wantWinner: true, wantTMDB: "show", checkErrs: true,
		},
		{
			name:       "accepts distinctive sole episode",
			episodes:   map[string][]EpisodeResult{"232926": {ep(1, 1, "The Fiancé Who Killed Me")}},
			hints:      hints("7th Time Loop", 0, "/tv/7th Time Loop/Season 1/7th Time Loop - S01E01 - The Fiance Who Killed Me[WEBDL-1080p].mkv"),
			candidates: []MatchCandidate{tmdbCand("7th Time Loop", 2024, "232926")},
			wantWinner: true,
		},
		{
			// A 404 for the rival's season is evaluated evidence, not an error.
			name:       "treats missing rival season as zero evidence",
			episodes:   crimsEpisodes,
			errors:     map[string]error{"rival": errors.New("tmdb: HTTP 404: season not found")},
			hints:      hints("Crims", 0, crimsPaths...),
			candidates: crimsCandidates,
			wantWinner: true, wantTMDB: "correct", checkErrs: true,
		},
		{
			name:       "operational rival error blocks promotion",
			episodes:   crimsEpisodes,
			errors:     map[string]error{"rival": errors.New("tmdb: HTTP 503: unavailable")},
			hints:      hints("Crims", 0, crimsPaths...),
			candidates: crimsCandidates,
			checkErrs:  true, wantErrs: 1,
		},
		{
			name:       "accepts multi-source coordinate corroboration",
			episodes:   weakEpisodes,
			hints:      hints("Shared", 0, weakPaths...),
			candidates: []MatchCandidate{matchCand("Shared", 0, "series", map[string]string{"tmdb": "show", "tvdb": "other"}, "tmdb", "tvdb")},
			wantWinner: true, wantReason: coordinates3of3, checkErrs: true,
		},
		{
			// Weak S01E01-E03 coordinates from one source stay unmatched.
			name:       "rejects weak single-source coordinates",
			episodes:   weakEpisodes,
			hints:      hints("Shared", 0, weakPaths...),
			candidates: []MatchCandidate{tmdbCand("Shared", 0, "show")},
		},
		{
			name:       "accepts distinctive single-source coordinates",
			episodes:   map[string][]EpisodeResult{"show": distinctiveEpisodes},
			hints:      hints("Shared", 0, distinctivePaths...),
			candidates: []MatchCandidate{tmdbCand("Shared", 0, "show")},
			wantWinner: true, wantReason: coordinates3of3,
		},
		{
			// Coordinates alone must not choose between exact-title candidates.
			name:       "rejects coordinate-only choice between exact titles",
			episodes:   map[string][]EpisodeResult{"first": distinctiveEpisodes, "second": {ep(2, 1, "Episode 1")}},
			hints:      hints("Shared", 0, distinctivePaths...),
			candidates: []MatchCandidate{tmdbCand("Shared", 0, "first"), tmdbCand("Shared", 0, "second")},
		},
		{
			name: "accepts unique multi-season shape",
			episodes: map[string][]EpisodeResult{
				"original": {ep(1, 10, "Episode 10"), ep(2, 8, "Episode 8"), ep(4, 6, "Episode 6")},
				"remake":   {ep(1, 10, "Episode 10"), ep(2, 8, "Episode 8")},
			},
			hints: hints("Shared", 0,
				"/tv/Shared/Season 1/Shared - S01E10.mkv",
				"/tv/Shared/Season 2/Shared - S02E08.mkv",
				"/tv/Shared/Season 4/Shared - S04E06.mkv"),
			candidates: []MatchCandidate{tmdbCand("Shared", 0, "remake"), tmdbCand("Shared", 0, "original")},
			wantWinner: true, wantTMDB: "original", wantReason: coordinates3of3, checkErrs: true,
		},
		{
			// Two coordinates from one season are insufficient shape evidence.
			name:       "rejects two-coordinate single-season shape",
			episodes:   map[string][]EpisodeResult{"candidate": {ep(2, 1, "Episode 1"), ep(2, 8, "Episode 8")}},
			hints:      hints("Shared", 0, "/tv/Shared/Season 2/Shared - S02E01.mkv", "/tv/Shared/Season 2/Shared - S02E08.mkv"),
			candidates: []MatchCandidate{tmdbCand("Shared", 0, "candidate")},
			checkErrs:  true,
		},
	}
}()

// Coordinate-only promotion keeps the year guard the score-based pick applies:
// a folder named "The Office (2005)" holding S01E01 and S02E01 must not match
// the 2001 show of the same title because it has both episodes (#5373).
// Within the guard's two-year window, or without a folder year, the
// coordinates still decide.
func TestValidateSeriesMatchByEpisodesKeepsTheYearGuard(t *testing.T) {
	t.Parallel()

	provider := &numberingProvider{slug: "tvdb", episodes: map[int][]int{1: {1}, 2: {1}}}
	candidates := []MatchCandidate{matchCand("The Office", 2001, "series", map[string]string{"tvdb": "78107"}, "tvdb")}
	for _, tc := range []struct {
		folderYear int
		want       bool
	}{
		{folderYear: 2005, want: false},
		{folderYear: 2003, want: true},
		{folderYear: 0, want: true},
	} {
		hints := &MatchHints{Title: "The Office", Year: tc.folderYear, Type: "series", AllGroupFilePaths: []string{
			"/tv/The Office/Season 01/The Office - S01E01.mp4",
			"/tv/The Office/Season 02/The Office - S02E01.mp4",
		}}
		winner, errs := validateSeriesMatchByEpisodes(context.Background(), hints, candidates, []Provider{provider}, "en")
		if len(errs) != 0 {
			t.Fatalf("folder year %d: errors %v", tc.folderYear, errs)
		}
		if got := winner != nil; got != tc.want {
			t.Errorf("folder year %d: matched = %v, want %v", tc.folderYear, got, tc.want)
		}
	}
}

// A Sportarr league has no TMDB, TVDB or IMDb ID, so only its own episode list
// can confirm it (#7030). It must stay out when a result with one of those IDs
// fits too: here both have the sampled episodes, and a tie would match neither.
// Leagues number every event of a year from 1, so numbers alone can't confirm
// files whose titles mostly name other events.
func TestValidateSeriesMatchByEpisodesChecksProviderOnlyCandidates(t *testing.T) {
	t.Parallel()

	league := matchCand("AEW", 2019, "series", map[string]string{"sportarr": "lg-000195"}, "sportarr")
	show := matchCand("AEW", 2019, "series", map[string]string{"tvdb": "363456"}, "tvdb")
	titleOnlyNFO := matchCand("AEW", 2019, "series", nil, "nfo")
	sampled := map[int][]int{2025: {125}, 2026: {90}}
	sameEvents := map[int]string{2025: "Collision #125 Christmas Collision", 2026: "Dynamite #362 Rebel Heart"}
	otherEvents := map[int]string{2025: "Dynamite #311 September To Remember", 2026: "All In London"}
	for _, tc := range []struct {
		name           string
		year           int
		files          []string
		candidates     []MatchCandidate
		leagueEpisodes map[int][]int
		leagueTitles   map[int]string
		wantSource     string
	}{
		{name: "league has the episodes", candidates: []MatchCandidate{league}, leagueEpisodes: sampled, leagueTitles: sameEvents, wantSource: "sportarr"},
		{name: "league has no titles yet", candidates: []MatchCandidate{league}, leagueEpisodes: sampled, wantSource: "sportarr"},
		{name: "league lacks an episode", candidates: []MatchCandidate{league}, leagueEpisodes: map[int][]int{2025: {125}}},
		{name: "files numbered another way", candidates: []MatchCandidate{league}, leagueEpisodes: sampled, leagueTitles: otherEvents},
		{name: "one title fits by chance", files: []string{"AEW - S2024E001 - Dynamite.mkv", "AEW - S2025E125 - Dynamite.mkv", "AEW - S2026E090 - Dynamite.mkv"},
			candidates: []MatchCandidate{league}, leagueEpisodes: map[int][]int{2024: {1}, 2025: {125}, 2026: {90}},
			leagueTitles: map[int]string{2024: "Collision #29", 2025: "Collision #125", 2026: "Dynamite #362"}},
		{name: "files have dates for titles", files: []string{"AEW - S2025E125 - 2025-12-27.mkv", "AEW - S2026E090 - 2026-09-09.mkv"},
			candidates: []MatchCandidate{league}, leagueEpisodes: sampled, leagueTitles: sameEvents, wantSource: "sportarr"},
		{name: "title-only NFO beside it", year: 2019, candidates: []MatchCandidate{titleOnlyNFO, league}, leagueEpisodes: sampled, leagueTitles: sameEvents, wantSource: "sportarr"},
		{name: "TVDB result fits too", candidates: []MatchCandidate{league, show}, leagueEpisodes: sampled, leagueTitles: sameEvents, wantSource: "tvdb"},
	} {
		if tc.files == nil {
			tc.files = []string{"AEW - S2025E125 - Collision 125.mkv", "AEW - S2026E090 - Dynamite 362.mkv"}
		}
		hints := &MatchHints{Title: "AEW", Year: tc.year, Type: "series"}
		for _, file := range tc.files {
			hints.AllGroupFilePaths = append(hints.AllGroupFilePaths, "/sports/AEW/"+file)
		}
		providers := []Provider{
			titledSeasonProvider{&numberingProvider{slug: "sportarr", episodes: tc.leagueEpisodes}, tc.leagueTitles},
			&numberingProvider{slug: "tvdb", episodes: sampled},
		}
		winner, errs := validateSeriesMatchByEpisodes(context.Background(), hints, tc.candidates, providers, "en")
		if len(errs) != 0 {
			t.Fatalf("%s: errors %v", tc.name, errs)
		}
		got := ""
		if winner != nil {
			got = winner.Sources[0]
		}
		if got != tc.wantSource {
			t.Errorf("%s: matched %q, want %q", tc.name, got, tc.wantSource)
		}
	}
}

// titledSeasonProvider gives every episode of a season the same title.
type titledSeasonProvider struct {
	*numberingProvider
	titles map[int]string
}

func (p titledSeasonProvider) GetEpisodes(ctx context.Context, req EpisodesRequest) ([]EpisodeResult, error) {
	episodes, err := p.numberingProvider.GetEpisodes(ctx, req)
	for i := range episodes {
		episodes[i].Title = p.titles[req.SeasonNumber]
	}
	return episodes, err
}

// episodeSearchProvider adds canned answers, by searched title, to
// numberingProvider. Like a real plugin it has no metadata without its own ID.
type episodeSearchProvider struct {
	*numberingProvider
	results     map[string]SearchResult
	err         error
	episodesErr error
}

func (p episodeSearchProvider) Search(_ context.Context, query SearchQuery) ([]SearchResult, error) {
	if result, ok := p.results[query.Title]; ok {
		return []SearchResult{result}, p.err
	}
	return nil, p.err
}

func (p episodeSearchProvider) GetMetadata(ctx context.Context, req MetadataRequest) (*MetadataResult, error) {
	if req.ProviderIDs[p.slug] == "" {
		return &MetadataResult{}, nil
	}
	return p.numberingProvider.GetMetadata(ctx, req)
}

func (p episodeSearchProvider) GetEpisodes(ctx context.Context, req EpisodesRequest) ([]EpisodeResult, error) {
	if p.episodesErr != nil {
		return nil, p.episodesErr
	}
	return p.numberingProvider.GetEpisodes(ctx, req)
}

// An unchecked result must not hide another one's failed episode lookup, which
// is what keeps a match known only to another provider waiting.
func TestValidateSeriesMatchByEpisodesReportsEveryFailure(t *testing.T) {
	t.Parallel()

	hints := &MatchHints{Title: "AEW", Type: "series", AllGroupFilePaths: []string{"/sports/AEW/Season 2026/AEW - S2026E090.mkv"}}
	candidates := []MatchCandidate{
		matchCand("AEW", 2019, "series", map[string]string{"imdb": "tt8740790"}, "other"),
		matchCand("AEW", 2020, "series", map[string]string{"tvdb": "363456"}, "tvdb"),
	}
	provider := episodeSearchProvider{numberingProvider: &numberingProvider{slug: "tvdb"}, episodesErr: errors.New("tvdb: server error 503 after 3 retries")}
	winner, errs := validateSeriesMatchByEpisodes(context.Background(), hints, candidates, []Provider{provider}, "en")
	if winner != nil || len(errs) != 1 {
		t.Fatalf("winner = %+v, errors = %v, want no winner and the TVDB error", winner, errs)
	}
}

// A league known only to Sportarr is matched last: not when another parsed
// title finds a TVDB series, and not while a failed TVDB search may hide one. A
// 404 is an answer. A failed search or episode lookup must leave the root
// retrying rather than parked.
func TestInitialMatchPrefersOtherProvidersOverProviderOnlySeries(t *testing.T) {
	t.Parallel()

	const alternateTitle = "All Elite Wrestling"
	episodes := map[int][]int{2025: {210}, 2026: {90}}
	for _, tc := range []struct {
		name        string
		tvdb        map[string]SearchResult
		tvdbErr     error
		episodesErr error
		wantOutcome MatchOutcome
		wantIDs     map[string]string
	}{
		{name: "TVDB has nothing", tvdbErr: errors.New("tvdb: HTTP 404: not found"),
			wantOutcome: MatchOutcomeMatched, wantIDs: map[string]string{"sportarr": "lg-000195"}},
		{name: "TVDB fails", tvdbErr: errors.New("tvdb: server error 503 after 3 retries"),
			wantOutcome: MatchOutcomeProviderTransient},
		{name: "Sportarr's episodes fail", episodesErr: errors.New("sportarr: server error 503 after 3 retries"),
			wantOutcome: MatchOutcomeProviderTransient},
		{name: "TVDB knows the alternate title", tvdb: map[string]SearchResult{alternateTitle: {
			Name: alternateTitle, Provider: "tvdb", ProviderIDs: map[string]string{"tvdb": "363456"},
		}}, wantOutcome: MatchOutcomeMatched, wantIDs: map[string]string{"tvdb": "363456"}},
	} {
		h := newTestHarness()
		h.service.seasonRepo = newFakeSeasonRepo()
		h.service.episodeRepo = newFakeEpisodeRepo()
		savedIDs := newFakeProviderIDRepo()
		h.service.providerIDRepo = savedIDs
		sportarr := &numberingProvider{slug: "sportarr", title: "AEW", episodes: episodes}
		result, err := h.service.ProcessWithProviders(context.Background(), ProcessRequest{
			Hints: &MatchHints{
				Title: "AEW", Type: "series",
				AlternateIdentities: []MatchIdentityHint{{Title: alternateTitle, Source: "current_path"}},
				AllGroupFilePaths: []string{
					"/sports/AEW/Season 2025/AEW - S2025E210.mkv",
					"/sports/AEW/Season 2026/AEW - S2026E090.mkv",
				},
			},
			Language: "en",
			Mode:     ModeInitialMatch,
		}, []Provider{
			episodeSearchProvider{numberingProvider: &numberingProvider{slug: "tvdb", title: alternateTitle, episodes: episodes}, results: tc.tvdb, err: tc.tvdbErr},
			episodeSearchProvider{numberingProvider: sportarr, episodesErr: tc.episodesErr, results: map[string]SearchResult{"AEW": {
				Name: "AEW", Provider: "sportarr", ProviderIDs: map[string]string{"sportarr": "lg-000195"},
			}}},
		})
		if err != nil {
			t.Fatalf("%s: ProcessWithProviders: %v", tc.name, err)
		}
		if result == nil || result.Decision == nil || result.Decision.Outcome != tc.wantOutcome || result.Updated != (tc.wantIDs != nil) {
			t.Errorf("%s: result = %#v, want outcome %s", tc.name, result, tc.wantOutcome)
			continue
		}
		if got := savedIDs.lastReplace[result.ContentID]; !maps.Equal(got, tc.wantIDs) {
			t.Errorf("%s: saved IDs %v, want %v", tc.name, got, tc.wantIDs)
		}
	}
}
