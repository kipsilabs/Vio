package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/playback/planstore"
	"github.com/Silo-Server/silo-server/internal/scanner"
	"github.com/Silo-Server/silo-server/internal/userstore"
	"github.com/Silo-Server/silo-server/internal/userstore/pgstore"
)

// TestPlaybackLifecycleTransitionsDB pins the lifecycle store's rules: a
// start is announced once, an unsequenced pause applies only to frontends
// that report one and only when it changes the state, and the first end
// wins: it alone is announced, every later end records its reason, and the
// history row carries its sequence number. An end that overtakes its start
// leaves a stopped row, so the late start announces nothing.
func TestPlaybackLifecycleTransitionsDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	store := NewPGPlaybackAdminStore(pool, nil)
	started := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	start := func(id, frontend string) (LifecycleTransition, bool) {
		t.Helper()
		got, ok, err := store.StartLifecycle(ctx, LifecycleStart{SessionID: id, Frontend: frontend, UserID: account, ProfileID: "p-1", MediaFileID: 7, RequestedMediaFileID: 7, StartedAt: started})
		if err != nil {
			t.Fatal(err)
		}
		return got, ok
	}
	end := func(id string, reason PlaybackEndReason, position float64) (LifecycleTransition, bool) {
		t.Helper()
		got, won, err := store.RecordEnd(ctx, AdminPlaybackHistoryEntry{
			SessionID: id, UserID: account, ProfileID: "p-1", MediaFileID: 7, PlayMethod: "direct_play",
			StartedAt: started.Format(time.RFC3339Nano), EndedAt: started.Add(time.Hour).Format(time.RFC3339Nano),
			WatchedSeconds: position, EndReason: reason,
		}, LifecycleFrontendJellyfin)
		if err != nil {
			t.Fatal(err)
		}
		return got, won
	}
	historyRow := func(id string) (string, int64) {
		t.Helper()
		var reason string
		var seq int64
		if err := pool.QueryRow(ctx, `SELECT end_reason, lifecycle_seq FROM admin_playback_history WHERE session_id = $1`, id).Scan(&reason, &seq); err != nil {
			t.Fatal(err)
		}
		return reason, seq
	}

	play := uuid.NewString()
	first, ok := start(play, LifecycleFrontendJellyfin)
	if !ok || !first.Started || first.State != LifecyclePlaying {
		t.Fatalf("start = %+v ok=%v", first, ok)
	}
	if again, ok := start(play, LifecycleFrontendJellyfin); ok {
		t.Fatalf("a second start was announced: %+v", again)
	}
	pause, ok, err := store.SetLifecyclePaused(ctx, play, true)
	if err != nil || !ok || pause.State != LifecyclePaused || pause.Seq <= first.Seq {
		t.Fatalf("pause = %+v ok=%v err=%v", pause, ok, err)
	}
	if _, ok, _ := store.SetLifecyclePaused(ctx, play, true); ok {
		t.Fatal("a repeated pause was announced")
	}
	stopped, won := end(play, PlaybackEndStopped, 1800)
	if !won || stopped.EndReason != PlaybackEndStopped || stopped.Seq <= pause.Seq {
		t.Fatalf("end = %+v won=%v", stopped, won)
	}
	if later, won := end(play, PlaybackEndExpired, 1900); won || later.EndReason != PlaybackEndStopped {
		t.Fatalf("a later end = %+v won=%v; want the stop's reason, not announced", later, won)
	}
	if reason, seq := historyRow(play); reason != string(PlaybackEndStopped) || seq != stopped.Seq {
		t.Fatalf("history = %s at %d, want stopped at %d", reason, seq, stopped.Seq)
	}
	if _, ok, _ := store.SetLifecyclePaused(ctx, play, false); ok {
		t.Fatal("a stopped session resumed")
	}

	native := uuid.NewString()
	start(native, LifecycleFrontendNative)
	if _, ok, _ := store.SetLifecyclePaused(ctx, native, true); ok {
		t.Fatal("an unsequenced pause moved a native session")
	}

	early := uuid.NewString()
	if tomb, won := end(early, PlaybackEndStopped, 60); won || tomb.Seq == 0 {
		t.Fatalf("an end before the start = %+v won=%v; want a silent tombstone", tomb, won)
	}
	if late, ok := start(early, LifecycleFrontendNative); ok {
		t.Fatalf("a start after the end was announced: %+v", late)
	}

	for timing, removeBeforeLookup := range map[string]bool{"before lookup": true, "after lookup": false} {
		t.Run("sweep follows a moved fallback file/"+timing, func(t *testing.T) {
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			from, to := uuid.NewString(), uuid.NewString()
			exec(`INSERT INTO media_items(content_id, type, title)
				VALUES ($1, 'movie', 'Source'), ($2, 'movie', 'Destination')`, from, to)
			t.Cleanup(func() {
				_, _ = pool.Exec(context.Background(), `DELETE FROM media_items WHERE content_id IN ($1, $2)`, from, to)
			})
			requested, effective := lifecycleTestFile(t, ctx, pool), lifecycleTestFile(t, ctx, pool)
			exec(`UPDATE media_files SET content_id = $1, file_size = 1, duration = 3600
				WHERE id IN ($2, $3)`, from, requested, effective)
			id := uuid.NewString()
			if _, _, err := store.StartLifecycle(ctx, LifecycleStart{SessionID: id, Frontend: LifecycleFrontendNative,
				UserID: account, ProfileID: "p-1", MediaFileID: effective, RequestedMediaFileID: requested, StartedAt: started}); err != nil {
				t.Fatal(err)
			}
			// The requested file can disappear on either side of the sweep's
			// lookup. A merge moves the surviving file before the history insert.
			removeRequested := func() { exec(`DELETE FROM media_files WHERE id = $1`, requested) }
			if removeBeforeLookup {
				removeRequested()
			}
			h := newKeyedPlaybackHandler(playback.NewSessionManager(0, 0), scanner.NewFileRepository(pool))
			h.AdminStore = store
			h.PlanStoreV3 = planstore.NewPostgres(pool)
			h.StoreProvider = &overtakingStores{UserStoreProvider: pgstore.NewPostgresProvider(pool), before: func() {
				if !removeBeforeLookup {
					removeRequested()
				}
				exec(`UPDATE media_files SET content_id = $1 WHERE id = $2`, to, effective)
				exec(`DELETE FROM media_items WHERE content_id = $1`, from)
			}}
			h.endLifecycleFromFacts(ctx, pool, id, PlaybackEndExpired, time.Now())
			var item string
			var file int
			if err := pool.QueryRow(ctx, `SELECT media_item_id, media_file_id FROM admin_playback_history WHERE session_id = $1`, id).Scan(&item, &file); err != nil {
				t.Fatal(err)
			}
			if item != to || file != requested {
				t.Fatalf("swept history = %s on file %d, want destination %s and requested file %d", item, file, to, requested)
			}
		})
	}
}

// TestNativeSessionsListLifecycleDB pins the native list's lifecycle
// projection: a row takes its pause state and number from the lifecycle row
// together, a session the lifecycle says stopped is left out, and a native
// session no server holds but whose attempt is live is listed from the row
// it recorded at start, at the attempt's last position.
func TestNativeSessionsListLifecycleDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	var folder, file int
	if err := pool.QueryRow(ctx, `INSERT INTO media_folders(type,name) VALUES('movies',$1) RETURNING id`, "lc-"+uuid.NewString()).Scan(&folder); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id=$1`, folder) })
	if err := pool.QueryRow(ctx, `INSERT INTO media_files(media_folder_id,file_path) VALUES($1,$2) RETURNING id`, folder, "/lc/"+uuid.NewString()+".mkv").Scan(&file); err != nil {
		t.Fatal(err)
	}
	synced, ended, unheld := uuid.NewString(), uuid.NewString(), uuid.NewString()
	resumed, cycled, steady := uuid.NewString(), uuid.NewString(), uuid.NewString()
	syncedPaused := map[string]bool{synced: false, ended: false, resumed: true, cycled: false, steady: false}
	for id, paused := range syncedPaused {
		if _, err := pool.Exec(ctx, `INSERT INTO playback_sessions_sync (session_id, user_id, profile_id, media_file_id, play_method, reporting_node, started_at, updated_at, last_sync_at, is_paused, position_updated_at)
			VALUES ($1, $2, 'p-1', $3, 'direct_play', 'node-1', NOW(), NOW(), NOW(), $4, NOW() - interval '1 minute')`, id, account, file, paused); err != nil {
			t.Fatal(err)
		}
	}
	lifecycle := func(id, state string, facts any) int64 {
		t.Helper()
		raw, _ := json.Marshal(facts)
		var seq int64
		reason := any(nil)
		if state == LifecycleStopped {
			reason = "stopped"
		}
		if err := pool.QueryRow(ctx, `INSERT INTO playback_session_lifecycle
			(session_id, frontend, state, end_reason, seq, user_id, profile_id, media_file_id, requested_media_file_id, started_at, start_facts)
			VALUES ($1, 'native', $2, $3, nextval('playback_session_lifecycle_seq'), $4, 'p-1', $5, $5, NOW(), $6::jsonb) RETURNING seq`,
			id, state, reason, account, file, string(raw)).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	pausedSeq := lifecycle(synced, LifecyclePaused, map[string]any{})
	lifecycle(ended, LifecycleStopped, map[string]any{})
	lifecycle(resumed, LifecyclePlaying, map[string]any{})
	lifecycle(cycled, LifecyclePlaying, map[string]any{})
	lifecycle(steady, LifecyclePlaying, map[string]any{})
	// The steady session's last transition predates its synced position.
	if _, err := pool.Exec(ctx, `UPDATE playback_session_lifecycle SET updated_at = NOW() - interval '2 minutes' WHERE session_id = $1`, steady); err != nil {
		t.Fatal(err)
	}
	lifecycle(unheld, LifecyclePlaying, map[string]any{
		"session_id": unheld, "user_id": account, "profile_id": "p-1", "media_file_id": file,
		"play_method": "direct_play", "started_at": time.Now().UTC(), "client_name": "Silo Web",
	})
	if _, err := pool.Exec(ctx, `INSERT INTO playback_v3_attempts
		(playback_attempt_id, session_id, user_id, profile_id, requested_media_file_id, effective_media_file_id,
		 current_plan_id, current_plan, normalized_request, expires_at, last_sequence, last_sample)
		VALUES ($1, $2::uuid, $3, 'p-1', $4, $4, 'plan-1', '{}', '{}', NOW() + interval '1 hour', 3,
		 '{"sequence":3,"position":1234.5,"is_paused":false}')`, uuid.NewString(), unheld, account, file); err != nil {
		t.Fatal(err)
	}

	admin := &AdminHandler{pool: pool}
	rows, err := admin.ReadAdminPlaybackSessions(ctx, PlaybackSessionsQuery{UserID: account}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]AdminPlaybackSessionView{}
	for _, row := range rows {
		got[row.SessionID] = row
	}
	if row, ok := got[synced]; !ok || !row.IsPaused || row.LifecycleSeq == nil || *row.LifecycleSeq != pausedSeq {
		t.Errorf("synced row = %+v, want paused at %d", row, pausedSeq)
	}
	// Until the sync row catches up with a resume, its position time
	// predates the pause, so the row must not offer one to extrapolate from.
	if row := got[resumed]; row.IsPaused || row.PositionUpdatedAt != nil {
		t.Errorf("resumed row = paused %v, position time %v; want playing with no position time", row.IsPaused, row.PositionUpdatedAt)
	}
	// A pause and a resume between two syncs leave both rows playing, but
	// the position's time still predates them.
	if row := got[cycled]; row.PositionUpdatedAt != nil {
		t.Errorf("cycled row position time = %v, want none before its last transition", row.PositionUpdatedAt)
	}
	if row := got[steady]; row.PositionUpdatedAt == nil {
		t.Error("a row whose sync and lifecycle agree lost its position time")
	}
	if _, ok := got[ended]; ok {
		t.Error("a session the lifecycle says stopped is listed")
	}
	if row, ok := got[unheld]; !ok || row.PositionSeconds != 1234.5 || row.ClientName != "Silo Web" || row.ReportingNode != "" {
		t.Errorf("unheld row = %+v (listed %v), want the start row at the attempt's position", row, ok)
	}
}

func lifecycleTestDB(t *testing.T) (context.Context, *pgxpool.Pool, int) {
	t.Helper()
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
	var account int
	if err := pool.QueryRow(ctx, `INSERT INTO users(username,role) VALUES($1,'user') RETURNING id`, "lifecycle-"+uuid.NewString()).Scan(&account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM playback_sessions_sync WHERE user_id=$1`, account)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, account)
	})
	return ctx, pool, account
}

// TestPlaybackLifecycleOrderAndStartStateDB covers two orderings the events
// promise: an end that waits behind a pause still takes a higher number than
// that pause, and a start announces the pause state the attempt had already
// accepted rather than assuming playing.
func TestPlaybackLifecycleOrderAndStartStateDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	store := NewPGPlaybackAdminStore(pool, nil)
	file := lifecycleTestFile(t, ctx, pool)
	started := time.Now().UTC()

	play := uuid.NewString()
	if _, ok, err := store.StartLifecycle(ctx, LifecycleStart{SessionID: play, Frontend: LifecycleFrontendJellyfin, UserID: account, ProfileID: "p-1", MediaFileID: file, RequestedMediaFileID: file, StartedAt: started}); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	// A pause holds the row while the end is already waiting on it.
	pause, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pause.Rollback(context.Background()) }()
	if _, err := pause.Exec(ctx, `SELECT 1 FROM playback_session_lifecycle WHERE session_id = $1 FOR UPDATE`, play); err != nil {
		t.Fatal(err)
	}
	ended := make(chan LifecycleTransition, 1)
	go func() {
		end, _, err := store.RecordEnd(context.Background(), AdminPlaybackHistoryEntry{
			SessionID: play, UserID: account, ProfileID: "p-1", MediaFileID: file, PlayMethod: "direct_play",
			StartedAt: started.Format(time.RFC3339Nano), EndedAt: started.Add(time.Minute).Format(time.RFC3339Nano), EndReason: PlaybackEndStopped,
		}, LifecycleFrontendJellyfin)
		if err != nil {
			t.Error(err)
		}
		ended <- end
	}()
	// Wait until the end is blocked on the row the pause holds.
	for deadline := time.Now().Add(5 * time.Second); ; {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query LIKE '%INSERT INTO playback_session_lifecycle%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the end never waited on the paused row")
		}
		<-time.After(10 * time.Millisecond)
	}
	var pauseSeq int64
	if err := pause.QueryRow(ctx, `UPDATE playback_session_lifecycle SET state='paused', seq=nextval('playback_session_lifecycle_seq')
		WHERE session_id = $1 RETURNING seq`, play).Scan(&pauseSeq); err != nil {
		t.Fatal(err)
	}
	if err := pause.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if end := <-ended; end.Seq <= pauseSeq {
		t.Fatalf("end seq %d is not above the pause it waited for (%d)", end.Seq, pauseSeq)
	}

	native := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO playback_v3_attempts
		(playback_attempt_id, session_id, user_id, profile_id, requested_media_file_id, effective_media_file_id,
		 current_plan_id, current_plan, normalized_request, expires_at, last_sequence, last_sample)
		VALUES ($1, $2::uuid, $3, 'p-1', $4, $4, 'plan-1', '{}', '{}', NOW() + interval '1 hour', 1,
		 '{"sequence":1,"position":30,"is_paused":true}')`, uuid.NewString(), native, account, file); err != nil {
		t.Fatal(err)
	}
	start, ok, err := store.StartLifecycle(ctx, LifecycleStart{SessionID: native, Frontend: LifecycleFrontendNative, UserID: account, ProfileID: "p-1", MediaFileID: file, RequestedMediaFileID: file, StartedAt: started})
	if err != nil || !ok || start.State != LifecyclePaused {
		t.Fatalf("start after an accepted pause = %+v ok=%v err=%v; want paused", start, ok, err)
	}
}

// TestLifecycleSweepSelectsWhatItCanEndDB pins that sessions still active
// never fill the sweep's batch: a hundred unheld sessions with fresh
// progress are left out, and the abandoned one behind them is selected.
func TestLifecycleSweepSelectsWhatItCanEndDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	file := lifecycleTestFile(t, ctx, pool)
	insert := func(attemptAge time.Duration) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO playback_session_lifecycle
			(session_id, frontend, state, seq, user_id, profile_id, media_file_id, requested_media_file_id, started_at, updated_at)
			VALUES ($1, 'native', 'playing', nextval('playback_session_lifecycle_seq'), $2, 'p-1', $3, $3, NOW() - interval '2 hours', NOW() - interval '2 hours')`,
			id, account, file); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO playback_v3_attempts
			(playback_attempt_id, session_id, user_id, profile_id, requested_media_file_id, effective_media_file_id,
			 current_plan_id, current_plan, normalized_request, expires_at, updated_at)
			VALUES ($1, $2::uuid, $3, 'p-1', $4, $4, 'plan-1', '{}', '{}', NOW() + interval '1 hour', $5)`,
			uuid.NewString(), id, account, file, time.Now().Add(-attemptAge)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	active := map[string]bool{}
	for range lifecycleSweepBatch {
		active[insert(time.Second)] = true
	}
	abandoned := insert(time.Hour)
	candidates, err := loadLifecycleCandidates(ctx, pool, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range candidates {
		if active[c.sessionID] {
			t.Fatalf("an active session was selected: %s", c.sessionID)
		}
		found = found || c.sessionID == abandoned
	}
	if !found {
		t.Fatalf("the abandoned session was not selected among %d candidates", len(candidates))
	}
}

// TestLifecycleSweepPassesLiveJellyfinPlaysDB pins that unheld Jellyfin plays
// still reporting never starve the sweep: a hundred plays the expiry claim
// refuses (a report arrived) are moved behind sessions idle for longer, so
// the next selection reaches the abandoned play queued after them.
func TestLifecycleSweepPassesLiveJellyfinPlaysDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	file := lifecycleTestFile(t, ctx, pool)
	insert := func(idle time.Duration) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO playback_session_lifecycle
			(session_id, frontend, state, seq, user_id, profile_id, media_file_id, requested_media_file_id, started_at, updated_at)
			VALUES ($1, 'jellyfin', 'playing', nextval('playback_session_lifecycle_seq'), $2, 'p-1', $3, $3, NOW() - interval '3 hours', $4)`,
			id, account, file, time.Now().Add(-idle)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	reporting := map[string]bool{}
	for range lifecycleSweepBatch {
		reporting[insert(2*time.Hour)] = true
	}
	abandoned := insert(time.Hour)
	mgr := playback.NewSessionManager(0, 0)
	mgr.SetCompatExpiryClaimer(func(context.Context, []playback.SessionExpiryCandidate) (map[string]bool, error) {
		return map[string]bool{}, nil // every play reported after the cutoff
	})
	now := time.Now()
	NewPlaybackHandler(mgr).sweepLifecycle(ctx, pool, now)
	candidates, err := loadLifecycleCandidates(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) == 0 || candidates[0].sessionID != abandoned || reporting[candidates[0].sessionID] {
		t.Fatalf("first candidate after the sweep = %+v, want the abandoned play %s", candidates, abandoned)
	}
}

func lifecycleTestFile(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	var folder, file int
	if err := pool.QueryRow(ctx, `INSERT INTO media_folders(type,name) VALUES('movies',$1) RETURNING id`, "lc-"+uuid.NewString()).Scan(&folder); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM media_folders WHERE id=$1`, folder) })
	if err := pool.QueryRow(ctx, `INSERT INTO media_files(media_folder_id,file_path) VALUES($1,$2) RETURNING id`, folder, "/lc/"+uuid.NewString()+".mkv").Scan(&file); err != nil {
		t.Fatal(err)
	}
	return file
}

// expiringPlanStore records the idle expiry the sweep asks for.
type expiringPlanStore struct {
	playback.PlanStoreV3
	calls []string
	idle  time.Time
}

func (s *expiringPlanStore) ExpireIdleAttempt(_ context.Context, sessionID, _ string, idleBefore time.Time) (bool, error) {
	s.calls = append(s.calls, sessionID)
	s.idle = idleBefore
	return true, nil
}

// TestLifecycleSweepReapsAPausedRowAtItsWindowDB pins the abandoned-session
// window: a paused row nobody holds is ended once it is idle past the paused
// grace, and one still inside it is left alone. A client that crashes while
// paused leaves exactly this row, and before the window was pinned nothing
// proved it was bounded.
func TestLifecycleSweepReapsAPausedRowAtItsWindowDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	file := lifecycleTestFile(t, ctx, pool)
	insert := func(idle time.Duration) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO playback_session_lifecycle
			(session_id, frontend, state, seq, user_id, profile_id, media_file_id, requested_media_file_id, started_at, updated_at)
			VALUES ($1, 'native', 'paused', nextval('playback_session_lifecycle_seq'), $2, 'p-1', $3, $3, $4, $4)`,
			id, account, file, time.Now().Add(-idle)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO playback_v3_attempts
			(playback_attempt_id, session_id, user_id, profile_id, requested_media_file_id, effective_media_file_id,
			 current_plan_id, current_plan, normalized_request, expires_at, updated_at)
			VALUES ($1, $2::uuid, $3, 'p-1', $4, $4, 'plan-1', '{}', '{}', NOW() + interval '1 hour', $5)`,
			uuid.NewString(), id, account, file, time.Now().Add(-idle)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	abandoned := insert(lifecyclePausedGrace + 5*time.Minute)
	stillPaused := insert(lifecyclePausedGrace - 5*time.Minute)

	store := &expiringPlanStore{}
	now := time.Now()
	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0))
	handler.PlanStoreV3 = store
	handler.sweepLifecycle(ctx, pool, now)

	expired := map[string]bool{}
	for _, id := range store.calls {
		expired[id] = true
	}
	if !expired[abandoned] {
		t.Fatalf("the paused row idle past its grace was not expired (expired %v)", store.calls)
	}
	if expired[stillPaused] {
		t.Fatalf("a paused row still inside its grace was expired")
	}
	// The window the claim is fenced on is the paused grace, not the shorter
	// playing one.
	wantIdle := now.Add(-lifecyclePausedGrace)
	if d := wantIdle.Sub(store.idle); d > time.Second || d < -time.Second {
		t.Fatalf("expiry idle bound = %v, want %v (paused grace)", store.idle, wantIdle)
	}
}

// seedAbandonedNativePlay stores a native play that started at 900 s an hour
// ago and went away. A reported one had its sample at lastPosition accepted
// through the plan store ten minutes ago; an unreported one (lastPosition 0)
// never sent a sample.
func seedAbandonedNativePlay(t *testing.T, ctx context.Context, pool *pgxpool.Pool, plans *planstore.Postgres, account, file int, session string, lastPosition float64, stalled bool) {
	t.Helper()
	facts, _ := json.Marshal(map[string]any{"session_id": session, "user_id": account, "profile_id": "p-1",
		"media_file_id": file, "play_method": "direct_play", "position_seconds": 900})
	if _, err := pool.Exec(ctx, `INSERT INTO playback_session_lifecycle
		(session_id, frontend, state, seq, user_id, profile_id, media_file_id, requested_media_file_id, started_at, updated_at, start_facts, activity_at)
		VALUES ($1, 'native', 'playing', nextval('playback_session_lifecycle_seq'), $2, 'p-1', $3, $3, NOW() - interval '1 hour', NOW() - interval '10 minutes', $4::jsonb, NOW() - interval '1 hour')`,
		session, account, file, string(facts)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO playback_v3_attempts
		(playback_attempt_id, session_id, user_id, profile_id, requested_media_file_id, effective_media_file_id,
		 current_plan_id, current_plan, normalized_request, expires_at, created_at, updated_at)
		VALUES ($1, $2::uuid, $3, 'p-1', $4, $4, 'plan-1', '{}', '{}', NOW() + interval '1 hour', NOW() - interval '1 hour', NOW() - interval '1 hour')`,
		uuid.NewString(), session, account, file); err != nil {
		t.Fatal(err)
	}
	if lastPosition > 0 {
		if _, err := plans.ApplyProgress(ctx, session, playback.ProgressSampleV3{Sequence: 75, Position: lastPosition}); err != nil {
			t.Fatal(err)
		}
		// Keep recent contact for a stalled play, but age its sample like the idle plays.
		var stamped bool
		if err := pool.QueryRow(ctx, `UPDATE playback_v3_attempts
			SET updated_at = CASE WHEN $2 THEN NOW() ELSE NOW() - interval '10 minutes' END,
			    last_sample = jsonb_set(last_sample, '{accepted_at}', to_jsonb((last_sample->>'accepted_at')::timestamptz - interval '10 minutes'))
			WHERE session_id = $1::uuid
			RETURNING last_sample IS NOT NULL`, session, stalled).Scan(&stamped); err != nil || !stamped {
			t.Fatalf("the accepted sample carries no accept time: stamped=%v err=%v", stamped, err)
		}
	}
}

// TestLifecycleSweepExpiryKeepsANewerResumePointDB pins issue #6122 on the
// path that broke: a native session no server holds expires through the
// sweep, on the first try and when the sweep finishes an expiry whose
// finalizer died. A newer play's resume point written after the session's
// last report stays, also when the session committed a replan after that
// write without reporting again; a session that reached the end still marks
// the item watched without moving that resume point. With no write since, the
// expiry still records the session's last position. Each play keeps its
// history row either way.
func TestLifecycleSweepExpiryKeepsANewerResumePointDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	provider := pgstore.NewPostgresProvider(pool)
	store, err := provider.ForUser(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateProfile(ctx, userstore.Profile{ID: "p-1", Name: "Viewer"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"admin_playback_history", "playback_session_lifecycle", "playback_v3_attempts",
			"playback_stop_commits", "user_watch_history", "user_watch_progress", "user_profiles"} {
			_, _ = pool.Exec(context.Background(), `DELETE FROM `+table+` WHERE user_id = $1`, account)
		}
	})
	plans := planstore.NewPostgres(pool)
	files := map[int]*models.MediaFile{}
	type play struct {
		item, session                                    string
		lastPosition, wantPosition                       float64
		newerPlay, retried, replanned, stalled           bool
		finished, cleared, savedHeartbeat, wantCompleted bool
	}
	plays := []*play{
		{item: "newer", lastPosition: 1095, newerPlay: true, wantCompleted: true},
		{item: "newer-retried", lastPosition: 1095, newerPlay: true, retried: true, wantCompleted: true},
		{item: "newer-then-replanned", lastPosition: 1095, newerPlay: true, replanned: true, wantCompleted: true},
		{item: "newer-unreported", newerPlay: true, wantCompleted: true},
		{item: "finished-then-newer", lastPosition: 1380, newerPlay: true, finished: true, wantPosition: 300, wantCompleted: true},
		{item: "finished-then-cleared", lastPosition: 1380, newerPlay: true, finished: true, cleared: true, wantCompleted: true},
		{item: "idle", lastPosition: 1095, wantPosition: 1095},
		{item: "threshold-changed", lastPosition: 1200, savedHeartbeat: true, retried: true, wantCompleted: true},
	}
	for _, p := range plays {
		file := lifecycleTestFile(t, ctx, pool)
		p.item = "episode:6122-" + p.item + "-" + uuid.NewString()
		files[file] = &models.MediaFile{ID: file, ContentID: p.item, Duration: 1384}
		p.session = uuid.NewString()
		seedAbandonedNativePlay(t, ctx, pool, plans, account, file, p.session, p.lastPosition, p.stalled)
		if err := store.SetProgressAt(ctx, "p-1", p.item, 600, 1384, false, time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if p.savedHeartbeat {
			// The heartbeat persisted at the default 90% threshold. A later
			// finalizer sees an 85% threshold and must clear this same sample.
			receipt, err := plans.ApplyProgress(ctx, p.session, playback.ProgressSampleV3{Sequence: 75, Position: p.lastPosition})
			if err != nil || receipt.Outcome != playback.ProgressReplayedV3 {
				t.Fatalf("replay = %+v, %v", receipt, err)
			}
			sample := userstore.PlaybackSample{SessionID: p.session, Sequence: 75, AcceptedAt: receipt.AcceptedAt}
			if written, _, err := userstore.WritePlaybackProgress(ctx, store, sample, "p-1", p.item, p.lastPosition, 1384, userstore.ProgressThresholds{}, userstore.VersionHints{FileID: file}); err != nil || !written {
				t.Fatalf("heartbeat written = %v, %v", written, err)
			}
		}
		if p.retried {
			// An earlier sweep stopped the attempt and its finalizer died.
			if stopped, err := plans.ExpireIdleAttempt(ctx, p.session, expiredStopID(p.session), time.Now().Add(-lifecyclePlayingGrace)); err != nil || !stopped {
				t.Fatalf("expire: stopped=%v err=%v", stopped, err)
			}
		}
		if p.newerPlay {
			at := time.Now().Add(-8 * time.Minute)
			if p.lastPosition == 0 {
				// Start read 900 s before transport preparation. The other
				// play finished before SaveAttempt inserted the attempt.
				at = time.Now().Add(-61 * time.Minute)
			}
			writeNewerPlay(t, store, "p-1", p.item, 1384, p.finished, p.cleared, at)
		}
		if p.replanned {
			// The session then switched plans without reporting progress.
			if _, err := pool.Exec(ctx, `UPDATE playback_v3_attempts SET current_plan_id = 'plan-2', updated_at = NOW() - interval '6 minutes'
				WHERE session_id = $1::uuid`, p.session); err != nil {
				t.Fatal(err)
			}
		}
	}

	h := NewPlaybackHandler(playback.NewSessionManager(0, 0), mapPlaybackFileResolver{files: files})
	h.PlanStoreV3 = plans
	h.AdminStore = NewPGPlaybackAdminStore(pool, nil)
	h.SettingsRepo = &mutablePlaybackSettingsV3{values: map[string]string{"playback.watched_threshold": "85"}}
	h.StoreProvider = provider
	h.sweepLifecycle(ctx, pool, time.Now())

	for _, p := range plays {
		var endReason string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(end_reason, '') FROM admin_playback_history WHERE session_id = $1`, p.session).Scan(&endReason); err != nil || endReason != string(PlaybackEndExpired) {
			t.Fatalf("%s: end = %q, %v; want expired", p.item, endReason, err)
		}
		progress, err := store.GetProgress(ctx, "p-1", p.item)
		if err != nil || progress == nil {
			t.Fatalf("%s: progress %+v, %v", p.item, progress, err)
		}
		if progress.PositionSeconds != p.wantPosition || progress.Completed != p.wantCompleted {
			t.Errorf("%s: progress = %v s completed=%t, want %v s completed=%t", p.item,
				progress.PositionSeconds, progress.Completed, p.wantPosition, p.wantCompleted)
		}
		var history int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM user_watch_history WHERE user_id = $1 AND media_item_id = $2`, account, p.item).Scan(&history); err != nil || history != 1 {
			t.Errorf("%s: %d history rows, %v; want the expired play's", p.item, history, err)
		}
	}
}

func TestLifecycleSweepRecoversExpiryWithoutSampleDB(t *testing.T) {
	ctx, pool, account := lifecycleTestDB(t)
	file := lifecycleTestFile(t, ctx, pool)
	plans := planstore.NewPostgres(pool)
	session := uuid.NewString()
	seedAbandonedNativePlay(t, ctx, pool, plans, account, file, session, 0, false)
	// The play started past the watched threshold and never reported.
	h := NewPlaybackHandler(playback.NewSessionManager(0, 0), testPlaybackFileResolver{file: &models.MediaFile{ID: file, ContentID: "movie", Duration: 950}})
	h.PlanStoreV3 = plans
	admin := NewPGPlaybackAdminStore(pool, nil)
	h.AdminStore = failingEndAdminStore{admin}
	h.sweepLifecycle(ctx, pool, time.Now())
	h.AdminStore = admin
	h.sweepLifecycle(ctx, pool, time.Now())
	var completed bool
	if err := pool.QueryRow(ctx, `SELECT completed FROM admin_playback_history WHERE session_id=$1`, session).Scan(&completed); err != nil || completed {
		t.Fatalf("recovered admin completion = %v, %v; want incomplete", completed, err)
	}
}

// failingEndAdminStore is the Postgres admin store whose end write always
// fails, as a NOT NULL violation does.
type failingEndAdminStore struct{ *PGPlaybackAdminStore }

func (failingEndAdminStore) RecordEnd(context.Context, AdminPlaybackHistoryEntry, string) (LifecycleTransition, bool, error) {
	return LifecycleTransition{}, false, errors.New("null value in column violates not-null constraint")
}

// overtakingStores runs before once, as the progress writer opens its store.
type overtakingStores struct {
	userstore.UserStoreProvider
	before func()
}

func (s *overtakingStores) ForUser(ctx context.Context, userID int) (userstore.UserStore, error) {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
	return s.UserStoreProvider.ForUser(ctx, userID)
}
