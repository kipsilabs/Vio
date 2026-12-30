package sections

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/contentid"
)

// TestReturningShowsDB pins which series Returning Shows surfaces: a season
// newer than any the profile watched, added inside the lookback window, with a
// present file, newest arrival first. It forces the generic plan Postgres
// caches for a statement a connection keeps running, the plan that made this
// query slow.
func TestReturningShowsDB(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse test database url: %v", err)
	}
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)

	suffix := time.Now().UnixNano()
	id := func(name string) string { return fmt.Sprintf("returning-%s-%d", name, suffix) }
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}

	var folderID, userID int
	if err := pool.QueryRow(ctx, `INSERT INTO media_folders (type, name, enabled) VALUES ('series', $1, true) RETURNING id`, id("folder")).Scan(&folderID); err != nil {
		t.Fatalf("seed folder: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, email, password_hash, role) VALUES ($1, $2, '', 'user') RETURNING id`, id("user"), id("user")+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	profileID, otherProfileID := id("profile"), id("other-profile")

	// Each series has S1E1 and S2E1. watched is the season this profile
	// watched (0 for none), newAge is how long ago S2E1 was added.
	newest, older := id("newest"), id("older")
	caughtUp, noFile, stale, otherProfile, unwatched := id("caught-up"), id("no-file"), id("stale"), id("other-profile-series"), id("unwatched")
	series := []struct {
		id         string
		watched    int
		watchedBy  string
		newAge     time.Duration
		missingNew bool
	}{
		{newest, 1, profileID, time.Hour, false},
		{older, 1, profileID, 48 * time.Hour, false},
		{caughtUp, 2, profileID, time.Hour, false},
		{noFile, 1, profileID, time.Hour, true},
		{stale, 1, profileID, 60 * 24 * time.Hour, false},
		{otherProfile, 1, otherProfileID, time.Hour, false},
		{unwatched, 0, "", time.Hour, false},
	}
	var seriesIDs []string
	for _, s := range series {
		seriesIDs = append(seriesIDs, s.id)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM episode_availability WHERE series_id = ANY($1)`, seriesIDs)
		_, _ = pool.Exec(ctx, `DELETE FROM user_watch_history WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM media_files WHERE media_folder_id = $1`, folderID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM episodes WHERE series_id = ANY($1)`, seriesIDs)
		_, _ = pool.Exec(ctx, `DELETE FROM media_items WHERE content_id = ANY($1)`, seriesIDs)
		_, _ = pool.Exec(ctx, `DELETE FROM media_folders WHERE id = $1`, folderID)
	})

	for _, s := range series {
		s1, s2 := s.id+"-s1e1", s.id+"-s2e1"
		exec(`INSERT INTO media_items (content_id, type, title, status, genres) VALUES ($1, 'series', $1, 'matched', '{}'::text[])`, s.id)
		exec(`INSERT INTO episodes (content_id, series_id, season_number, episode_number, title, overview, runtime, rating_imdb, created_at)
			VALUES ($1, $3, 1, 1, 'One', '', 30, 0, NOW() - interval '400 days'), ($2, $3, 2, 1, 'Two', '', 30, 0, NOW() - make_interval(secs => $4))`,
			s1, s2, s.id, s.newAge.Seconds())
		exec(`INSERT INTO media_files (episode_id, media_folder_id, file_path, duration) VALUES ($1, $2, '/returning/' || $1, 1800)`, s1, folderID)
		exec(`INSERT INTO episode_availability (library_id, episode_id, series_id, season_number, episode_number, episode_key, available_at, released_at)
			VALUES ($1, $2, $3, 1, 1, 1000001, NOW() - interval '400 days', NOW() - interval '400 days')`, folderID, s1, s.id)
		exec(`INSERT INTO episode_availability (library_id, episode_id, series_id, season_number, episode_number, episode_key, available_at, released_at)
			VALUES ($1, $2, $3, 2, 1, 2000001, NOW() - make_interval(secs => $4), NOW() - make_interval(secs => $4))`, folderID, s2, s.id, s.newAge.Seconds())
		if s.missingNew {
			exec(`INSERT INTO media_files (episode_id, media_folder_id, file_path, duration, missing_since) VALUES ($1, $2, '/returning/' || $1, 1800, NOW())`, s2, folderID)
		} else {
			exec(`INSERT INTO media_files (episode_id, media_folder_id, file_path, duration) VALUES ($1, $2, '/returning/' || $1, 1800)`, s2, folderID)
		}
		if s.watched > 0 {
			watchedEpisode := fmt.Sprintf("%s-s%de1", s.id, s.watched)
			exec(`INSERT INTO user_watch_history (id, user_id, profile_id, media_item_id, watched_at) VALUES ($1, $2, $3, $4, NOW() - interval '200 days')`,
				id("history-"+s.id), userID, s.watchedBy, watchedEpisode)
		}
	}
	exec(`INSERT INTO media_item_libraries (content_id, media_folder_id) SELECT unnest($1::text[]), $2`, seriesIDs, folderID)

	section := ResolvedSection{ID: id("section"), SectionType: SectionReturningShows, ItemLimit: 20}
	filter := catalog.AccessFilter{AllowedLibraryIDs: []int{folderID}}
	got, err := NewFetcher(pool).FetchOne(ctx, section, nil, []int{folderID}, userID, profileID, filter)
	if err != nil {
		t.Fatalf("FetchOne: %v", err)
	}
	if ids, want := contentIDs(got.Items), []string{newest, older}; strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("row = %v, want %v", ids, want)
	}
}

// Returning Shows goes by when a season's first file arrived. The provider can
// list a season long before that, and adds entries to a season that has been
// here for months.
func TestReturningShowsGoesBySeasonArrivalPostgres(t *testing.T) {
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	prefix := "returning-" + uuid.NewString()[:8] + "-"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var library, hiddenLibrary, userID int
	for _, id := range []*int{&library, &hiddenLibrary} {
		if err := pool.QueryRow(ctx, `INSERT INTO media_folders (type, name, enabled) VALUES ('series', $1, true) RETURNING id`, prefix).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, role) VALUES ($1, 'user') RETURNING id`, prefix).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	newest := fmt.Sprintf("series-tvdb-%d", 1000000000+userID)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM episode_availability WHERE series_id LIKE $1 OR series_id = $2`, prefix+"%", newest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM media_items WHERE content_id LIKE $1 OR content_id = $2`, prefix+"%", newest)
		_, _ = pool.Exec(bg, `DELETE FROM media_folders WHERE name = $1`, prefix)
	})
	profile := uuid.NewString()
	exec(`INSERT INTO user_profiles (id, user_id, name) VALUES ($1, $2, 'Viewer')`, profile, userID)

	// Each series has season 1 watched and these season 2 episodes. Days are
	// how long ago Silo created the entry and first had the file.
	type episode struct {
		createdDays, arrivedDays int
		firstScan                bool
	}
	for series, season2 := range map[string][]episode{
		prefix + "listed-early":  {{createdDays: 47, arrivedDays: 2}},
		newest:                   {{createdDays: 47, arrivedDays: 1}},
		prefix + "later-episode": {{createdDays: 60, arrivedDays: 40}, {createdDays: 1, arrivedDays: 1}},
		prefix + "first-scan":    {{createdDays: 3, arrivedDays: 3, firstScan: true}, {createdDays: 1, arrivedDays: 1}},
	} {
		exec(`INSERT INTO media_items (content_id, type, title, status) VALUES ($1, 'series', $1, 'matched')`, series)
		exec(`INSERT INTO media_item_libraries (content_id, media_folder_id) VALUES ($1, $2)`, series, library)
		add := func(season, number int, ep episode) string {
			t.Helper()
			id, ok := contentid.ForEpisode(series, season, number)
			if !ok {
				id = fmt.Sprintf("%s-s%de%d", series, season, number)
			}
			exec(`INSERT INTO episodes (content_id, series_id, season_number, episode_number, title, created_at)
				VALUES ($1, $2, $3, $4, 'Episode', NOW() - make_interval(days => $5))`, id, series, season, number, ep.createdDays)
			exec(`INSERT INTO media_files (media_folder_id, file_path, episode_id) VALUES ($1, '/' || $2::text, $2)`, library, id)
			exec(`INSERT INTO episode_availability (library_id, episode_id, series_id, season_number, episode_number, episode_key, available_at, released_at)
				SELECT $1, $2, $3, $4::int, $5::int, $4::int * 1000000 + $5::int, at, CASE WHEN NOT $7::boolean THEN at END
				FROM (SELECT NOW() - make_interval(days => $6) AS at) arrival`, library, id, series, season, number, ep.arrivedDays, ep.firstScan)
			return id
		}
		watched := add(1, 1, episode{createdDays: 90, arrivedDays: 90, firstScan: true})
		exec(`INSERT INTO user_watch_history (id, user_id, profile_id, media_item_id, completed) VALUES ($1, $2, $3, $1, true)`, watched, userID, profile)
		for i, ep := range season2 {
			add(2, i+1, ep)
		}
	}

	// Neither an older copy in a library the viewer can't open nor a row left by
	// an episode that is gone makes a season old.
	addOldRow := func(library int, series string, number int) {
		t.Helper()
		exec(`INSERT INTO episode_availability (library_id, episode_id, series_id, season_number, episode_number, episode_key, available_at, released_at)
			SELECT $1, $2::text || '-old', $2, 2, $3::int, 2 * 1000000 + $3::int, at, at FROM (SELECT NOW() - INTERVAL '40 days' AS at) arrival`, library, series, number)
	}
	addOldRow(hiddenLibrary, newest, 1)
	addOldRow(library, prefix+"listed-early", 99)

	// history counts the lookups in the plays and the rows they read.
	history := func(profile string) (lookups, rows float64) {
		t.Helper()
		sent := &lastStatement{containing: "FROM user_watch_history"}
		cfg := pool.Config()
		cfg.ConnConfig.Tracer = sent
		traced, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer traced.Close()
		section := ResolvedSection{SectionType: SectionReturningShows, ItemLimit: 20}
		if _, err := NewFetcher(traced).FetchOne(ctx, section, nil, nil, userID, profile, catalog.AccessFilter{AllowedLibraryIDs: []int{library}}); err != nil {
			t.Fatal(err)
		}
		// EXPLAIN alone plans for the values. The row uses a generic plan.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, sql := range []string{"SET LOCAL plan_cache_mode = force_generic_plan", "SET LOCAL jit = off", "PREPARE returning_shows AS " + sent.sql} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		params := make([]string, len(sent.args))
		for i := range params {
			params[i] = fmt.Sprintf("$%d", i+1)
		}
		var plan []byte
		if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, TIMING OFF, FORMAT JSON) EXECUTE returning_shows("+strings.Join(params, ", ")+")",
			append([]any{pgx.QueryExecModeSimpleProtocol}, sent.args...)...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "DEALLOCATE returning_shows"); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(GREATEST(loops, searches)), 0), COALESCE(SUM(loops * read), 0) FROM (
				SELECT (node->>'Actual Loops')::float8 AS loops, COALESCE((node->>'Index Searches')::float8, 0) AS searches,
					(node->>'Actual Rows')::float8 + COALESCE((node->>'Rows Removed by Filter')::float8, 0) AS read
				FROM jsonb_path_query($1::jsonb, 'strict $.** ? (@."Relation Name" == "user_watch_history")') node
			) scan`, plan).Scan(&lookups, &rows); err != nil {
			t.Fatal(err)
		}
		return lookups, rows
	}
	check := func(profile string, want ...string) {
		t.Helper()
		row, err := NewFetcher(pool).FetchOne(ctx, ResolvedSection{SectionType: SectionReturningShows, ItemLimit: 20}, nil, nil, userID, profile, catalog.AccessFilter{AllowedLibraryIDs: []int{library}})
		if err != nil {
			t.Fatal(err)
		}
		if got := contentIDs(row.Items); !slices.Equal(got, want) {
			t.Errorf("Returning Shows = %v, want %v", got, want)
		}
	}
	check(profile, newest, prefix+"listed-early")

	// One play of a long local show must not look up each of its episodes.
	const localEpisodes = 2000
	exec(`INSERT INTO media_items (content_id, type, title, status) VALUES ($1, 'series', $1, 'matched')`, prefix+"daily")
	exec(`INSERT INTO episodes (content_id, series_id, season_number, episode_number, title)
		SELECT $1::text || '-' || n, $1, 1, n, 'Daily' FROM generate_series(1, $2::int) n`, prefix+"daily", localEpisodes)
	exec(`INSERT INTO user_watch_history (id, user_id, profile_id, media_item_id, completed) VALUES ($1, $2, $3, $1, true)`, prefix+"daily-1", userID, profile)
	if lookups, _ := history(profile); lookups == 0 || lookups >= localEpisodes {
		t.Errorf("Returning Shows looked up plays %.0f times for a viewer with five", lookups)
	}

	// Fill the history probe with unrelated IDs that sort before the play
	// of season one. The release path still has to find the earlier play,
	// without reading the rest of the history.
	const unrelatedPlays = 8 * returningShowsHistoryProbe
	other := uuid.NewString()
	exec(`INSERT INTO user_profiles (id, user_id, name) VALUES ($1, $2, 'Other')`, other, userID)
	exec(`INSERT INTO user_watch_history (id, user_id, profile_id, media_item_id, completed)
		SELECT '0-play-' || n, $1, $2, '0-play-' || n, true FROM generate_series(1, $3::int) n`, userID, other, unrelatedPlays)
	exec(`ANALYZE user_watch_history`)
	// Season two's play was hidden. A corrected match moved the season
	// three episode to another show but kept its original ID.
	moved, _ := contentid.ForEpisode(newest, 3, 1)
	exec(`INSERT INTO episodes (content_id, series_id, season_number, episode_number) VALUES ($1, $2, 3, 1)`, moved, prefix+"first-scan")
	exec(`INSERT INTO user_watch_history (id, user_id, profile_id, media_item_id, watched_at, completed)
		SELECT 'other-' || content_id, $1, $2, content_id, NOW() - INTERVAL '1 day', true
		FROM episodes WHERE series_id = $3 OR content_id = $4`, userID, other, newest, moved)
	hidden, _ := contentid.ForEpisode(newest, 2, 1)
	exec(`INSERT INTO user_history_hidden_items (user_id, profile_id, media_item_id, hidden_before)
		SELECT user_id, profile_id, media_item_id, watched_at FROM user_watch_history
		WHERE user_id = $1 AND profile_id = $2 AND media_item_id = $3`, userID, other, hidden)
	check(other, newest)
	if _, rows := history(other); rows == 0 || rows >= unrelatedPlays {
		t.Errorf("Returning Shows read %.0f plays of a history of %d", rows, unrelatedPlays)
	}
}

// lastStatement keeps the last query sent that contains the given text.
type lastStatement struct {
	containing, sql string
	args            []any
}

func (s *lastStatement) keep(sql string, args []any) {
	if strings.Contains(sql, s.containing) {
		s.sql, s.args = sql, args
	}
}

func (s *lastStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.keep(data.SQL, data.Args)
	return ctx
}

func (s *lastStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *lastStatement) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *lastStatement) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.keep(data.SQL, data.Args)
}

func (s *lastStatement) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
