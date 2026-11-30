package catalog

import (
	"fmt"
	"strings"
)

// This file ports the catalog SQL fragments that adopted upstream packages
// (internal/issues, internal/historyimport, internal/trickplay) build their
// queries from. The fork keeps its own catalog generation, which predates the
// upstream episode-order work, so the fragments live here instead of being
// half-adopted from upstream's catalog files. Each one describes schema this
// tree already has: the columns come from the migrations, not from Go types.
//
// They must stay byte-compatible with upstream's definitions, because callers
// substitute their own row aliases into them.

// EpisodeNumberingSQL is the provider whose season order the episodes row e
// follows, for a file in the media folder folder: the first metadata provider
// in the folder's episode chain whose episode ID e carries, or empty. Episode
// rows merge metadata providers' episodes by number, in the order of that
// chain, so it is the provider whose numbering the row follows. The legacy
// flat chain applies when the folder has no per-level chain, as
// metadata.ChainRepository.GetChain does.
func EpisodeNumberingSQL(folder string) string {
	return `COALESCE((
	    SELECT c.capability_id
	    FROM library_provider_chains c
	    JOIN plugin_installations pi ON pi.id = c.plugin_installation_id
	    WHERE c.media_folder_id = ` + folder + `
	      AND c.capability_type = 'metadata_provider.v1'
	      AND c.enabled AND pi.enabled
	      AND c.content_level = CASE WHEN EXISTS (
	              SELECT 1 FROM library_provider_chains l
	              WHERE l.media_folder_id = c.media_folder_id AND l.content_level = 'episode'
	          ) THEN 'episode' ELSE '' END
	      AND ((c.capability_id = 'tvdb' AND BTRIM(e.tvdb_id) <> '')
	        OR (c.capability_id = 'tmdb' AND BTRIM(e.tmdb_id) <> ''))
	    ORDER BY c.priority
	    LIMIT 1
	), '')`
}

// EpisodeProviderNumberSQL is the SQL predicate that listed episode row e is
// the one its provider numbers season s, episode ep in its default order, the
// numbers watch services, history imports and restore sets address episodes
// by: the row whose provider numbers are those (a series shown in another
// order), else the row shown at those numbers with no provider numbers of its
// own, unless a listed row of the series has them as its provider numbers.
func EpisodeProviderNumberSQL(e, s, ep string) string {
	return strings.NewReplacer("{e}", e, "{s}", s, "{ep}", ep).Replace(`(
		NOT {e}.unlisted
		AND (
			({e}.provider_season_number = {s} AND {e}.provider_episode_number = {ep})
			OR ({e}.provider_season_number IS NULL
				AND {e}.season_number = {s} AND {e}.episode_number = {ep}
				AND NOT EXISTS (
					SELECT 1 FROM episodes numbered
					WHERE numbered.series_id = {e}.series_id
					  AND numbered.provider_season_number = {s}
					  AND numbered.provider_episode_number = {ep}
					  AND NOT numbered.unlisted
				))
		))`)
}

// EpisodeFileSeasonSQL and EpisodeFileEpisodeSQL are episode alias e's
// numbers in the order the series' files are named in: its file numbers when
// it records them (-1 when that order lacks it), else its own. A file's range
// (S01E01-E02) is in that order, so spans compare these.
//
// Ported from upstream internal/catalog/multi_episode_files.go for adopted
// callers (internal/trickplay); the fork's own span queries keep their own
// numbering.
func EpisodeFileSeasonSQL(e string) string {
	return "COALESCE(" + e + ".file_season_number, " + e + ".season_number)"
}

// EpisodeFileEpisodeSQL is EpisodeFileSeasonSQL's episode number.
func EpisodeFileEpisodeSQL(e string) string {
	return "COALESCE(" + e + ".file_episode_number, " + e + ".episode_number)"
}

// spannedEpisodeJoinFileNumbers joins episodes "covered" to the present
// multi-episode files "mf" spanning it, linked to an earlier episode "first"
// of its season, all in the numbers the files are named with: a series shown
// in another order keeps a file on the episodes its name spans. -1 file
// numbers fall outside every range. A parked (unlisted) episode that kept file
// numbers a listed episode now holds is not covered, the same rule a direct
// link follows (EpisodeNamedByFileSQL), so it gets no membership, playback or
// completion from the listed episode's file.
//
// Ported from upstream internal/catalog/multi_episode_files.go
// (spannedEpisodeJoin). It is separate from the fork's spannedEpisodeJoinSQL,
// which keeps the fork's own numbering for its own queries.
func spannedEpisodeJoinFileNumbers(fileCondition string) string {
	return fmt.Sprintf(`
	JOIN episodes first ON first.series_id = covered.series_id
	     AND %[2]s = %[3]s
	     AND %[4]s BETWEEN %[5]s - %[1]d AND %[5]s - 1
	JOIN media_files mf ON mf.episode_id = first.content_id
	     %[6]s
	     AND mf.multi_episode_end > mf.multi_episode_start
	     AND %[5]s BETWEEN mf.multi_episode_start AND mf.multi_episode_end
	     AND (NOT covered.unlisted OR covered.metadata_source = 'scanner_fallback'
	          OR NOT EXISTS (
	              SELECT 1 FROM episodes listed
	              WHERE listed.series_id = covered.series_id
	                AND listed.content_id <> covered.content_id
	                AND NOT listed.unlisted
	                AND %[7]s = %[3]s
	                AND %[8]s = %[5]s))`, MaxEpisodeSpan,
		EpisodeFileSeasonSQL("first"), EpisodeFileSeasonSQL("covered"),
		EpisodeFileEpisodeSQL("first"), EpisodeFileEpisodeSQL("covered"), fileCondition,
		EpisodeFileSeasonSQL("listed"), EpisodeFileEpisodeSQL("listed"))
}

// SpanningFilesSQL selects the ids of the multi-episode files linked to an
// earlier episode that span the episode whose content ID is episodeExpr, by
// the same numbers as every other span reader, present or missing: trickplay
// admin lists a missing file so it can say why it has no previews.
func SpanningFilesSQL(episodeExpr string) string {
	return `SELECT mf.id
		FROM episodes covered` + spannedEpisodeJoinFileNumbers("") + `
		WHERE covered.content_id = ` + episodeExpr
}

// EpisodeNamedByFileSQL is the SQL predicate that episode row e of the series
// seriesExpr is the episode file row mf's numbers name. A file's numbers are
// in the order the series' files are named in, which an episode records in
// file_season_number/file_episode_number when it is not its own numbering
// (-1 when that order lacks the episode, which no file name carries). An
// episode without file numbers of its own is named by its shown numbers,
// unless another listed episode of the series carries those numbers as its
// file numbers. A scanner placeholder is the exception, since its file is what
// it stands in for.
func EpisodeNamedByFileSQL(e, mf, seriesExpr string) string {
	return strings.NewReplacer("{e}", e, "{mf}", mf, "{series}", seriesExpr).Replace(`
		{mf}.season_number = COALESCE({e}.file_season_number, {e}.season_number)
		AND {mf}.episode_number = COALESCE({e}.file_episode_number, {e}.episode_number)
		AND (NOT {e}.unlisted OR {e}.metadata_source = 'scanner_fallback')
		AND NOT EXISTS (
			SELECT 1 FROM episodes named
			WHERE named.series_id = {series} AND named.content_id <> {e}.content_id
			  AND {e}.file_season_number IS NULL
			  AND named.file_season_number = {mf}.season_number
			  AND named.file_episode_number = {mf}.episode_number
			  AND NOT named.unlisted
		)`)
}
