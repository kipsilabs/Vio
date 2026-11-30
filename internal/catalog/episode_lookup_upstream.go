package catalog

import (
	"context"

	"github.com/Silo-Server/silo-server/internal/models"
)

// This file ports episode lookups that adopted upstream packages
// (internal/metadata, internal/watchstate, internal/jellycompat) call. The fork
// keeps its own catalog generation, which predates upstream's episode-order
// work, so the functions live here instead of being half-adopted from
// upstream's episode_repo.go. They must stay behaviour-compatible with
// upstream, which defines them in internal/catalog/episode_repo.go:
//
//   - RefreshSeriesAirDates (upstream line 147)
//   - GetBySeriesAndFileNumber (upstream line 789)
//   - GetBySeriesAndProviderNumber (upstream line 810)
//
// They select the fork's episodeColumns, which predates upstream's
// provider_season_number/provider_episode_number SELECT entries. Callers of
// these lookups here read the returned row's identity and shown numbers, not
// its provider numbers.

// RefreshSeriesAirDates is refreshSeriesAirDates for writers outside this
// package, such as an episode order change that deletes duplicate rows.
func RefreshSeriesAirDates(ctx context.Context, tx itemExecer, seriesIDs []string) error {
	return refreshSeriesAirDates(ctx, tx, seriesIDs)
}

// GetBySeriesAndFileNumber returns the episode a file named season, episode
// belongs to: the row whose file numbers are those (episodes in another order
// than the files record them), else the row with those numbers and no file
// numbers of its own. As in EpisodeNamedByFileSQL, an unlisted row other than
// a scanner placeholder names no file.
func (r *EpisodeRepository) GetBySeriesAndFileNumber(ctx context.Context, seriesID string, season, episode int) (*models.Episode, error) {
	// Two exact probes, each on its own index, in one round trip, instead
	// of one OR that would read every episode of the series per file.
	return scanEpisode(r.pool.QueryRow(ctx, `SELECT `+episodeColumns+` FROM (
		(SELECT 0 AS probe, `+episodeColumns+` FROM episodes
		 WHERE series_id = $1 AND file_season_number = $2 AND file_episode_number = $3
		   AND (NOT unlisted OR metadata_source = 'scanner_fallback')
		 LIMIT 1)
		UNION ALL
		(SELECT 1 AS probe, `+episodeColumns+` FROM episodes
		 WHERE series_id = $1 AND season_number = $2 AND episode_number = $3
		   AND file_season_number IS NULL
		   AND (NOT unlisted OR metadata_source = 'scanner_fallback'))
	) e ORDER BY probe LIMIT 1`, seriesID, season, episode))
}

// GetBySeriesAndProviderNumber returns the listed episode a provider numbers
// season, episode in its default order (models.Episode.ProviderNumbers): the
// row whose provider numbers are those (a series shown in another order),
// else the row with those numbers and no provider numbers of its own. Watch
// services address episodes by those numbers.
func (r *EpisodeRepository) GetBySeriesAndProviderNumber(ctx context.Context, seriesID string, season, episode int) (*models.Episode, error) {
	// Two exact probes, as GetBySeriesAndFileNumber.
	return scanEpisode(r.pool.QueryRow(ctx, `SELECT `+episodeColumns+` FROM (
		(SELECT 0 AS probe, `+episodeColumns+` FROM episodes
		 WHERE series_id = $1 AND provider_season_number = $2 AND provider_episode_number = $3 AND NOT unlisted
		 LIMIT 1)
		UNION ALL
		(SELECT 1 AS probe, `+episodeColumns+` FROM episodes
		 WHERE series_id = $1 AND season_number = $2 AND episode_number = $3
		   AND provider_season_number IS NULL AND NOT unlisted)
	) e ORDER BY probe LIMIT 1`, seriesID, season, episode))
}
