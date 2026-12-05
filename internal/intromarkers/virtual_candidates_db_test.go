package intromarkers

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// Local marker analysis reads file_path directly, so provider-backed rows
// (virtual:// paths or container "virtual") must never be listed as candidates
// or reported as locally analyzable.
func TestVirtualFilesAreNotMarkerCandidatesPostgres(t *testing.T) {
	pool := movieTestPool(t)
	ctx := t.Context()
	repo := NewRepository(pool)
	prefix := fmt.Sprintf("virtual-markers-%d-", time.Now().UnixNano())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var folderIDs []int
	t.Cleanup(func() {
		cleanup := context.Background()
		for _, folderID := range folderIDs {
			if _, err := pool.Exec(cleanup, `DELETE FROM media_files WHERE media_folder_id = $1`, folderID); err != nil {
				t.Errorf("clean virtual marker fixture: %v", err)
			}
			if _, err := pool.Exec(cleanup, `DELETE FROM media_folders WHERE id = $1`, folderID); err != nil {
				t.Errorf("clean virtual marker fixture: %v", err)
			}
		}
		if _, err := pool.Exec(cleanup, `DELETE FROM media_items WHERE content_id LIKE $1`, prefix+"%"); err != nil {
			t.Errorf("clean virtual marker fixture: %v", err)
		}
	})
	folder := func(kind string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `
			INSERT INTO media_folders (type, name, enabled, intro_detection_enabled)
			VALUES ($1, $2, true, true) RETURNING id`, kind, prefix+kind).Scan(&id); err != nil {
			t.Fatal(err)
		}
		folderIDs = append(folderIDs, id)
		return id
	}
	insertFile := func(folderID int, path string, contentID any, episodeID any, duration int) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `
			INSERT INTO media_files (media_folder_id, file_path, content_id, episode_id, file_size, duration)
			VALUES ($1, $2, $3, $4, 1000000, $5)
			RETURNING id`, folderID, path, contentID, episodeID, duration).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// An episode with one local file and one virtual file: only the local one
	// may be a candidate.
	seriesFolder := folder("series")
	seriesID := prefix + "series"
	exec(`INSERT INTO media_items (content_id, type, title) VALUES ($1, 'series', 'Virtual markers')`, seriesID)
	seasonID := prefix + "s1"
	exec(`INSERT INTO seasons (content_id, series_id, season_number) VALUES ($1, $2, 1)`, seasonID, seriesID)
	episodeID := prefix + "s1e1"
	exec(`INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number)
		VALUES ($1, $2, $3, 1, 1)`, episodeID, seriesID, seasonID)
	localEpisode := insertFile(seriesFolder, "/"+prefix+"episode-local.mkv", nil, episodeID, 1500)
	virtualEpisode := insertFile(seriesFolder, "virtual://provider/episode", nil, episodeID, 1500)

	candidates, err := repo.ListCandidatesForEpisode(ctx, episodeID)
	if err != nil {
		t.Fatal(err)
	}
	ids := candidateIDs(candidates)
	if !slices.Contains(ids, localEpisode) {
		t.Fatalf("local episode file %d is not a candidate", localEpisode)
	}
	if slices.Contains(ids, virtualEpisode) {
		t.Fatalf("virtual episode file %d is a candidate", virtualEpisode)
	}

	// An all-virtual episode is not reported as locally analyzable.
	virtualEpisodeID := prefix + "s1e2"
	exec(`INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number)
		VALUES ($1, $2, $3, 1, 2)`, virtualEpisodeID, seriesID, seasonID)
	insertFile(seriesFolder, "virtual://provider/episode-only", nil, virtualEpisodeID, 1500)
	eligibility, err := repo.MarkerItemEligibility(ctx, virtualEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if !eligibility.HasMediaFiles || eligibility.IntroDetectionEnabled {
		t.Fatalf("all-virtual episode eligibility = %+v, want files but no local analysis", *eligibility)
	}

	// A movie with one local file and one virtual file: only the local one
	// may be a candidate.
	movieFolder := folder("movies")
	movieID := prefix + "movie"
	exec(`INSERT INTO media_items (content_id, type, title) VALUES ($1, 'movie', 'Virtual markers')`, movieID)
	localMovie := insertFile(movieFolder, "/"+prefix+"movie-local.mkv", movieID, nil, 7200)
	virtualMovie := insertFile(movieFolder, "virtual://provider/movie", movieID, nil, 7200)
	var virtualContainer int
	if err := pool.QueryRow(ctx, `
		INSERT INTO media_files (media_folder_id, file_path, content_id, container, file_size, duration)
		VALUES ($1, $2, $3, 'virtual', 1000000, 7200)
		RETURNING id`, movieFolder, "/"+prefix+"movie-virtual-container.mkv", movieID).Scan(&virtualContainer); err != nil {
		t.Fatal(err)
	}

	movieIDs := candidateIDs(mustMovieCandidatesForItem(t, repo, movieID))
	if !slices.Contains(movieIDs, localMovie) {
		t.Fatalf("local movie file %d is not a candidate", localMovie)
	}
	for _, id := range []int{virtualMovie, virtualContainer} {
		if slices.Contains(movieIDs, id) {
			t.Fatalf("virtual movie file %d is a candidate", id)
		}
	}

	// The nightly listing must not include them either.
	listed, _, err := repo.ListMovieCandidates(ctx, "node-a", nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	listedIDs := candidateIDs(listed)
	if !slices.Contains(listedIDs, localMovie) {
		t.Fatalf("local movie file %d is not in the nightly listing", localMovie)
	}
	for _, id := range []int{virtualMovie, virtualContainer} {
		if slices.Contains(listedIDs, id) {
			t.Fatalf("virtual movie file %d is in the nightly listing", id)
		}
	}

	// An all-virtual movie is not reported as locally analyzable.
	virtualMovieID := prefix + "virtual-movie"
	exec(`INSERT INTO media_items (content_id, type, title) VALUES ($1, 'movie', 'Virtual only')`, virtualMovieID)
	insertFile(movieFolder, "virtual://provider/movie-only", virtualMovieID, nil, 7200)
	eligibility, err = repo.MarkerItemEligibility(ctx, virtualMovieID)
	if err != nil {
		t.Fatal(err)
	}
	if !eligibility.HasMediaFiles || eligibility.IntroDetectionEnabled {
		t.Fatalf("all-virtual movie eligibility = %+v, want files but no local analysis", *eligibility)
	}
}

func mustMovieCandidatesForItem(t *testing.T, repo *Repository, contentID string) []Candidate {
	t.Helper()
	candidates, err := repo.ListMovieCandidatesForItem(t.Context(), contentID)
	if err != nil {
		t.Fatal(err)
	}
	return candidates
}
