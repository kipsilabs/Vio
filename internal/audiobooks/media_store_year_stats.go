package audiobooks

import (
	"context"
	"fmt"
	"time"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/models"
)

// ServerYearStats returns the admin year report's raw numbers for the window
// [from, before): listening from the ABS playback sessions, and books and
// authors added in the window. A book counts as added on the first time a
// library saw it, the same date the recently-added listing uses, and its size
// and duration are those of its present files.
func (s *ABSMediaStore) ServerYearStats(ctx context.Context, from, before time.Time) (abs.ServerYearStats, error) {
	st := abs.ServerYearStats{Listening: map[string]float64{}, BooksAddedWithCovers: []string{}}
	if s.Pool == nil {
		return st, nil
	}

	rows, err := s.Pool.Query(ctx, `
		SELECT content_id, COUNT(*)::int, SUM(time_listening_seconds)::float8
		FROM abs_playback_sessions
		WHERE time_listening_seconds > 0 AND started_at >= $1 AND started_at < $2
		GROUP BY content_id`, from, before)
	if err != nil {
		return st, fmt.Errorf("abs_media_store: year listening: %w", err)
	}
	for rows.Next() {
		var (
			id      string
			n       int
			seconds float64
		)
		if err := rows.Scan(&id, &n, &seconds); err != nil {
			rows.Close()
			return st, fmt.Errorf("abs_media_store: scan year listening: %w", err)
		}
		st.NumListeningSessions += n
		st.TotalListeningTime += seconds
		st.Listening[id] = seconds
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, fmt.Errorf("abs_media_store: iterate year listening: %w", err)
	}

	err = s.Pool.QueryRow(ctx, `
		WITH books AS MATERIALIZED (
			SELECT mi.content_id, added.added_at, COALESCE(mi.poster_path, '') <> '' AS has_cover,
			       COALESCE((SELECT SUM(mf.file_size) FROM media_files mf
			                 WHERE mf.content_id = mi.content_id AND mf.missing_since IS NULL
			                   AND COALESCE(mf.container, '') <> 'virtual'), 0)::bigint AS size,
			       COALESCE((SELECT MAX(fs.duration_seconds) FROM audiobook_item_file_stats fs
			                 WHERE fs.content_id = mi.content_id), 0)::float8 AS duration
			FROM media_items mi
			JOIN LATERAL (
				SELECT MIN(mil.first_seen_at) AS added_at
				FROM media_item_libraries mil
				WHERE mil.content_id = mi.content_id
			) added ON TRUE
			WHERE mi.type = 'audiobook' AND added.added_at < $2
		)
		SELECT COUNT(*) FILTER (WHERE added_at >= $1)::int,
		       COALESCE(SUM(size) FILTER (WHERE added_at >= $1), 0)::bigint,
		       COALESCE(SUM(duration) FILTER (WHERE added_at >= $1), 0)::float8,
		       COUNT(*)::int, COALESCE(SUM(size), 0)::bigint, COALESCE(SUM(duration), 0)::float8,
		       COALESCE((SELECT array_agg(content_id) FROM (
		           SELECT content_id FROM books WHERE added_at >= $1 AND has_cover ORDER BY random() LIMIT 25) c), '{}'),
		       (SELECT COUNT(DISTINCT p.id) FROM people p
		        JOIN item_people ip ON ip.person_id = p.id AND ip.kind = $3
		        JOIN media_items mi ON mi.content_id = ip.content_id AND mi.type = 'audiobook'
		        WHERE p.created_at >= $1 AND p.created_at < $2)::int
		FROM books`, from, before, int(models.PersonKindAuthor)).Scan(
		&st.BooksAdded, &st.BooksAddedSize, &st.BooksAddedDuration,
		&st.TotalBooks, &st.TotalBooksSize, &st.TotalBooksDuration,
		&st.BooksAddedWithCovers, &st.AuthorsAdded)
	if err != nil {
		return st, fmt.Errorf("abs_media_store: year additions: %w", err)
	}
	return st, nil
}
