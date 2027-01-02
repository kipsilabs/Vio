package requests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lifecycleTestRepository gives each test its own schema holding copies of the
// migrated request tables, so the guarded writes run against the real columns
// and constraints without touching shared rows.
func lifecycleTestRepository(t *testing.T) (*Repository, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := fmt.Sprintf("request_lifecycle_%d", time.Now().UnixNano())
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err = admin.Exec(t.Context(), `CREATE SCHEMA `+quoted); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), `DROP SCHEMA `+quoted+` CASCADE`) })
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, table := range []string{"media_requests", "media_request_events", "media_request_targets", "request_integrations", "request_routing", "media_request_follows"} {
		if _, err = pool.Exec(t.Context(), `CREATE TABLE `+table+` (LIKE public.`+table+` INCLUDING ALL)`); err != nil {
			t.Fatalf("copy %s: %v", table, err)
		}
	}
	return NewRepository(pool, nil), pool
}

func insertLifecycleRequest(t *testing.T, repo *Repository, id string, userID, tmdbID int, status Status) *Request {
	t.Helper()
	req, err := repo.CreateRequest(t.Context(), CreateRequestRecord{
		ID:        id,
		Input:     CreateRequestInput{MediaType: MediaTypeMovie, TMDBID: tmdbID, Title: "Title " + id},
		Status:    status,
		Outcome:   OutcomeActive,
		Requester: Viewer{UserID: userID, ProfileID: "profile"},
	})
	if err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
	return req
}

func TestReplaceFailedIsScopedToRequesterDatabase(t *testing.T) {
	repo, pool := lifecycleTestRepository(t)
	ctx := t.Context()
	insertLifecycleRequest(t, repo, "mine-failed", 1, 303, StatusApproved)
	insertLifecycleRequest(t, repo, "theirs-failed", 2, 404, StatusApproved)
	// Two accounts' failed requests for one title can coexist; the active-title
	// unique index only covers active rows.
	if _, err := pool.Exec(ctx, `UPDATE media_requests SET outcome = 'failed', tmdb_id = 303`); err != nil {
		t.Fatal(err)
	}
	insertLifecycleRequest(t, repo, "mine-other-title", 1, 505, StatusApproved)
	if _, err := pool.Exec(ctx, `UPDATE media_requests SET outcome = 'failed' WHERE id = 'mine-other-title'`); err != nil {
		t.Fatal(err)
	}

	if _, err := repo.CreateRequest(ctx, CreateRequestRecord{
		ID:            "mine-again",
		Input:         CreateRequestInput{MediaType: MediaTypeMovie, TMDBID: 303, Title: "Again"},
		Status:        StatusPending,
		Outcome:       OutcomeActive,
		Requester:     Viewer{UserID: 1},
		ReplaceFailed: true,
		Quota:         &QuotaCheck{UserID: 1, WindowStart: time.Now().Add(-time.Hour), MaxRequests: 1},
	}); err != nil {
		t.Fatalf("re-request: %v", err)
	}
	if _, err := repo.GetRequest(ctx, "mine-failed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("requester's failed row: err = %v, want deleted", err)
	}
	if _, err := repo.GetRequest(ctx, "theirs-failed"); err != nil {
		t.Fatalf("other account's failed row: %v, want kept", err)
	}
	if _, err := repo.GetRequest(ctx, "mine-other-title"); err != nil {
		t.Fatalf("other title's failed row: %v, want kept", err)
	}

	// Failed requests did not count against the quota of one, and the
	// re-request now fills it.
	if _, err := repo.CreateRequest(ctx, CreateRequestRecord{
		ID:        "over-quota",
		Input:     CreateRequestInput{MediaType: MediaTypeMovie, TMDBID: 606, Title: "Over quota"},
		Status:    StatusPending,
		Outcome:   OutcomeActive,
		Requester: Viewer{UserID: 1},
		Quota:     &QuotaCheck{UserID: 1, WindowStart: time.Now().Add(-time.Hour), MaxRequests: 1},
	}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("request over the quota: err = %v, want ErrQuotaExceeded", err)
	}
}

func TestApproveTwiceSubmitsOnce(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusPending, Outcome: OutcomeActive}
	svc, router := newRoutedService(store)
	admin := Viewer{UserID: 1, IsAdmin: true}

	if _, err := svc.Approve(context.Background(), admin, "r1"); err != nil {
		t.Fatalf("first approve: %v", err)
	}
	if _, err := svc.Approve(context.Background(), admin, "r1"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second approve: err = %v, want ErrInvalidState", err)
	}
	if router.fulfillCalls != 1 {
		t.Fatalf("fulfill calls = %d, want 1", router.fulfillCalls)
	}
}

func TestApproveKeepsApprovalWhenSubmissionFails(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusPending, Outcome: OutcomeActive}
	router := &fakeRouterProvider{fulfillErr: ErrIntegrationUnreachable}
	svc := newTestService(store)
	svc.SetRouterProvider(router)

	req, err := svc.Approve(context.Background(), Viewer{UserID: 1, IsAdmin: true}, "r1")
	if err != nil {
		t.Fatalf("Approve returned error: %v", err)
	}
	if req.Status != StatusApproved || req.Outcome != OutcomeActive {
		t.Fatalf("request = %s/%s, want approved/active", req.Status, req.Outcome)
	}
	if req.LastError == "" || req.NextSubmitAt == nil {
		t.Fatalf("request = %+v, want the failure recorded and a retry scheduled", req)
	}

	// A reconcile pass during the backoff does not call the router again.
	if _, err := svc.submitApprovedRequest(context.Background(), *req, Viewer{}, nil); err != nil {
		t.Fatalf("resubmit during backoff: %v", err)
	}
	if router.fulfillCalls != 1 {
		t.Fatalf("fulfill calls = %d, want 1 (backoff not elapsed)", router.fulfillCalls)
	}
}

// lapsingRouter succeeds, but while the call is in flight its claim lapses and
// meanwhile changes the request as another actor would.
type lapsingRouter struct {
	*fakeRouterProvider
	store     *fakeStore
	meanwhile func(req *Request)
}

func (r lapsingRouter) Fulfill(ctx context.Context, installationID int, capabilityID string, req Request, qualities []Quality, conns []ResolvedRouterConnection) ([]RouterTarget, string, error) {
	r.store.mu.Lock()
	r.meanwhile(r.store.requests[req.ID])
	r.store.mu.Unlock()
	return r.fakeRouterProvider.Fulfill(ctx, installationID, capabilityID, req, qualities, conns)
}

func TestSubmitSuccessWithExpiredLeaseIsDropped(t *testing.T) {
	for _, tc := range []struct {
		name      string
		meanwhile func(req *Request)
		want      func(req *Request) bool
	}{
		{
			name: "withdrawn",
			meanwhile: func(req *Request) {
				req.SubmitLeaseUntil = nil
				req.Outcome = OutcomeCancelled
			},
			want: func(req *Request) bool { return req.Outcome == OutcomeCancelled },
		},
		{
			name: "claimed again",
			meanwhile: func(req *Request) {
				newer := time.Now().Add(time.Hour)
				req.SubmitLeaseUntil = &newer
			},
			want: func(req *Request) bool {
				return req.Status == StatusApproved && req.Outcome == OutcomeActive && req.SubmitLeaseUntil != nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			store.integrations = []Integration{routerInst("router-1")}
			store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusApproved, Outcome: OutcomeActive}
			svc := newTestService(store)
			svc.SetRouterProvider(lapsingRouter{&fakeRouterProvider{}, store, tc.meanwhile})

			req, err := svc.submitApprovedRequest(context.Background(), *store.requests["r1"], Viewer{}, nil)
			if err != nil {
				t.Fatalf("submit: %v", err)
			}
			if !tc.want(req) {
				t.Fatalf("request = %+v, want the state the other actor left", req)
			}
			if targets := store.targets["r1"]; len(targets) != 0 {
				t.Fatalf("targets = %+v, want none recorded by the stale attempt", targets)
			}
		})
	}
}

// DeleteTarget and RecomputeStatus write only while the caller's claim holds
// the request, as RecordSubmission does (#4184).
func TestClaimedTargetWritesNeedTheClaimDatabase(t *testing.T) {
	repo, pool := lifecycleTestRepository(t)
	ctx := t.Context()
	insertLifecycleRequest(t, repo, "r1", 1, 101, StatusApproved)
	if _, err := pool.Exec(ctx, `INSERT INTO media_request_targets (request_id, quality, status, last_error)
		VALUES ('r1', '1080p', 'completed', ''), ('r1', '2160p', 'failed', 'radarr 4k unreachable')`); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := repo.ClaimSubmission(ctx, "r1", time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	lease, stale := *claimed.SubmitLeaseUntil, claimed.SubmitLeaseUntil.Add(-time.Second)
	targets, err := repo.ListTargets(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	var failedID int64
	for _, target := range targets {
		if target.Status == StatusFailed {
			failedID = target.ID
		}
	}

	if err := repo.DeleteTarget(ctx, "r1", failedID, stale); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("delete with a stale lease: err = %v, want ErrInvalidState", err)
	}
	if _, err := repo.RecomputeStatus(ctx, "r1", stale, Viewer{}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("recompute with a stale lease: err = %v, want ErrInvalidState", err)
	}
	if got, err := repo.ListTargets(ctx, "r1"); err != nil || len(got) != 2 {
		t.Fatalf("after stale writes: targets = %+v err = %v, want both kept", got, err)
	}
	if got, err := repo.GetRequest(ctx, "r1"); err != nil || got.Status != StatusApproved {
		t.Fatalf("after stale writes: request = %+v err = %v, want approved", got, err)
	}

	if err := repo.DeleteTarget(ctx, "r1", failedID, lease); err != nil {
		t.Fatalf("delete with the lease: %v", err)
	}
	if err := repo.DeleteTarget(ctx, "r1", failedID, lease); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete again: err = %v, want ErrNotFound", err)
	}
	req, err := repo.RecomputeStatus(ctx, "r1", lease, Viewer{})
	if err != nil {
		t.Fatalf("recompute with the lease: %v", err)
	}
	if req.Status != StatusCompleted || req.Outcome != OutcomeActive {
		t.Fatalf("request = %s/%s, want completed/active", req.Status, req.Outcome)
	}
}

func TestDeleteFailedRequestDatabase(t *testing.T) {
	repo, pool := lifecycleTestRepository(t)
	ctx := t.Context()
	insertLifecycleRequest(t, repo, "failed", 1, 101, StatusApproved)
	insertLifecycleRequest(t, repo, "partly-delivered", 1, 102, StatusApproved)
	insertLifecycleRequest(t, repo, "active", 1, 103, StatusApproved)
	if _, err := pool.Exec(ctx, `UPDATE media_requests SET outcome = 'failed' WHERE id <> 'active'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO media_request_targets (request_id, quality, status)
		VALUES ('partly-delivered', '1080p', 'completed'), ('partly-delivered', '2160p', 'failed')`); err != nil {
		t.Fatal(err)
	}

	if err := repo.DeleteFailed(ctx, "failed"); err != nil {
		t.Fatalf("delete failed request: %v", err)
	}
	if _, err := repo.GetRequest(ctx, "failed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed request after delete: err = %v, want ErrNotFound", err)
	}
	for _, id := range []string{"partly-delivered", "active"} {
		if err := repo.DeleteFailed(ctx, id); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("delete %s: err = %v, want ErrInvalidState", id, err)
		}
		if _, err := repo.GetRequest(ctx, id); err != nil {
			t.Fatalf("%s after refused delete: %v, want kept", id, err)
		}
	}
	if err := repo.DeleteFailed(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing: err = %v, want ErrNotFound", err)
	}
}

func TestSubmitApprovedMarksFailedAfterLastAttempt(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	store.requests["r1"] = &Request{
		ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusApproved, Outcome: OutcomeActive,
		SubmitAttempts: maxSubmitAttempts - 1,
	}
	svc := newTestService(store)
	svc.SetRouterProvider(&fakeRouterProvider{fulfillErr: errors.New("radarr: connection refused")})

	req, err := svc.submitApprovedRequest(context.Background(), *store.requests["r1"], Viewer{}, nil)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if req.Outcome != OutcomeFailed || req.LastError != "radarr: connection refused" {
		t.Fatalf("request = %+v, want failed with the last error", req)
	}
}

func TestCreateRequestReplacesOwnFailedRequestAtQuota(t *testing.T) {
	store := newFakeStore()
	store.settings.GlobalMaxRequests = 1
	now := time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)
	// The failed request fills the user's only slot; re-requesting the same
	// title replaces it, so it must not count against the re-request.
	store.requests["mine-failed"] = &Request{
		ID: "mine-failed", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusApproved,
		Outcome: OutcomeFailed, RequestedByUserID: 1, CreatedAt: now,
	}
	svc := newTestService(store)

	req, err := svc.CreateRequest(context.Background(), testViewer(1), fightClubInput)
	if err != nil {
		t.Fatalf("CreateRequest returned error: %v", err)
	}
	if req.Status != StatusPending {
		t.Fatalf("request = %+v, want a new pending request", req)
	}
	if _, ok := store.requests["mine-failed"]; ok {
		t.Fatal("the failed request was not replaced")
	}
}

func TestSubmitKeepsFailedTargetWhenEntitlementLookupFails(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusQueued, Outcome: OutcomeFailed}
	store.targets = map[string][]Target{"r1": {
		{ID: 1, RequestID: "r1", IntegrationID: "router-1", Quality: Quality1080p, Status: StatusCompleted},
		{ID: 2, RequestID: "r1", Quality: Quality2160p, Status: StatusFailed, LastError: "radarr 4k unreachable"},
	}}
	store.targetSeq = 2
	svc := newTestService(store)
	svc.SetRouterProvider(&fakeRouterProvider{})
	svc.SetEntitlementResolver(failingCeiling{})

	if _, err := svc.Retry(context.Background(), Viewer{UserID: 1, IsAdmin: true}, "r1"); err != nil {
		t.Fatalf("Retry returned error: %v", err)
	}
	targets, _ := store.ListTargets(context.Background(), "r1")
	if len(targets) != 2 {
		t.Fatalf("targets = %+v, want the failed 4K target kept after a failed entitlement lookup", targets)
	}
}

func TestSubmitBackoff(t *testing.T) {
	for attempts, want := range map[int]time.Duration{
		1:  5 * time.Minute,
		2:  10 * time.Minute,
		3:  20 * time.Minute,
		4:  40 * time.Minute,
		5:  time.Hour,
		10: time.Hour,
	} {
		if got := submitBackoff(attempts); got != want {
			t.Errorf("submitBackoff(%d) = %s, want %s", attempts, got, want)
		}
	}
}

// Issue #582: after the 4K tier is turned off, Retry must drop the failed 4K
// target instead of leaving the request failed next to a finished 1080p copy.
func TestRetryDropsFailedTargetForUnwantedQuality(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusQueued, Outcome: OutcomeFailed}
	store.targets = map[string][]Target{"r1": {
		{ID: 1, RequestID: "r1", IntegrationID: "router-1", Quality: Quality1080p, Status: StatusCompleted},
		{ID: 2, RequestID: "r1", Quality: Quality2160p, Status: StatusFailed, LastError: msgNoTargetForQuality},
	}}
	store.targetSeq = 2
	svc, router := newRoutedService(store)
	svc.SetEntitlementResolver(fixedCeiling{q: "1080p"})

	req, err := svc.Retry(context.Background(), Viewer{UserID: 1, IsAdmin: true}, "r1")
	if err != nil {
		t.Fatalf("Retry returned error: %v", err)
	}
	if router.fulfillCalls != 0 {
		t.Fatalf("fulfill calls = %d, want 0 (nothing left to send)", router.fulfillCalls)
	}
	if req.Status != StatusCompleted || req.Outcome != OutcomeActive {
		t.Fatalf("request = %s/%s, want completed/active", req.Status, req.Outcome)
	}
	targets, _ := store.ListTargets(context.Background(), "r1")
	if len(targets) != 1 || targets[0].Quality != Quality1080p {
		t.Fatalf("targets = %+v, want only the 1080p target", targets)
	}
}

func TestReconcileStampsEveryCandidate(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	store.candidates = []*Request{
		{ID: "ok", MediaType: MediaTypeMovie, TMDBID: 1, Status: StatusQueued, Outcome: OutcomeActive},
		{ID: "broken", MediaType: MediaTypeMovie, TMDBID: 2, Status: StatusQueued, Outcome: OutcomeActive},
	}
	store.targets = map[string][]Target{
		"ok":     {{ID: 1, RequestID: "ok", IntegrationID: "router-1", Quality: Quality1080p, Status: StatusQueued}},
		"broken": {{ID: 2, RequestID: "broken", IntegrationID: "router-1", Quality: Quality1080p, Status: StatusQueued}},
	}
	svc := newTestService(store)
	svc.SetRouterProvider(&fakeRouterProvider{statusErr: errors.New("sonarr timeout")})

	result, err := svc.ReconcileRequests(context.Background(), 10)
	if err != nil {
		t.Fatalf("ReconcileRequests: %v", err)
	}
	if result.Errors != 2 {
		t.Fatalf("errors = %d, want 2", result.Errors)
	}
	if len(store.reconciled) != 2 {
		t.Fatalf("stamped = %v, want both candidates stamped even though they errored", store.reconciled)
	}
}

func TestRequestState(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  Request
		want State
	}{
		{"pending", Request{Status: StatusPending, Outcome: OutcomeActive}, StatePending},
		{"approved", Request{Status: StatusApproved, Outcome: OutcomeActive}, StateApproved},
		{"queued", Request{Status: StatusQueued, Outcome: OutcomeActive}, StateProcessing},
		{"downloading", Request{Status: StatusDownloading, Outcome: OutcomeActive}, StateProcessing},
		{"downloaded, not scanned in yet", Request{Status: StatusCompleted, Outcome: OutcomeActive}, StateProcessing},
		{"in the library", Request{Status: StatusCompleted, Outcome: OutcomeActive, LibraryContentID: "movie-tmdb-1"}, StateAvailable},
		{"declined", Request{Status: StatusPending, Outcome: OutcomeDeclined}, StateDeclined},
		{"withdrawn", Request{Status: StatusPending, Outcome: OutcomeCancelled}, StateCancelled},
		// A failed request keeps whatever status it failed at.
		{"failed after queueing", Request{Status: StatusQueued, Outcome: OutcomeFailed}, StateFailed},
	} {
		if got := tc.req.State(); got != tc.want {
			t.Errorf("%s: State() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A plugin read that fails once while Retry picks the servers leaves out one
// that needs no API key. With an HD server left, the read succeeding afterwards
// must not make Retry take 4K for unwanted and drop its failure. With no server
// left, Retry is put off rather than failed again.
func TestRetryWhenPluginReadFailsOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keyless string
		uhd     bool
		status  Status
		outcome Outcome
	}{
		{"4K server left out", "radarr-4k", true, StatusQueued, OutcomeFailed},
		{"only server left out", "radarr-hd", false, StatusApproved, OutcomeActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			hd := routerInst("radarr-hd")
			hd.PluginConfig = map[string]any{"service_kind": "radarr", "is_default": true}
			store.integrations = []Integration{hd}
			if tc.uhd {
				uhd := routerInst("radarr-4k")
				uhd.PluginConfig = map[string]any{"service_kind": "radarr", "is_default_4k": true}
				store.integrations = append(store.integrations, uhd)
			}
			for i := range store.integrations {
				if store.integrations[i].ID == tc.keyless {
					store.integrations[i].APIKeyRef = ""
				}
			}
			store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusQueued, Outcome: OutcomeFailed}
			store.targets = map[string][]Target{"r1": {
				{ID: 1, RequestID: "r1", IntegrationID: "radarr-hd", Quality: Quality1080p, Status: StatusCompleted},
				{ID: 2, RequestID: "r1", Quality: Quality2160p, Status: StatusFailed, LastError: msgNoTargetForQuality},
			}}
			store.targetSeq = 2
			svc, router := newRoutedService(store)
			svc.SetEntitlementResolver(fixedCeiling{})
			router.keyOptional = map[int]bool{1: true}
			router.featuresErrOnce = errors.New("plugin restarting")

			req, err := svc.Retry(context.Background(), Viewer{UserID: 1, IsAdmin: true}, "r1")
			if err != nil {
				t.Fatalf("Retry returned error: %v", err)
			}
			if req.Status != tc.status || req.Outcome != tc.outcome || len(store.targets["r1"]) != 2 {
				t.Fatalf("request = %s/%s with targets %+v, want %s/%s with both", req.Status, req.Outcome, store.targets["r1"], tc.status, tc.outcome)
			}
		})
	}
}

// Standard routing leaves a disabled server out as if its quality were turned
// off. A failure is kept while the server for its quality may come back, and
// dropped once there is none.
func TestReconcileKeepsFailedTargetOfDisabledServer(t *testing.T) {
	for _, tc := range []struct {
		name            string
		failed, live    Quality
		hdOff, uhdOff   bool
		noUHD, wantKept bool
	}{
		{name: "4K server disabled", failed: Quality2160p, live: Quality1080p, uhdOff: true, wantKept: true},
		{name: "HD server disabled", failed: Quality1080p, live: Quality2160p, hdOff: true, wantKept: true},
		{name: "no 4K server", failed: Quality2160p, live: Quality1080p, noUHD: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			hd, uhd := routerInst("radarr-hd"), routerInst("radarr-4k")
			hd.PluginConfig = map[string]any{"service_kind": "radarr", "is_default": true}
			uhd.PluginConfig = map[string]any{"service_kind": "radarr", "is_default_4k": true}
			hd.Enabled, uhd.Enabled = !tc.hdOff, !tc.uhdOff
			store.integrations = []Integration{hd}
			if !tc.noUHD {
				store.integrations = append(store.integrations, uhd)
			}
			req := &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusQueued, Outcome: OutcomeActive, RoutingFacts: capturedFacts(RoutingFacts{})}
			store.requests["r1"] = req
			store.candidates = []*Request{req}
			store.targets = map[string][]Target{"r1": {
				{ID: 1, RequestID: "r1", Quality: tc.live, Status: StatusQueued},
				{ID: 2, RequestID: "r1", Quality: tc.failed, Status: StatusFailed, LastError: "refused"},
			}}
			svc, _ := newRoutedService(store)
			svc.store = standardStore{store}
			svc.SetEntitlementResolver(fixedCeiling{})

			if _, err := svc.ReconcileRequests(context.Background(), 10); err != nil {
				t.Fatal(err)
			}
			if kept := len(store.targets["r1"]) == 2; kept != tc.wantKept {
				t.Fatalf("targets = %+v, failure kept = %v, want %v", store.targets["r1"], kept, tc.wantKept)
			}
		})
	}
}

// standardStore is a fakeStore whose routing mode is Standard.
type standardStore struct{ *fakeStore }

func (standardStore) GetRoutingSettings(context.Context) (RoutingSettings, error) {
	return RoutingSettings{Mode: RoutingStandard}, nil
}

func (standardStore) UpdateRoutingModeConditional(context.Context, RoutingMode, int64) (RoutingSettings, error) {
	return RoutingSettings{}, errors.New("not used")
}

// ceilingFunc is an entitlement resolver with no limit that runs itself on
// each lookup, to change something while a pass is deciding.
type ceilingFunc func()

func (f ceilingFunc) MaxPlaybackQuality(context.Context, int, string) (string, error) {
	f()
	return "", nil
}

// Issue #6558: once a request no longer wants its failed 4K target, reconcile
// drops it while the HD copy is still on its way, so the request completes
// with that copy instead of failing until an admin presses Retry. A failure
// the request still wants, or may still want, is kept.
func TestReconcileDropsFailedTargetForUnwantedQuality(t *testing.T) {
	noLimit := fixedCeiling{}
	for _, tc := range []struct {
		name string
		// uhd is the Everything else route's 4K destination; unrouted
		// leaves routing to the plugin, whose usable server is HD only.
		uhd      RouteDestination
		unrouted bool
		// keyless adds a 4K server with no API key. noFacts leaves out the
		// routing facts another route needs, while TMDB does not answer.
		keyless bool
		noFacts bool
		ceiling EntitlementResolver
		// gone fails the 4K target because its server was deleted.
		gone bool
		// restored has an admin give 4K its destination back once the pass
		// has read the routes.
		restored bool
		// stalled has the library complete the HD target, not the router.
		stalled bool
		dropped bool
	}{
		{name: "4K destination removed", ceiling: noLimit, dropped: true},
		{name: "4K destination removed, HD completed by the library", ceiling: noLimit, stalled: true, dropped: true},
		{name: "no 4K server, plugin routes", unrouted: true, ceiling: noLimit, dropped: true},
		{name: "4K still wanted", uhd: RouteDestination{IntegrationID: "radarr-4k"}, ceiling: noLimit},
		{name: "requester's limit unknown", uhd: RouteDestination{IntegrationID: "radarr-4k"}, ceiling: failingCeiling{}},
		{name: "4K server has no API key, plugin routes", unrouted: true, keyless: true, ceiling: noLimit},
		{name: "routing facts unreadable", noFacts: true, ceiling: noLimit},
		{name: "4K server deleted", gone: true, ceiling: noLimit},
		{name: "4K restored during the pass", restored: true, ceiling: noLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			hd := routerInst("radarr-hd")
			hd.PluginConfig = map[string]any{"service_kind": "radarr", "is_default": true}
			store.integrations = []Integration{hd}
			if !tc.unrouted {
				store.integrations = append(store.integrations, routerInst("radarr-4k"))
				store.routes = []Route{{ID: "fallback", MediaType: MediaTypeMovie, Name: "Everything else", Enabled: true, IsFallback: true, HD: RouteDestination{IntegrationID: "radarr-hd"}, UHD: tc.uhd}}
			}
			if tc.keyless {
				uhd := routerInst("radarr-4k")
				uhd.APIKeyRef = ""
				uhd.PluginConfig = map[string]any{"service_kind": "radarr", "is_default_4k": true}
				store.integrations = append(store.integrations, uhd)
			}
			store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusQueued, Outcome: OutcomeActive, RoutingFacts: capturedFacts(RoutingFacts{})}
			if tc.noFacts {
				store.requests["r1"].RoutingFacts = RoutingFacts{}
				store.routes = append(store.routes, Route{ID: "anime", MediaType: MediaTypeMovie, Name: "Anime", Enabled: true,
					Conditions: RouteConditions{Anime: boolPtr(true)}, UHD: RouteDestination{IntegrationID: "radarr-4k"}})
			}
			store.candidates = []*Request{store.requests["r1"]}
			svc, router := newRoutedService(store)
			store.targets = map[string][]Target{"r1": {
				{ID: 1, RequestID: "r1", IntegrationID: "radarr-hd", Quality: Quality1080p, Status: StatusQueued, UpdatedAt: svc.now()},
				{ID: 2, RequestID: "r1", Quality: Quality2160p, Status: StatusFailed, LastError: msgNoTargetForQuality},
			}}
			if tc.gone {
				store.targets["r1"][1].LastError = msgServerDeleted
			}
			svc.SetEntitlementResolver(tc.ceiling)
			if tc.restored {
				svc.SetEntitlementResolver(ceilingFunc(func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					store.routes[0].UHD = RouteDestination{IntegrationID: "radarr-4k"}
				}))
			}
			if tc.stalled {
				store.targets["r1"][0].UpdatedAt = svc.now().Add(-2 * stalledTargetHorizon)
				svc.presence = &fakePresence{available: map[MediaType]map[int]bool{MediaTypeMovie: {550: true}}}
			} else {
				router.statuses = []RouterTargetStatus{{Quality: Quality1080p, ConnectionID: "radarr-hd", Status: StatusCompleted}}
			}

			if _, err := svc.ReconcileRequests(context.Background(), 10); err != nil {
				t.Fatal(err)
			}
			wantStatus, wantOutcome, wantTargets := StatusQueued, OutcomeFailed, 2
			if tc.dropped {
				wantStatus, wantOutcome, wantTargets = StatusCompleted, OutcomeActive, 1
			}
			got := store.requests["r1"]
			if got.Status != wantStatus || got.Outcome != wantOutcome || len(store.targets["r1"]) != wantTargets {
				t.Fatalf("request = %s/%s with targets %+v, want %s/%s with %d", got.Status, got.Outcome, store.targets["r1"], wantStatus, wantOutcome, wantTargets)
			}
		})
	}
}

// reclaimingRouter fails every submission and, while the call is in flight,
// lets the claim lapse and another server claim the request again.
type reclaimingRouter struct {
	*fakeRouterProvider
	store *fakeStore
}

func (r reclaimingRouter) Fulfill(ctx context.Context, installationID int, capabilityID string, req Request, qualities []Quality, conns []ResolvedRouterConnection) ([]RouterTarget, string, error) {
	r.store.mu.Lock()
	newer := time.Now().Add(time.Hour)
	r.store.requests[req.ID].SubmitLeaseUntil = &newer
	r.store.mu.Unlock()
	return r.fakeRouterProvider.Fulfill(ctx, installationID, capabilityID, req, qualities, conns)
}

func TestSubmitLastAttemptWithExpiredLeaseLeavesNewerClaim(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	store.requests["r1"] = &Request{
		ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusApproved, Outcome: OutcomeActive,
		SubmitAttempts: maxSubmitAttempts - 1,
	}
	svc := newTestService(store)
	svc.SetRouterProvider(reclaimingRouter{&fakeRouterProvider{fulfillErr: errors.New("radarr: connection refused")}, store})

	req, err := svc.submitApprovedRequest(context.Background(), *store.requests["r1"], Viewer{}, nil)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if req.Outcome != OutcomeActive || req.Status != StatusApproved || req.LastError != "" {
		t.Fatalf("request = %+v, want the newer claim's request left approved/active", req)
	}
}

func TestApproveSubmitsWithOnlyDefaultVirtualRouter(t *testing.T) {
	// No integration row serves the media type, but the implicit core
	// virtual router is active: approval must still submit instead of
	// parking the request approved forever.
	store := newFakeStore()
	store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Title: "T", Status: StatusPending, Outcome: OutcomeActive}
	router := &fakeRouterProvider{}
	svc := newTestService(store)
	svc.SetRouterProvider(router)
	svc.SetDefaultVirtualRouter(func() bool { return true })

	req, err := svc.Approve(context.Background(), Viewer{UserID: 1, IsAdmin: true}, "r1")
	if err != nil {
		t.Fatalf("Approve returned error: %v", err)
	}
	if router.fulfillCalls != 1 {
		t.Fatalf("fulfill calls = %d, want 1", router.fulfillCalls)
	}
	if req.Status == StatusPending {
		t.Fatalf("request = %s/%s, want it submitted past pending", req.Status, req.Outcome)
	}
}

func TestApproveWaitsForLibraryWithNoRouterAtAll(t *testing.T) {
	// Neither integration rows nor the default virtual router: the
	// request stays approved for the reconcile pass, as before.
	store := newFakeStore()
	store.requests["r1"] = &Request{ID: "r1", MediaType: MediaTypeMovie, TMDBID: 550, Title: "T", Status: StatusPending, Outcome: OutcomeActive}
	router := &fakeRouterProvider{}
	svc := newTestService(store)
	svc.SetRouterProvider(router)

	req, err := svc.Approve(context.Background(), Viewer{UserID: 1, IsAdmin: true}, "r1")
	if err != nil {
		t.Fatalf("Approve returned error: %v", err)
	}
	if router.fulfillCalls != 0 {
		t.Fatalf("fulfill calls = %d, want 0", router.fulfillCalls)
	}
	if req.Status != StatusApproved || req.Outcome != OutcomeActive {
		t.Fatalf("request = %s/%s, want approved/active", req.Status, req.Outcome)
	}
}

// DeleteUnwantedTargets removes only the targets it is given that are still
// failed, so a failure a Retry records meanwhile is kept, and only while the
// request is still queued or downloading: it locks the request first, so when
// the last live target settles the request meanwhile, the failure that settled
// it is kept.
func TestDeleteUnwantedTargetsDatabase(t *testing.T) {
	repo, pool := lifecycleTestRepository(t)
	ctx := t.Context()
	ids := map[string][]int64{}
	for i, id := range []string{"open", "settling"} {
		insertLifecycleRequest(t, repo, id, 1, 101+i, StatusApproved)
		if _, err := pool.Exec(ctx, `UPDATE media_requests SET status = 'queued' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		for _, target := range []Target{
			{RequestID: id, Quality: Quality1080p, Status: StatusQueued},
			{RequestID: id, Quality: Quality2160p, Status: StatusFailed, LastError: "radarr 4k unreachable"},
		} {
			created, err := repo.CreateTarget(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			ids[id] = append(ids[id], created.ID)
		}
	}
	// A Retry replaces the failed target after the pass read it.
	stale := ids["open"]
	if _, err := pool.Exec(ctx, `DELETE FROM media_request_targets WHERE id = $1`, stale[1]); err != nil {
		t.Fatal(err)
	}
	retried, err := repo.CreateTarget(ctx, Target{RequestID: "open", Quality: Quality2160p, Status: StatusFailed, LastError: "radarr 4k refused"})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		ids  []int64
		left int
	}{
		{stale, 2}, // the live target is not failed, and the other was replaced
		{[]int64{retried.ID}, 1},
	} {
		if err := repo.DeleteUnwantedTargets(ctx, "open", step.ids); err != nil {
			t.Fatal(err)
		}
		if got, err := repo.ListTargets(ctx, "open"); err != nil || len(got) != step.left {
			t.Fatalf("deleting %v: targets = %+v err = %v, want %d", step.ids, got, err, step.left)
		}
	}

	settle, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = settle.Rollback(ctx) }()
	if _, err := settle.Exec(ctx, `UPDATE media_requests SET outcome = 'failed' WHERE id = 'settling'`); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- repo.DeleteUnwantedTargets(ctx, "settling", ids["settling"]) }()
	// Wait until the delete is blocked by settle itself: tests sharing the
	// Postgres server can have lock waits of their own.
	settlePID := settle.Conn().PgConn().PID()
	for blocked := false; !blocked; {
		select {
		case err := <-deleted:
			t.Fatalf("delete finished while the request was being settled (err = %v); want it to wait for the request lock", err)
		default:
		}
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, settlePID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		runtime.Gosched()
	}
	if err := settle.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if got, err := repo.ListTargets(ctx, "settling"); err != nil || len(got) != 2 {
		t.Fatalf("targets of the failed request = %+v err = %v, want both kept", got, err)
	}
}

// Issue #5496: a disabled server is never asked about its targets again, so
// refusing its delete while targets are queued or downloading left no way out.
// Deleting a disabled server fails those targets instead, so their requests
// can be retried elsewhere; an enabled server still refuses, and says why.
func TestDeleteServerWithLiveTargetsDatabase(t *testing.T) {
	repo, pool := routerRebindRepository(t)
	ctx := t.Context()
	installRouterPlugin(t, pool, 1, "silo.requests.seerr", "seerr")
	if _, err := pool.Exec(ctx, `INSERT INTO request_integrations (id, name, capability_id, installation_id, enabled)
		VALUES ('off', 'Off', 'seerr', 1, false), ('on', 'On', 'seerr', 1, true)`); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"downloading", "queued", "mixed", "done", "elsewhere"} {
		insertLifecycleRequest(t, repo, id, 1, 101+i, StatusApproved)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO media_request_targets (request_id, integration_id, quality, status) VALUES
		('downloading', 'off', '1080p', 'downloading'),
		('queued', 'off', '1080p', 'queued'),
		('mixed', 'off', '1080p', 'downloading'),
		('mixed', 'on', '2160p', 'completed'),
		('done', 'off', '1080p', 'completed'),
		('elsewhere', 'on', '1080p', 'downloading')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE media_requests SET status = CASE id
		WHEN 'queued' THEN 'queued' WHEN 'done' THEN 'completed' ELSE 'downloading' END`); err != nil {
		t.Fatal(err)
	}

	// While a route still sends to the enabled server, the route is what the
	// admin must change: disabling the server would not let the delete through.
	if _, err := pool.Exec(ctx, `INSERT INTO request_routes (id, media_type, position, name, hd_integration_id)
		VALUES ('to-on', 'movie', 1, 'Movies', 'on')`); err != nil {
		t.Fatal(err)
	}
	err := repo.DeleteIntegrationConditional(ctx, "on", -1)
	if refused, ok := errors.AsType[*ValidationError](err); !ok || !strings.Contains(refused.FormError, "Routing still sends") {
		t.Fatalf("delete routed enabled server: err = %v, want the routing refusal", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM request_routes`); err != nil {
		t.Fatal(err)
	}

	// The enabled server can still finish its download, so it is kept, with
	// a reason the admin can act on.
	err = repo.DeleteIntegrationConditional(ctx, "on", -1)
	blocked, ok := errors.AsType[*InvalidStateError](err)
	if !ok || !errors.Is(err, ErrInvalidState) || !strings.Contains(blocked.Detail, "1 request is still in progress") {
		t.Fatalf("delete enabled server: err = %v, want an invalid state naming 1 request in progress", err)
	}

	if err := repo.DeleteIntegrationConditional(ctx, "off", -1); err != nil {
		t.Fatalf("delete disabled server with live targets: %v", err)
	}
	if _, err := repo.GetIntegration(ctx, "off"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled server after delete: err = %v, want ErrNotFound", err)
	}
	want := map[string]struct {
		status  Status
		outcome Outcome
	}{
		"downloading": {StatusQueued, OutcomeFailed},
		"queued":      {StatusQueued, OutcomeFailed},
		"mixed":       {StatusQueued, OutcomeFailed},
		"done":        {StatusCompleted, OutcomeActive},
		"elsewhere":   {StatusDownloading, OutcomeActive},
	}
	for id, w := range want {
		req, err := repo.GetRequest(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if req.Status != w.status || req.Outcome != w.outcome {
			t.Errorf("%s = %s/%s, want %s/%s", id, req.Status, req.Outcome, w.status, w.outcome)
		}
	}
	targets, err := repo.ListTargets(ctx, "downloading")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Status != StatusFailed || targets[0].LastError == "" {
		t.Fatalf("downloading's target = %+v, want failed with a reason", targets)
	}
}
