package intromarkers

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// virtualFixture seeds the folders, items, and files of the virtual candidate
// tests and removes them when the test ends.
type virtualFixture struct {
	pool    *pgxpool.Pool
	prefix  string
	folders []int
}

func newVirtualFixture(t *testing.T) *virtualFixture {
	t.Helper()
	f := &virtualFixture{
		pool:   movieTestPool(t),
		prefix: fmt.Sprintf("virtual-markers-%d-", time.Now().UnixNano()),
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		for _, folderID := range f.folders {
			if _, err := f.pool.Exec(cleanup, `DELETE FROM media_files WHERE media_folder_id = $1`, folderID); err != nil {
				t.Errorf("clean virtual marker fixture: %v", err)
			}
			if _, err := f.pool.Exec(cleanup, `DELETE FROM media_folders WHERE id = $1`, folderID); err != nil {
				t.Errorf("clean virtual marker fixture: %v", err)
			}
		}
		if _, err := f.pool.Exec(cleanup, `DELETE FROM media_items WHERE content_id LIKE $1`, f.prefix+"%"); err != nil {
			t.Errorf("clean virtual marker fixture: %v", err)
		}
	})
	return f
}

func (f *virtualFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *virtualFixture) folder(t *testing.T, kind string) int {
	t.Helper()
	var id int
	if err := f.pool.QueryRow(t.Context(), `
		INSERT INTO media_folders (type, name, enabled, intro_detection_enabled)
		VALUES ($1, $2, true, true) RETURNING id`, kind, f.prefix+kind).Scan(&id); err != nil {
		t.Fatal(err)
	}
	f.folders = append(f.folders, id)
	return id
}

func (f *virtualFixture) insertFile(t *testing.T, folderID int, path string, contentID any, episodeID any, duration int) int {
	t.Helper()
	var id int
	if err := f.pool.QueryRow(t.Context(), `
		INSERT INTO media_files (media_folder_id, file_path, content_id, episode_id, file_size, duration)
		VALUES ($1, $2, $3, $4, 1000000, $5)
		RETURNING id`, folderID, path, contentID, episodeID, duration).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *virtualFixture) insertVirtualContainerFile(t *testing.T, folderID int, path string, contentID any) int {
	t.Helper()
	var id int
	if err := f.pool.QueryRow(t.Context(), `
		INSERT INTO media_files (media_folder_id, file_path, content_id, container, file_size, duration)
		VALUES ($1, $2, $3, 'virtual', 1000000, 7200)
		RETURNING id`, folderID, path, contentID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Local marker analysis reads file_path directly, so provider-backed episode
// rows (virtual:// paths) must never be listed as candidates or reported as
// locally analyzable.
func TestVirtualEpisodeFilesAreNotMarkerCandidatesPostgres(t *testing.T) {
	f := newVirtualFixture(t)
	repo := NewRepository(f.pool)
	ctx := t.Context()

	// An episode with one local file and one virtual file: only the local one
	// may be a candidate.
	seriesFolder := f.folder(t, "series")
	seriesID := f.prefix + "series"
	f.exec(t, `INSERT INTO media_items (content_id, type, title) VALUES ($1, 'series', 'Virtual markers')`, seriesID)
	seasonID := f.prefix + "s1"
	f.exec(t, `INSERT INTO seasons (content_id, series_id, season_number) VALUES ($1, $2, 1)`, seasonID, seriesID)
	episodeID := f.prefix + "s1e1"
	f.exec(t, `INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number)
		VALUES ($1, $2, $3, 1, 1)`, episodeID, seriesID, seasonID)
	localEpisode := f.insertFile(t, seriesFolder, "/"+f.prefix+"episode-local.mkv", nil, episodeID, 1500)
	virtualEpisode := f.insertFile(t, seriesFolder, "virtual://provider/episode", nil, episodeID, 1500)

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
	virtualEpisodeID := f.prefix + "s1e2"
	f.exec(t, `INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number)
		VALUES ($1, $2, $3, 1, 2)`, virtualEpisodeID, seriesID, seasonID)
	f.insertFile(t, seriesFolder, "virtual://provider/episode-only", nil, virtualEpisodeID, 1500)
	eligibility, err := repo.MarkerItemEligibility(ctx, virtualEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if !eligibility.HasMediaFiles || eligibility.IntroDetectionEnabled {
		t.Fatalf("all-virtual episode eligibility = %+v, want files but no local analysis", *eligibility)
	}
}

// Local marker analysis reads file_path directly, so provider-backed movie
// rows (virtual:// paths or container "virtual") must never be listed as
// candidates or reported as locally analyzable.
func TestVirtualMovieFilesAreNotMarkerCandidatesPostgres(t *testing.T) {
	f := newVirtualFixture(t)
	repo := NewRepository(f.pool)
	ctx := t.Context()

	// A movie with one local file and one virtual file: only the local one
	// may be a candidate.
	movieFolder := f.folder(t, "movies")
	movieID := f.prefix + "movie"
	f.exec(t, `INSERT INTO media_items (content_id, type, title) VALUES ($1, 'movie', 'Virtual markers')`, movieID)
	localMovie := f.insertFile(t, movieFolder, "/"+f.prefix+"movie-local.mkv", movieID, nil, 7200)
	virtualMovie := f.insertFile(t, movieFolder, "virtual://provider/movie", movieID, nil, 7200)
	virtualContainer := f.insertVirtualContainerFile(t, movieFolder, "/"+f.prefix+"movie-virtual-container.mkv", movieID)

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
	virtualMovieID := f.prefix + "virtual-movie"
	f.exec(t, `INSERT INTO media_items (content_id, type, title) VALUES ($1, 'movie', 'Virtual only')`, virtualMovieID)
	f.insertFile(t, movieFolder, "virtual://provider/movie-only", virtualMovieID, nil, 7200)
	eligibility, err := repo.MarkerItemEligibility(ctx, virtualMovieID)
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
