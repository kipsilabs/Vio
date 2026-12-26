package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/metadata/tmdb"
	"github.com/Silo-Server/silo-server/internal/models"
)

func TestCreateRequestConcurrentSubmissionsRespectQuota(t *testing.T) {
	const (
		maxRequests = 5
		goroutines  = 20
	)
	store := newFakeStore()
	store.settings.RequestsEnabled = true
	store.settings.GlobalMaxRequests = maxRequests
	service := newTestService(store)

	var (
		wg         sync.WaitGroup
		successMu  sync.Mutex
		successes  int
		quotaFails int
	)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(tmdbID int) {
			defer wg.Done()
			_, err := service.CreateRequest(context.Background(), testViewer(1), CreateRequestInput{
				MediaType: MediaTypeMovie,
				TMDBID:    tmdbID,
				Title:     "Title",
			})
			successMu.Lock()
			defer successMu.Unlock()
			if err == nil {
				successes++
				return
			}
			var quota QuotaError
			if errors.As(err, &quota) {
				quotaFails++
			}
		}(1000 + i)
	}
	wg.Wait()

	if successes != maxRequests {
		t.Fatalf("successful creations = %d, want %d", successes, maxRequests)
	}
	if successes+quotaFails != goroutines {
		t.Fatalf("non-quota errors: successes=%d quotaFails=%d total=%d", successes, quotaFails, goroutines)
	}
	if len(store.created) != maxRequests {
		t.Fatalf("stored creations = %d, want %d", len(store.created), maxRequests)
	}
}

func TestCreateRequestAutoApprovalSubmitsMovie(t *testing.T) {
	store := newFakeStore()
	store.settings.RequestsEnabled = true
	store.settings.GlobalAutoApprovalEnabled = true
	// The repo decrypts api_key_ref on read, so the connection carries the literal
	// key here (no host-side secret resolution).
	store.integrations = []Integration{autoApproveRouterInst("router-1", "radarr-key")}
	service, router := newRoutedService(store)
	work := &deferredEnrichment{}
	service.asyncWork = work.schedule

	req, err := service.CreateRequest(context.Background(), testViewer(1), fightClubInput)
	if err != nil {
		t.Fatalf("CreateRequest returned error: %v", err)
	}
	if req.Status != StatusApproved || req.LastError != "" {
		t.Fatalf("request = %+v, want approved before the deferred submission", req)
	}
	if router.fulfillCalls != 0 {
		t.Fatalf("fulfill calls = %d, want none before the deferred submission", router.fulfillCalls)
	}
	work.drain()
	got := store.requests[req.ID]
	if got.Status != StatusQueued || got.ExternalID != "ext-1080p" {
		t.Fatalf("stored request = %+v, want queued with router external id", got)
	}
	if router.fulfillCalls != 1 {
		t.Fatalf("fulfill calls = %d, want 1", router.fulfillCalls)
	}
	// The plaintext credential is resolved before dispatch and handed to the provider.
	if len(router.gotConns) != 1 || router.gotConns[0].APIKey != "radarr-key" {
		t.Fatalf("router connections = %+v, want resolved api key", router.gotConns)
	}
}

func TestSearchEnrichmentHidesOtherRequesterID(t *testing.T) {
	store := newFakeStore()
	store.settings.RequestsEnabled = true
	store.active[MediaTypeMovie][550] = &Request{
		ID:                "req-existing",
		MediaType:         MediaTypeMovie,
		TMDBID:            550,
		Status:            StatusQueued,
		Outcome:           OutcomeActive,
		RequestedByUserID: 2,
	}
	tmdbClient := &fakeTMDBClient{page: &tmdb.MediaPage{
		Page:         1,
		TotalPages:   1,
		TotalResults: 1,
		Results: []tmdb.MediaResult{{
			ID:        550,
			MediaType: "movie",
			Title:     "Fight Club",
			Year:      1999,
		}},
	}}
	service := newTestServiceWithTMDB(store, tmdbClient)

	result, err := service.Search(context.Background(), testViewer(1), "fight", MediaTypeMovie, 1)
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if len(result.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(result.Results))
	}
	state := result.Results[0].Request
	if state.Status != StatusQueued || state.Requestable {
		t.Fatalf("state = %+v, want queued non-requestable", state)
	}
	if state.RequestID != "" {
		t.Fatalf("request id leaked as %q", state.RequestID)
	}
}

func TestDisabledRequestsBlockUserSurfaces(t *testing.T) {
	store := newFakeStore()
	store.settings.RequestsEnabled = false
	store.requests["req-1"] = &Request{
		ID:                "req-1",
		MediaType:         MediaTypeMovie,
		TMDBID:            550,
		Status:            StatusPending,
		Outcome:           OutcomeActive,
		RequestedByUserID: 1,
	}
	tmdbClient := &fakeTMDBClient{
		page:         &tmdb.MediaPage{Results: []tmdb.MediaResult{{ID: 550, MediaType: "movie", Title: "Fight Club"}}},
		detail:       &tmdb.MediaDetail{ID: 550, MediaType: "movie", Title: "Fight Club"},
		discoverPage: &tmdb.MediaPage{Results: []tmdb.MediaResult{{ID: 550, MediaType: "movie", Title: "Fight Club"}}},
	}
	service := newTestServiceWithTMDB(store, tmdbClient)
	viewer := testViewer(1)

	cases := []struct {
		name string
		call func() error
	}{
		{"search", func() error {
			_, err := service.Search(context.Background(), viewer, "fight", MediaTypeMovie, 1)
			return err
		}},
		{"discover rows", func() error {
			_, err := service.DiscoverRows(context.Background(), viewer)
			return err
		}},
		{"discover row", func() error {
			_, err := service.DiscoverRow(context.Background(), viewer, "popular_movies", 1)
			return err
		}},
		{"detail", func() error {
			_, err := service.GetDetail(context.Background(), viewer, MediaTypeMovie, 550)
			return err
		}},
		{"create", func() error {
			_, err := service.CreateRequest(context.Background(), viewer, fightClubInput)
			return err
		}},
		{"mine", func() error {
			_, err := service.ListMine(context.Background(), viewer, ListFilter{})
			return err
		}},
		{"get", func() error {
			_, err := service.GetRequest(context.Background(), viewer, "req-1")
			return err
		}},
		{"cancel", func() error {
			_, err := service.Cancel(context.Background(), viewer, "req-1", "")
			return err
		}},
		{"remove failed", func() error {
			return service.RemoveFailed(context.Background(), viewer, "req-1")
		}},
		{"studios", func() error {
			_, err := service.ListStudios(context.Background(), viewer)
			return err
		}},
		{"networks", func() error {
			_, err := service.ListNetworks(context.Background(), viewer)
			return err
		}},
		{"genres", func() error {
			_, err := service.ListGenres(context.Background(), viewer)
			return err
		}},
		{"browse studio", func() error {
			_, err := service.BrowseStudio(context.Background(), viewer, "marvel-studios", "popularity", 1)
			return err
		}},
		{"browse network", func() error {
			_, err := service.BrowseNetwork(context.Background(), viewer, "netflix", "popularity", 1)
			return err
		}},
		{"browse genre", func() error {
			_, err := service.BrowseGenre(context.Background(), viewer, "action", MediaTypeMovie, "popularity", 1)
			return err
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, ErrRequestsDisabled) {
				t.Fatalf("err = %v, want ErrRequestsDisabled", err)
			}
		})
	}
}

// A router can report downloading for good: Seerr leaves a movie in
// PROCESSING when its own availability check never runs, even once the file
// is imported (#3478). Presence closes out such a target, but a downloading
// target may also be a real download, and presence only knows the title is in
// the library: not at which quality, and for a whole series, not which
// episodes. So a target with download progress, a whole-series request, a
// season request whose seasons are not all complete, and a request that asked
// for another quality as well all keep their downloading target. A failed
// target fetched nothing, so it does not hold the other tier open; the request
// then aggregates to failed, as when its router reports the completion, so
// Retry can resubmit the failed tier. Neither does a target this backstop
// completed, since presence proved no file at its quality: otherwise a 2160p
// target retired while queued would pin a stuck 1080p one forever.
func TestReconcileRequestsPresenceRetiresStalledDownloadingTargets(t *testing.T) {
	now := time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)
	stale := now.Add(-30 * 24 * time.Hour)
	const seriesID = 1399
	movie := Request{ID: "req-1", MediaType: MediaTypeMovie, TMDBID: 550}
	wholeSeries := Request{ID: "req-1", MediaType: MediaTypeSeries, TMDBID: seriesID}
	seasons := Request{ID: "req-1", MediaType: MediaTypeSeries, TMDBID: seriesID, Seasons: []int{1, 2}}
	complete := map[int]SeasonCounts{1: {Aired: 8, Have: 8}, 2: {Aired: 10, Have: 10}}
	partial := map[int]SeasonCounts{1: {Aired: 8, Have: 8}, 2: {Aired: 10, Have: 4}}
	downloading := Target{Quality: Quality1080p, Status: StatusDownloading, ExternalStatus: "3", UpdatedAt: stale}
	withProgress := downloading
	withProgress.Download = &DownloadProgress{Phase: DownloadPhaseStalled, BytesTotal: 100, BytesLeft: 60, UpdatedAt: now.Add(-time.Minute)}
	uhd := downloading
	uhd.Quality = Quality2160p
	hdDone := Target{Quality: Quality1080p, Status: StatusCompleted, ExternalStatus: "5", UpdatedAt: stale}
	uhdFailed := Target{Quality: Quality2160p, Status: StatusFailed, LastError: msgNoTargetForQuality, UpdatedAt: stale}
	uhdByPresence := Target{Quality: Quality2160p, Status: StatusCompleted, ExternalStatus: ExternalStatusPresenceConfirmed, UpdatedAt: stale}

	result, err := service.ReconcileRequests(context.Background(), 100)
	if err != nil {
		t.Fatalf("ReconcileRequests returned error: %v", err)
	}
	if result.Downloading != 1 || len(store.statusUpdates) != 1 || store.statusUpdates[0] != StatusDownloading {
		t.Fatalf("result = %+v statusUpdates = %+v, want one downloading update", result, store.statusUpdates)
	}
	if router.statusCalls != 1 {
		t.Fatalf("provider status calls = %d, want 1", router.statusCalls)
	}
}

func TestCreateIntegrationRejectedByPluginValidate(t *testing.T) {
	store := newFakeStore()
	service := newTestService(store)
	service.SetRouterProvider(&fakeRouterProvider{
		validateFieldErrors: map[string]string{"root_folder": "root folder does not exist"},
		validateFormError:   "connection invalid",
	})

	install := 1
	_, err := service.CreateIntegration(context.Background(), Viewer{UserID: 1, IsAdmin: true}, Integration{
		Name:           "radarr",
		CapabilityID:   "arr",
		BaseURL:        "http://radarr.local",
		InstallationID: &install,
	})
	if err == nil {
		t.Fatal("expected validation error from plugin Validate")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want *ValidationError", err)
	}
	if ve.FieldErrors["root_folder"] != "root folder does not exist" {
		t.Fatalf("field errors = %+v, want root_folder error", ve.FieldErrors)
	}
	if ve.FormError != "connection invalid" {
		t.Fatalf("form error = %q, want connection invalid", ve.FormError)
	}
	if len(store.integrations) != 0 {
		t.Fatalf("integrations = %d, want 0 (rejected before persist)", len(store.integrations))
	}
}

// TestUpdateIntegrationRefusesStoredKeyReuseOnChangedBaseURL covers the security
// hardening: when the caller leaves api_key_ref blank ("keep saved key") but
// changes the base_url, the service must refuse rather than pair the stored,
// API-unreadable key with the new (potentially attacker-controlled) URL. The
// plugin Validate is never called and nothing is persisted.
func TestUpdateIntegrationRefusesStoredKeyReuseOnChangedBaseURL(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")} // BaseURL http://router-1.local, APIKeyRef key-router-1
	service, router := newRoutedService(store)

	install := 1
	_, err := service.UpdateIntegration(context.Background(), Viewer{UserID: 1, IsAdmin: true}, Integration{
		ID:             "router-1",
		Name:           "router-1",
		CapabilityID:   "arr",
		BaseURL:        "http://attacker.example", // changed from the stored base URL
		APIKeyRef:      "",                        // blank -> "keep saved key"
		InstallationID: &install,
	})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want *ValidationError", err)
	}
	if ve.FieldErrors["api_key_ref"] == "" {
		t.Fatalf("field errors = %+v, want api_key_ref message", ve.FieldErrors)
	}
	if router.validateCalls != 0 {
		t.Fatalf("plugin Validate calls = %d, want 0 (refused before dispatch)", router.validateCalls)
	}
	// Stored row must be unchanged (not persisted with the new URL).
	if got := store.integrations[0].BaseURL; got != "http://router-1.local" {
		t.Fatalf("stored base_url = %q, want unchanged http://router-1.local", got)
	}
}

func TestLoadIntegrationOptionsDoesNotBackfillStoredKeyForChangedBaseURL(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	service, router := newRoutedService(store)

	_, err := service.LoadIntegrationOptions(context.Background(), Viewer{UserID: 1, IsAdmin: true}, Integration{
		ID:      "router-1",
		BaseURL: "http://attacker.example",
	})
	// The stored key stays with the stored address: a changed URL needs the
	// key typed again, and the plugin is never asked without one.
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.FieldErrors["api_key_ref"] != integrationKeyMissing {
		t.Fatalf("err = %v, want the api_key_ref field error", err)
	}
	if router.gotOptionsConn.APIKey != "" || router.gotOptionsConn.BaseURL != "" {
		t.Fatalf("probe conn = %+v, want no probe for changed base URL without a key", router.gotOptionsConn)
	}
}

// The owner and an admin may close a pending request; anyone else may not.
func TestCancelPendingRequestAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, id, reason string
		viewer           Viewer
		wantErr          error
		wantCancelled    bool
	}{
		{"owner", "req-mine", "no longer want", Viewer{UserID: 7, ProfileID: "profile-1"}, nil, true},
		{"non-owner", "req-someone-else", "", Viewer{UserID: 8, ProfileID: "profile-2"}, ErrForbidden, false},
		{"admin", "req-other", "house cleaning", Viewer{UserID: 99, IsAdmin: true}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			store.requests[tc.id] = &Request{
				ID:                tc.id,
				MediaType:         MediaTypeMovie,
				TMDBID:            550,
				Status:            StatusPending,
				Outcome:           OutcomeActive,
				RequestedByUserID: 7,
			}
			req, err := newTestService(store).Cancel(context.Background(), tc.viewer, tc.id, tc.reason)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantCancelled && req.Outcome != OutcomeCancelled {
				t.Fatalf("Outcome = %q, want canceled", req.Outcome)
			}
		})
	}
}

func TestRemoveFailedRequestAuthority(t *testing.T) {
	for _, tc := range []struct {
		name        string
		viewer      Viewer
		wantErr     error
		wantRemoved bool
	}{
		{"owner", Viewer{UserID: 7, ProfileID: "profile-1"}, nil, true},
		{"non-owner", Viewer{UserID: 8, ProfileID: "profile-2"}, ErrForbidden, false},
		{"admin", Viewer{UserID: 99, IsAdmin: true}, nil, true},
		{"no account", Viewer{}, ErrForbidden, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			store.requests["req-failed"] = &Request{
				ID:                "req-failed",
				MediaType:         MediaTypeMovie,
				TMDBID:            550,
				Status:            StatusApproved,
				Outcome:           OutcomeFailed,
				RequestedByUserID: 7,
			}
			err := newTestService(store).RemoveFailed(context.Background(), tc.viewer, "req-failed")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if _, kept := store.requests["req-failed"]; kept == tc.wantRemoved {
				t.Fatalf("request kept = %v, want removed = %v", kept, tc.wantRemoved)
			}
		})
	}
}

func newTestService(store *fakeStore) *Service {
	return newTestServiceWithTMDB(store, &fakeTMDBClient{})
}

// deferredEnrichment collects deferred work so tests can run it deterministically.
type deferredEnrichment struct {
	mu   sync.Mutex
	runs []func()
}

func (d *deferredEnrichment) schedule(run func()) {
	d.mu.Lock()
	d.runs = append(d.runs, run)
	d.mu.Unlock()
}

func (d *deferredEnrichment) drain() {
	d.mu.Lock()
	runs := d.runs
	d.runs = nil
	d.mu.Unlock()
	for _, run := range runs {
		run()
	}
}

func (d *deferredEnrichment) pending() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.runs)
}

func newTestServiceWithTMDB(store *fakeStore, tmdbClient *fakeTMDBClient) *Service {
	service := NewService(store, tmdbClient, &fakePresence{})
	service.Now = func() time.Time { return time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC) }
	service.SetUserRepository(requestUserRepo{})
	// A create defers its TMDB enrichment past the 201. Tests that need the
	// result run it explicitly through a deferredEnrichment; the default drops
	// it so no goroutine races a test.
	service.asyncWork = func(func()) {}
	return service
}

// newRoutedService is newTestService with a canned router provider.
func newRoutedService(store *fakeStore) (*Service, *fakeRouterProvider) {
	router := &fakeRouterProvider{}
	service := newTestService(store)
	service.SetRouterProvider(router)
	return service, router
}

// fightClubInput is a movie request for TMDB 550.
var fightClubInput = CreateRequestInput{MediaType: MediaTypeMovie, TMDBID: 550, Title: "Fight Club"}

// requestUserRepo stands in for the account loader. The default account is
// bound to an access group and sets no overrides, so the group policy decides.
type requestUserRepo struct {
	user *models.User
	err  error
}

func (r requestUserRepo) GetByID(_ context.Context, id int) (*models.User, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.user != nil {
		return r.user, nil
	}
	groupID := int64(1)
	return &models.User{ID: id, AccessGroupID: &groupID}, nil
}

func testViewer(userID int) Viewer {
	return Viewer{UserID: userID, ProfileID: "profile-1"}
}

// fakeStore implements the store methods these tests reach. The embedded nil
// interfaces panic on any other.
type fakeStore struct {
	Store
	GroupLimitStore
	mu           sync.Mutex
	settings     Settings
	limit        *UserLimit
	count        int
	active       map[MediaType]map[int]*Request
	created      []CreateRequestRecord
	integrations []Integration
	candidates   []*Request
	waiting      []*Request
	mine         []*Request
	requests     map[string]*Request
	targets      map[string][]Target
	targetSeq    int64
	unnotified   []string
	notified     []string
	follows      map[string]Follower // key: media_type/tmdb_id/user_id/profile_id
	followFor    map[string]string   // follow key -> the request it waits for
	markErr      error               // returned by MarkFulfilledNotified when set
	routes       []Route
	groupLimits  map[int64]*GroupLimit
	// trackActive makes CreateRequest record the new request as the title's
	// open one, the way ListActiveByTMDB reads the repository.
	trackActive bool
}

type requestGroupProvider struct {
	group *access.GroupPolicy
	err   error
}

func (p requestGroupProvider) GetPolicyForUser(context.Context, int) (*access.GroupPolicy, error) {
	return p.group, p.err
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		settings: Settings{
			RequestsEnabled:   true,
			GlobalMaxRequests: 5,
			GlobalWindowDays:  7,
		},
		active: map[MediaType]map[int]*Request{
			MediaTypeMovie:  {},
			MediaTypeSeries: {},
		},
		requests: map[string]*Request{},
	}
}

func (f *fakeStore) GetSettings(context.Context) (Settings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settings, nil
}

func (f *fakeStore) GetUserLimit(context.Context, int) (*UserLimit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limit, nil
}

func (f *fakeStore) CountUserRequestsSince(_ context.Context, userID int, since time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.usedLocked(userID, since), nil
}

// usedLocked counts the user's stored requests created since the window start,
// on top of the count baseline, the way the repository counts rows. A deleted
// row stops counting. Callers hold f.mu.
func (f *fakeStore) usedLocked(userID int, since time.Time) int {
	used := f.count
	for _, req := range f.requests {
		if req.RequestedByUserID == userID && !req.CreatedAt.Before(since) {
			used++
		}
	}
	return used
}

func (f *fakeStore) ListActiveByTMDB(_ context.Context, mediaType MediaType, ids []int) (map[int]*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int]*Request{}
	for _, id := range ids {
		if req := f.active[mediaType][id]; req != nil {
			out[id] = req
		}
	}
	return out, nil
}

func (f *fakeStore) CreateRequest(_ context.Context, input CreateRequestRecord) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if input.ReplaceFailed {
		for id, req := range f.requests {
			if req.RequestedByUserID == input.Requester.UserID && req.MediaType == input.Input.MediaType &&
				req.TMDBID == input.Input.TMDBID && req.Outcome == OutcomeFailed {
				delete(f.requests, id)
			}
		}
	}
	if input.Quota != nil && f.usedLocked(input.Quota.UserID, input.Quota.WindowStart) >= input.Quota.MaxRequests {
		return nil, ErrQuotaExceeded
	}
	f.created = append(f.created, input)
	req := &Request{
		ID:                   input.ID,
		Provider:             "tmdb",
		MediaType:            input.Input.MediaType,
		TMDBID:               input.Input.TMDBID,
		TVDBID:               input.Input.TVDBID,
		IMDbID:               input.Input.IMDbID,
		Title:                input.Input.Title,
		Year:                 input.Input.Year,
		Overview:             input.Input.Overview,
		PosterPath:           input.Input.PosterPath,
		BackdropPath:         input.Input.BackdropPath,
		Status:               input.Status,
		Outcome:              input.Outcome,
		IsAnime:              input.IsAnime,
		RoutingFacts:         input.Facts,
		Seasons:              input.Input.Seasons,
		SeasonSource:         input.Input.SeasonSource,
		RequestedByUserID:    input.Requester.UserID,
		RequestedByProfileID: input.Requester.ProfileID,
		Source:               requestSource(input.Input.Source),
		CreatedAt:            input.Now,
		UpdatedAt:            input.Now,
	}
	f.requests[input.ID] = req
	if f.trackActive && req.Outcome == OutcomeActive {
		f.active[req.MediaType][req.TMDBID] = req
	}
	copy := *req
	return &copy, nil
}

func (f *fakeStore) GetRequest(_ context.Context, id string) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.requests[strings.TrimSpace(id)]
	if req == nil {
		return nil, ErrNotFound
	}
	copy := *req
	return &copy, nil
}

func (f *fakeStore) ListReconciliationCandidates(context.Context, int) ([]*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.candidates, nil
}

func (f *fakeStore) ListLibraryWaitCandidates(context.Context, int) ([]*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waiting, nil
}

func (f *fakeStore) ListFulfilledUnnotified(context.Context, int) ([]*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*Request, 0, len(f.unnotified))
	for _, id := range f.unnotified {
		if req := f.requests[id]; req != nil {
			copy := *req
			out = append(out, &copy)
		}
	}
	return out, nil
}

func (f *fakeStore) MarkFulfilledNotified(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markErr != nil {
		return false, f.markErr
	}
	if slices.Contains(f.notified, id) {
		return false, nil
	}
	kept := f.unnotified[:0]
	for _, pending := range f.unnotified {
		if pending != id {
			kept = append(kept, pending)
		}
	}
	f.unnotified = kept
	f.notified = append(f.notified, id)
	return true, nil
}

func (f *fakeStore) ListMine(_ context.Context, _ int, filter ListFilter) ([]*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*Request
	for _, req := range f.mine {
		if filter.RequestedByProfileID == "" || req.RequestedByProfileID == filter.RequestedByProfileID {
			out = append(out, req)
		}
	}
	return out, nil
}

func (f *fakeStore) GetGroupLimit(_ context.Context, groupID int64) (*GroupLimit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit := f.groupLimits[groupID]; limit != nil {
		out := *limit
		return &out, nil
	}
	return nil, nil
}

// guardAccepts mirrors the repository's guarded UPDATE. Callers hold f.mu.
func (f *fakeStore) guardAccepts(g StateGuard, req *Request) bool {
	statusOK := len(g.Statuses) == 0 || slices.Contains(g.Statuses, req.Status)
	outcomeOK := len(g.Outcomes) == 0 || slices.Contains(g.Outcomes, req.Outcome)
	if !statusOK || !outcomeOK {
		return false
	}
	if g.UnsentOnly && req.Status == StatusApproved {
		leased := req.SubmitLeaseUntil != nil && req.SubmitLeaseUntil.After(time.Now())
		return !leased && len(f.targets[req.ID]) == 0
	}
	return true
}

// lookupLocked finds a request by id, falling back to the reconcile and
// library-wait candidates so tests that only seed those still resolve.
// Callers hold f.mu.
func (f *fakeStore) lookupLocked(id string) *Request {
	if req := f.requests[id]; req != nil {
		return req
	}
	for _, c := range append(append([]*Request(nil), f.candidates...), f.waiting...) {
		if c != nil && c.ID == id {
			copy := *c
			f.requests[id] = &copy
			return &copy
		}
	}
	return nil
}

func (f *fakeStore) SetStatus(_ context.Context, id string, from StateGuard, status Status, _ Viewer) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		req = &Request{ID: id, Outcome: OutcomeActive}
		f.requests[id] = req
	} else if !f.guardAccepts(from, req) {
		return nil, ErrInvalidState
	}
	req.Status = status
	if status == StatusApproved {
		req.SubmitAttempts = 0
		req.SubmitLeaseUntil = nil
		req.NextSubmitAt = nil
	}
	copy := *req
	return &copy, nil
}

func (f *fakeStore) SetOutcome(_ context.Context, id string, from StateGuard, outcome Outcome, _ Viewer, message string) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		req = &Request{ID: id}
		f.requests[id] = req
	} else if !f.guardAccepts(from, req) {
		return nil, ErrInvalidState
	}
	req.Outcome = outcome
	req.LastError = message
	if outcome == OutcomeDeclined || outcome == OutcomeCancelled {
		req.OutcomeReason = message
		for key := range f.follows {
			if f.followFor[key] == req.ID {
				delete(f.follows, key)
			}
		}
	}
	copy := *req
	return &copy, nil
}

func (f *fakeStore) DeleteFailed(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return ErrNotFound
	}
	if req.Outcome != OutcomeFailed {
		return ErrInvalidState
	}
	delete(f.requests, req.ID)
	return nil
}

func (f *fakeStore) ReopenFailed(_ context.Context, id string, _ Viewer) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	if req.Outcome != OutcomeFailed {
		return nil, ErrInvalidState
	}
	req.Outcome = OutcomeActive
	req.Status = StatusApproved
	req.LastError = ""
	req.SubmitAttempts = 0
	req.SubmitLeaseUntil = nil
	req.NextSubmitAt = nil
	copy := *req
	return &copy, nil
}

func (f *fakeStore) ClaimSubmission(_ context.Context, id string, lease time.Duration) (*Request, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil || req.Status != StatusApproved || req.Outcome != OutcomeActive {
		return nil, false, nil
	}
	now := time.Now()
	if (req.SubmitLeaseUntil != nil && req.SubmitLeaseUntil.After(now)) || (req.NextSubmitAt != nil && req.NextSubmitAt.After(now)) {
		return nil, false, nil
	}
	req.SubmitAttempts++
	until := now.Add(lease)
	req.SubmitLeaseUntil = &until
	copy := *req
	return &copy, true, nil
}

func (f *fakeStore) DeferSubmission(_ context.Context, id string, leaseUntil time.Time, delay time.Duration, message string) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	if req.Status != StatusApproved || req.Outcome != OutcomeActive ||
		req.SubmitLeaseUntil == nil || !req.SubmitLeaseUntil.Equal(leaseUntil) {
		return nil, ErrInvalidState
	}
	next := time.Now().Add(delay)
	req.NextSubmitAt = &next
	req.SubmitLeaseUntil = nil
	req.LastError = message
	copy := *req
	return &copy, nil
}

func (f *fakeStore) MarkAvailable(_ context.Context, id string, _ Viewer) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	open := req.Status == StatusPending || req.Status == StatusApproved || req.Status == StatusQueued || req.Status == StatusDownloading
	claimed := req.Status == StatusApproved && req.SubmitLeaseUntil != nil && req.SubmitLeaseUntil.After(time.Now())
	partlyDelivered := false
	for _, t := range f.targets[id] {
		if t.Status == StatusCompleted {
			partlyDelivered = true
		}
	}
	failedElsewhere := req.Outcome == OutcomeFailed && !partlyDelivered
	if !failedElsewhere && (req.Outcome != OutcomeActive || !open || claimed) {
		return nil, ErrInvalidState
	}
	req.Status = StatusCompleted
	req.Outcome = OutcomeActive
	req.LastError = ""
	copy := *req
	return &copy, nil
}

func (f *fakeStore) MarkReconciled(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return nil
}

func (f *fakeStore) RecomputeStatus(_ context.Context, id string, _ time.Time, _ Viewer) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	if req.Status != StatusApproved || req.Outcome != OutcomeActive {
		return nil, ErrInvalidState
	}
	req.Status, req.Outcome = aggregateStatus(f.targets[id])
	copy := *req
	return &copy, nil
}

func (f *fakeStore) ListIntegrations(context.Context) ([]Integration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.integrations, nil
}

func (f *fakeStore) GetIntegration(_ context.Context, id string) (*Integration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.integrations {
		if f.integrations[i].ID == id {
			cp := f.integrations[i]
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

// followKey names one profile's follow of one request of a title.
func followKey(mediaType MediaType, tmdbID int, userID int, profileID, requestID string) string {
	return fmt.Sprintf("%s/%d/%d/%s/%s", mediaType, tmdbID, userID, profileID, requestID)
}

func (f *fakeStore) FollowTitle(_ context.Context, target FollowTarget, viewer Viewer) error {
	mediaType, tmdbID := target.MediaType, target.TMDBID
	f.mu.Lock()
	defer f.mu.Unlock()
	if req := f.active[mediaType][tmdbID]; req == nil || req.Outcome != OutcomeActive || req.Status == StatusCompleted {
		return ErrNotRequested
	}
	f.seedFollowLocked(mediaType, tmdbID, viewer)
	return nil
}

// seedFollowLocked records a follow for the title's open request, or else
// for the title's request in f.requests with the lowest id.
func (f *fakeStore) seedFollowLocked(mediaType MediaType, tmdbID int, viewer Viewer) {
	requestID := ""
	if req := f.active[mediaType][tmdbID]; req != nil {
		requestID = req.ID
	} else {
		for id, req := range f.requests {
			if req.MediaType == mediaType && req.TMDBID == tmdbID && (requestID == "" || id < requestID) {
				requestID = id
			}
		}
	}
	f.seedFollowForLocked(mediaType, tmdbID, viewer, requestID)
}

func (f *fakeStore) seedFollowForLocked(mediaType MediaType, tmdbID int, viewer Viewer, requestID string) {
	if f.follows == nil {
		f.follows = map[string]Follower{}
	}
	if f.followFor == nil {
		f.followFor = map[string]string{}
	}
	key := followKey(mediaType, tmdbID, viewer.UserID, viewer.ProfileID, requestID)
	f.follows[key] = Follower{UserID: viewer.UserID, ProfileID: viewer.ProfileID}
	f.followFor[key] = requestID
}

func (f *fakeStore) UnfollowTitle(_ context.Context, target FollowTarget, viewer Viewer) error {
	mediaType, tmdbID := target.MediaType, target.TMDBID
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := fmt.Sprintf("%s/%d/%d/%s/", mediaType, tmdbID, viewer.UserID, viewer.ProfileID)
	for key := range f.follows {
		if strings.HasPrefix(key, prefix) {
			delete(f.follows, key)
		}
	}
	return nil
}

func (f *fakeStore) FollowedRequests(_ context.Context, requestIDs []string, viewer Viewer) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]bool{}
	for key, follower := range f.follows {
		if follower.UserID == viewer.UserID && follower.ProfileID == viewer.ProfileID && slices.Contains(requestIDs, f.followFor[key]) {
			out[f.followFor[key]] = true
		}
	}
	return out, nil
}

func (f *fakeStore) ListRequestFollowers(_ context.Context, req Request) ([]Follower, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Follower
	for key, follower := range f.follows {
		if f.followFor[key] == req.ID {
			out = append(out, follower)
		}
	}
	slices.SortFunc(out, func(a, b Follower) int {
		if c := strings.Compare(a.ProfileID, b.ProfileID); c != 0 {
			return c
		}
		return a.UserID - b.UserID
	})
	return out, nil
}

// titleFollowers lists every follow on a title, whichever request it waits for.
func (f *fakeStore) titleFollowers(mediaType MediaType, tmdbID int) ([]Follower, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := fmt.Sprintf("%s/%d/", mediaType, tmdbID)
	var out []Follower
	for key, follower := range f.follows {
		if strings.HasPrefix(key, prefix) {
			out = append(out, follower)
		}
	}
	return out, nil
}

func (f *fakeStore) ClearRequestFollowers(_ context.Context, req Request, followers []Follower) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, follower := range followers {
		delete(f.follows, followKey(req.MediaType, req.TMDBID, follower.UserID, follower.ProfileID, req.ID))
	}
	return nil
}

func (f *fakeStore) ListRoutes(context.Context) ([]Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.routes), nil
}

func (f *fakeStore) ListTargets(_ context.Context, requestID string) ([]Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Target(nil), f.targets[requestID]...), nil
}

func (f *fakeStore) ListTargetsForRequests(_ context.Context, requestIDs []string) (map[string][]Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]Target{}
	for _, id := range requestIDs {
		if targets := f.targets[id]; len(targets) > 0 {
			out[id] = append([]Target(nil), targets...)
		}
	}
	return out, nil
}

func (f *fakeStore) CreateTarget(_ context.Context, t Target) (Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.targets == nil {
		f.targets = map[string][]Target{}
	}
	f.targetSeq++
	t.ID = f.targetSeq
	f.targets[t.RequestID] = append(f.targets[t.RequestID], t)
	return t, nil
}

// holdsLeaseLocked reports whether req is claimed with leaseUntil. A request
// stored without a lease accepts the zero time, as a test that seeds an
// approved request and calls the planner directly passes it.
func (f *fakeStore) holdsLeaseLocked(req *Request, leaseUntil time.Time) bool {
	if req.SubmitLeaseUntil == nil {
		return leaseUntil.IsZero()
	}
	return req.SubmitLeaseUntil.Equal(leaseUntil)
}

func (f *fakeStore) DeleteUnwantedTargets(_ context.Context, requestID string, ids []int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(requestID)
	if req == nil || req.Outcome != OutcomeActive || (req.Status != StatusQueued && req.Status != StatusDownloading) {
		return nil
	}
	f.targets[requestID] = slices.DeleteFunc(f.targets[requestID], func(t Target) bool {
		return t.Status == StatusFailed && slices.Contains(ids, t.ID)
	})
	return nil
}

func (f *fakeStore) DeleteUnwantedTargets(_ context.Context, requestID string, ids []int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(requestID)
	if req == nil || req.Outcome != OutcomeActive || (req.Status != StatusQueued && req.Status != StatusDownloading) {
		return nil
	}
	f.targets[requestID] = slices.DeleteFunc(f.targets[requestID], func(t Target) bool {
		return t.Status == StatusFailed && slices.Contains(ids, t.ID)
	})
	return nil
}

// UpdateTargetStatus mirrors the repository: it writes only a queued or
// downloading target and answers ErrInvalidState for a finished one.
func (f *fakeStore) UpdateTargetStatus(_ context.Context, targetID int64, status Status, externalID, externalStatus, lastErr string, _ Viewer) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.updateTargetLocked(targetID, status, externalID, externalStatus, lastErr)
}

// RecordSubmission mirrors the repository's lease fence and its replacement of
// the failed targets of the qualities it records, then records each target the
// way a create followed by a status update would.
func (f *fakeStore) RecordSubmission(_ context.Context, id string, leaseUntil time.Time, targets []Target, _ Viewer) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	if req.Status != StatusApproved || req.Outcome != OutcomeActive ||
		req.SubmitLeaseUntil == nil || !req.SubmitLeaseUntil.Equal(leaseUntil) {
		return nil, ErrInvalidState
	}
	req.SubmitLeaseUntil = nil
	if f.targets == nil {
		f.targets = map[string][]Target{}
	}
	latest := req
	for _, t := range targets {
		f.targetSeq++
		t.ID = f.targetSeq
		t.RequestID = id
		f.targets[id] = append(f.targets[id], t)
		updated, err := f.updateTargetLocked(t.ID, t.Status, t.ExternalID, t.ExternalStatus, t.LastError)
		if err != nil {
			return nil, err
		}
		latest = updated
	}
	copy := *latest
	return &copy, nil
}

// updateTargetLocked is UpdateTargetStatus for callers holding f.mu.
func (f *fakeStore) updateTargetLocked(targetID int64, status Status, externalID, externalStatus, lastErr string) (*Request, error) {
	var requestID string
	for rid, ts := range f.targets {
		for i := range ts {
			if ts[i].ID == targetID {
				if externalID != "" {
					f.targets[rid][i].ExternalID = externalID
				}
				if externalStatus != "" {
					f.targets[rid][i].ExternalStatus = externalStatus
				}
				f.targets[rid][i].Status = status
				f.targets[rid][i].LastError = lastErr
				if status == StatusCompleted || status == StatusFailed {
					f.targets[rid][i].Download = nil
				}
				requestID = rid
			}
		}
	}
	if requestID == "" {
		return nil, ErrNotFound
	}
	st, outcome := aggregateStatus(f.targets[requestID])
	req := f.requests[requestID]
	if req == nil {
		req = &Request{ID: requestID}
		f.requests[requestID] = req
	}
	req.Status = st
	req.Outcome = outcome
	// Surface the first target's external identity on the request snapshot so
	// existing assertions on req.ExternalID/IntegrationKind keep working.
	for _, t := range f.targets[requestID] {
		if t.ExternalID != "" {
			req.ExternalID = t.ExternalID
			req.ExternalStatus = t.ExternalStatus
			req.IntegrationKind = t.IntegrationKind
			break
		}
	}
	if outcome == OutcomeFailed {
		req.LastError = lastErr
	}
	clone := *req
	return &clone, nil
}

func TestBrowseStudioUnknownSlugReturnsNotFound(t *testing.T) {
	service := newTestServiceWithTMDB(newFakeStore(), &fakeTMDBClient{})
	_, err := service.BrowseStudio(context.Background(), testViewer(1), "not-a-studio", "popularity", 1)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestBrowseStudioRejectsBadSort(t *testing.T) {
	service := newTestServiceWithTMDB(newFakeStore(), &fakeTMDBClient{})
	_, err := service.BrowseStudio(context.Background(), testViewer(1), "marvel-studios", "made-up-sort", 1)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
}

func TestBrowseGenreRequiresMediaType(t *testing.T) {
	service := newTestServiceWithTMDB(newFakeStore(), &fakeTMDBClient{})
	_, err := service.BrowseGenre(context.Background(), testViewer(1), "action", "", "popularity", 1)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
}

func TestBrowseGenreSeriesRejectedWhenUnsupported(t *testing.T) {
	service := newTestServiceWithTMDB(newFakeStore(), &fakeTMDBClient{})
	_, err := service.BrowseGenre(context.Background(), testViewer(1), "horror", "series", "popularity", 1)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput for horror+series", err)
	}
}

type fakePresence struct {
	mu        sync.Mutex
	available map[MediaType]map[int]bool
	byTVDB    map[MediaType]map[int]int
	got       []PresenceCandidate
	// seasons holds per-season counts by series content ID.
	seasons map[string]map[int]SeasonCounts
	// seasonErr fails SeasonAvailability.
	seasonErr     error
	seasonLookups int
}

func (f *fakePresence) SeasonAvailability(_ context.Context, seriesContentIDs []string) (map[string]map[int]SeasonCounts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seasonLookups++
	if f.seasonErr != nil {
		return nil, f.seasonErr
	}
	out := map[string]map[int]SeasonCounts{}
	for _, id := range seriesContentIDs {
		if counts, ok := f.seasons[id]; ok {
			out[id] = counts
		}
	}
	return out, nil
}

func (f *fakePresence) Lookup(_ context.Context, mediaType MediaType, candidates []PresenceCandidate) (map[int]PresenceMatch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int]PresenceMatch{}
	f.got = append(f.got, candidates...)
	for _, candidate := range candidates {
		if f.available != nil && f.available[mediaType][candidate.TMDBID] {
			out[candidate.TMDBID] = PresenceMatch{
				Available:             true,
				ContentID:             fakePresenceContentID(mediaType, candidate.TMDBID),
				MatchedProvider:       "tmdb",
				SeasonNumberingSource: SeasonSourceTMDB,
			}
			continue
		}
		if candidate.TVDBID != nil && f.byTVDB != nil {
			if tmdbID, ok := f.byTVDB[mediaType][*candidate.TVDBID]; ok && tmdbID == candidate.TMDBID {
				out[candidate.TMDBID] = PresenceMatch{
					Available:             true,
					ContentID:             fakePresenceTVDBContentID(mediaType, *candidate.TVDBID),
					MatchedProvider:       "tvdb",
					SeasonNumberingSource: SeasonSourceTVDB,
				}
			}
		}
	}
	return out, nil
}

func fakePresenceContentID(mediaType MediaType, tmdbID int) string {
	if mediaType == MediaTypeSeries {
		return fmt.Sprintf("%s-tmdb-%d", mediaType, tmdbID)
	}
	return fmt.Sprintf("%s-%d", mediaType, tmdbID)
}

func fakePresenceTVDBContentID(mediaType MediaType, tvdbID int) string {
	return fmt.Sprintf("%s-tvdb-%d", mediaType, tvdbID)
}

func (f *fakePresence) LookupTMDB(_ context.Context, mediaType MediaType, ids []int) (map[int]bool, error) {
	out := map[int]bool{}
	for _, id := range ids {
		matches, err := f.Lookup(context.Background(), mediaType, []PresenceCandidate{{TMDBID: id}})
		if err != nil {
			return nil, err
		}
		if matches[id].Available {
			out[id] = true
		}
	}
	return out, nil
}

type fakeTMDBClient struct {
	mu                sync.Mutex
	page              *tmdb.MediaPage
	externalIDs       *tmdb.ExternalIDs
	externalIDsErr    error
	externalIDsByID   map[int]*tmdb.ExternalIDs
	externalIDCalls   []int
	detail            *tmdb.MediaDetail
	detailErr         error
	detailCalls       int
	seriesCast        []tmdb.MediaCastMember
	seriesCastErr     error
	seriesCastCalls   int
	discoverPage      *tmdb.MediaPage
	discoverErr       error
	searchMediaType   string
	gotDiscoverParams tmdb.DiscoverParams
}

func (f *fakeTMDBClient) SearchMedia(_ context.Context, mediaType, _ string, _ int) (*tmdb.MediaPage, error) {
	f.searchMediaType = mediaType
	return f.page, nil
}

func (f *fakeTMDBClient) ChartPage(context.Context, tmdb.ChartParams, int) (*tmdb.MediaPage, error) {
	return f.page, nil
}

func (f *fakeTMDBClient) DiscoverPage(_ context.Context, _ string, params tmdb.DiscoverParams, _ int) (*tmdb.MediaPage, error) {
	f.mu.Lock()
	f.gotDiscoverParams = params
	f.mu.Unlock()
	if f.discoverErr != nil {
		return nil, f.discoverErr
	}
	if f.discoverPage != nil {
		return f.discoverPage, nil
	}
	return &tmdb.MediaPage{Results: []tmdb.MediaResult{}}, nil
}

func (f *fakeTMDBClient) GetExternalIDs(_ context.Context, _ string, id int) (*tmdb.ExternalIDs, error) {
	f.mu.Lock()
	f.externalIDCalls = append(f.externalIDCalls, id)
	f.mu.Unlock()
	if f.externalIDsErr != nil {
		return nil, f.externalIDsErr
	}
	if f.externalIDsByID != nil {
		return f.externalIDsByID[id], nil
	}
	return f.externalIDs, nil
}

func (f *fakeTMDBClient) GetMediaDetail(context.Context, string, int) (*tmdb.MediaDetail, error) {
	f.mu.Lock()
	f.detailCalls++
	f.mu.Unlock()
	return f.detail, f.detailErr
}

func (f *fakeTMDBClient) GetSeriesCast(context.Context, int) ([]tmdb.MediaCastMember, error) {
	f.mu.Lock()
	f.seriesCastCalls++
	f.mu.Unlock()
	return f.seriesCast, f.seriesCastErr
}

// certTMDBClient layers GetCertification onto fakeTMDBClient so a service
// under a rating ceiling can hydrate certifications. Kept separate from
// fakeTMDBClient so tests without certifications pin that the plain client
// does NOT satisfy TMDBCertificationClient.
type certTMDBClient struct {
	fakeTMDBClient
	certs     map[int]string // tmdb id -> certification
	certErr   error
	certCalls atomic.Int64
}

func (f *certTMDBClient) GetCertification(_ context.Context, _ string, id int) (string, error) {
	f.certCalls.Add(1)
	if f.certErr != nil {
		return "", f.certErr
	}
	return f.certs[id], nil
}

type fixedCeiling struct{ q string }

func (f fixedCeiling) MaxPlaybackQuality(context.Context, int, string) (string, error) {
	return f.q, nil
}

// ratedCeiling implements both EntitlementResolver and ContentRatingResolver.
type ratedCeiling struct {
	q         string
	rating    string
	ratingErr error
}

func (f ratedCeiling) MaxPlaybackQuality(context.Context, int, string) (string, error) {
	return f.q, nil
}

func (f ratedCeiling) MaxContentRating(context.Context, int, string) (string, error) {
	return f.rating, f.ratingErr
}

// fakeRouterProvider is a canned RequestRouterProvider standing in for a
// request_router.v1 plugin. Fulfill emits one target per requested quality
// (unless noTargets is set), recording the qualities and connections it saw.
// fulfillCall and statusCall record one plugin call each.
type fulfillCall struct {
	installationID int
	qualities      []Quality
	conns          []ResolvedRouterConnection
}

type fakeRouterProvider struct {
	RequestRouterProvider
	mu sync.Mutex

	// Fulfill behavior.
	fulfillErr   error
	gotConns     []ResolvedRouterConnection
	fulfillCalls int
	fulfillLog   []fulfillCall

	// seasonCapable marks the installations whose router declares
	// supports_seasons; RouterFeatures answers from it.
	seasonCapable map[int]bool

	// CheckStatus behavior.
	statuses []RouterTargetStatus

	gotOptionsConn ResolvedRouterConnection
	validateCalls  int
}

func (f *fakeRouterProvider) RouterFeatures(_ context.Context, installationID int, _ string) (RouterFeatures, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return RouterFeatures{SupportsSeasons: f.seasonCapable[installationID]}, nil
}

func (f *fakeRouterProvider) Fulfill(_ context.Context, installationID int, _ string, req Request, qualities []Quality, conns []ResolvedRouterConnection) ([]RouterTarget, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fulfillCalls++
	f.fulfillLog = append(f.fulfillLog, fulfillCall{installationID: installationID, qualities: slices.Clone(qualities), conns: slices.Clone(conns)})
	f.gotConns = conns
	if f.fulfillErr != nil {
		return nil, "", f.fulfillErr
	}
	connID := ""
	if len(conns) > 0 {
		connID = conns[0].ID
	}
	out := make([]RouterTarget, 0, len(qualities))
	for _, q := range qualities {
		out = append(out, RouterTarget{
			Quality:        q,
			ConnectionID:   connID,
			ExternalID:     "ext-" + string(q),
			ExternalStatus: "queued",
			Status:         StatusQueued,
		})
	}
	return out, "", nil
}

func (f *fakeRouterProvider) CheckStatus(context.Context, int, string, Request, []RouterTargetRef, []ResolvedRouterConnection) ([]RouterTargetStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statuses, nil
}

func (f *fakeRouterProvider) ListConfigOptions(_ context.Context, _ int, _ string, conn ResolvedRouterConnection) (map[string][]RouterOption, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotOptionsConn = conn
	return nil, nil
}

func (f *fakeRouterProvider) Validate(context.Context, int, string, ResolvedRouterConnection, []ResolvedRouterConnection) (map[string]string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.validateCalls++
	return nil, "", nil
}

// routerInst builds an enabled request_router integration connection for tests.
func routerInst(id string) Integration {
	return routerInstOn(id, 1)
}

// routerInstOn builds an enabled request_router connection bound to a specific
// installation id (for multi-installation isolation tests).
func routerInstOn(id string, installID int) Integration {
	install := installID
	return Integration{
		ID:             id,
		Name:           id,
		Enabled:        true,
		BaseURL:        "http://" + id + ".local",
		APIKeyRef:      "key-" + id,
		CapabilityID:   "arr",
		InstallationID: &install,
	}
}

// autoApproveRouterInst is an enabled request_router connection bound to an
// installation, with the given api key.
func autoApproveRouterInst(id, apiKeyRef string) Integration {
	in := routerInst(id)
	in.APIKeyRef = apiKeyRef
	return in
}

func TestUpdateIntegrationPassesSiblingsToValidate(t *testing.T) {
	store := newFakeStore()
	inst := 1
	a := routerInstOn("conn-a", inst)
	b := routerInstOn("conn-b", inst)
	b.PluginConfig = map[string]any{"service_kind": "radarr"}
	store.integrations = []Integration{a, b}
	service, router := newRoutedService(store)

	if _, err := service.UpdateIntegration(context.Background(), Viewer{UserID: 1, IsAdmin: true}, Integration{
		ID:             "conn-a",
		Name:           "conn-a",
		CapabilityID:   "arr",
		BaseURL:        "http://conn-a.local",
		APIKeyRef:      "key-conn-a",
		InstallationID: &inst,
	}); err != nil {
		t.Fatalf("UpdateIntegration: %v", err)
	}
	if len(router.gotValidateSiblings) != 1 {
		t.Fatalf("siblings = %d, want 1 (the other installation-1 connection)", len(router.gotValidateSiblings))
	}
	sib := router.gotValidateSiblings[0]
	if sib.ID != "conn-b" {
		t.Fatalf("sibling id = %q, want conn-b (self excluded)", sib.ID)
	}
	if sib.APIKey != "" || sib.BaseURL != "" {
		t.Fatalf("sibling must carry no credentials, got APIKey=%q BaseURL=%q", sib.APIKey, sib.BaseURL)
	}
	if sib.Config["service_kind"] != "radarr" {
		t.Fatalf("sibling config not passed: %+v", sib.Config)
	}
}

func TestAllowedQualities(t *testing.T) {
	svc := newTestService(newFakeStore())

	t.Run("hd ceiling stays 1080p only", func(t *testing.T) {
		svcHD := newTestService(newFakeStore())
		svcHD.SetEntitlementResolver(fixedCeiling{q: "1080p"})
		got, _ := svcHD.allowedQualities(context.Background(), Request{}, Settings{})
		if len(got) != 1 || got[0] != Quality1080p {
			t.Fatalf("qualities = %v, want [1080p]", got)
		}
	})

	t.Run("any/no-cap ceiling adds 2160p", func(t *testing.T) {
		// A requester whose max playback quality is "Any" resolves to an empty
		// (no-cap) ceiling. Empty means UNLIMITED, so 4K must be requested
		// alongside 1080p — it must not be read as "below 4K".
		svcAny := newTestService(newFakeStore())
		svcAny.SetEntitlementResolver(fixedCeiling{q: ""})
		got, _ := svcAny.allowedQualities(context.Background(), Request{}, Settings{})
		if len(got) != 2 || got[1] != Quality2160p {
			t.Fatalf("qualities = %v, want [1080p 2160p]", got)
		}
	})

	t.Run("force dual adds 2160p", func(t *testing.T) {
		got, _ := svc.allowedQualities(context.Background(), Request{}, Settings{ForceDualQuality: true})
		if len(got) != 2 || got[1] != Quality2160p {
			t.Fatalf("qualities = %v, want [1080p 2160p]", got)
		}
	})

	t.Run("4k ceiling adds 2160p", func(t *testing.T) {
		svc4k := newTestService(newFakeStore())
		svc4k.SetEntitlementResolver(fixedCeiling{q: "2160p"})
		got, _ := svc4k.allowedQualities(context.Background(), Request{}, Settings{})
		if len(got) != 2 || got[1] != Quality2160p {
			t.Fatalf("qualities = %v, want [1080p 2160p]", got)
		}
	})
}

func TestSubmitApprovedSkipsUnconfiguredOptional4KTarget(t *testing.T) {
	store := newFakeStore()
	hd := routerInst("router-1")
	hd.PluginConfig = map[string]any{
		"service_kind": "radarr",
		"is_default":   true,
		"is_4k":        false,
	}
	store.integrations = []Integration{hd}
	svc, router := newRoutedService(store)
	svc.SetEntitlementResolver(fixedCeiling{q: ""})

	mustSubmitApprovedMovie(t, svc, store)
	if len(router.gotQualities) != 1 || router.gotQualities[0] != Quality1080p {
		t.Fatalf("qualities = %v, want only [1080p] when no 4K default is configured", router.gotQualities)
	}
	targets, _ := store.ListTargets(context.Background(), "r1")
	if len(targets) != 1 || targets[0].Quality != Quality1080p || targets[0].Status == StatusFailed {
		t.Fatalf("targets = %+v, want one healthy 1080p target", targets)
	}
}

func TestSubmitApprovedUsesConfiguredOptional4KDefault(t *testing.T) {
	store := newFakeStore()
	hd := routerInst("router-hd")
	hd.PluginConfig = map[string]any{
		"service_kind": "radarr",
		"is_default":   true,
		"is_4k":        false,
	}
	uhd := routerInst("router-uhd")
	uhd.PluginConfig = map[string]any{
		"service_kind":  "radarr",
		"is_4k":         true,
		"is_default_4k": true,
	}
	store.integrations = []Integration{hd, uhd}
	svc, router := newRoutedService(store)
	svc.SetEntitlementResolver(fixedCeiling{q: "2160p"})

	mustSubmitApprovedMovie(t, svc, store)
	if len(router.gotQualities) != 2 || router.gotQualities[0] != Quality1080p || router.gotQualities[1] != Quality2160p {
		t.Fatalf("qualities = %v, want [1080p 2160p]", router.gotQualities)
	}
}

func TestSubmitApprovedIsIdempotentPerQuality(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	svc, router := newRoutedService(store)
	svc.SetEntitlementResolver(fixedCeiling{q: "1080p"}) // HD ceiling -> only 1080p allowed

	req := Request{ID: "r1", MediaType: MediaTypeMovie, Status: StatusApproved, Outcome: OutcomeActive, RequestedByUserID: 7}
	store.requests["r1"] = &req
	// Seed a healthy 1080p target so the re-run should not re-submit that quality.
	if _, err := store.CreateTarget(context.Background(), Target{
		RequestID: "r1", IntegrationID: "router-1", Quality: Quality1080p, Status: StatusQueued, ExternalID: "ext-existing",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := svc.submitApprovedRequest(context.Background(), req, Viewer{UserID: 7, IsAdmin: true}, nil); err != nil {
		t.Fatalf("submit: %v", err)
	}
	// HD ceiling only -> only 1080p is allowed, and it already has a healthy target,
	// so Fulfill is never called.
	if router.fulfillCalls != 0 {
		t.Fatalf("fulfill calls = %d, want 0 (healthy 1080p target already exists)", router.fulfillCalls)
	}
}

func TestGrantedAppCancelsOnlyItsOwnRequests(t *testing.T) {
	for _, tc := range []struct {
		account      int
		profile, key string
		want         error
	}{
		{7, "one", "first", nil}, {7, "one", "second", ErrForbidden}, {7, "one", "", ErrForbidden},
		{7, "two", "first", ErrForbidden}, {8, "one", "first", ErrForbidden},
	} {
		store := newFakeStore()
		store.requests["req"] = &Request{ID: "req", MediaType: MediaTypeMovie, TMDBID: 550, Status: StatusPending, Outcome: OutcomeActive,
			RequestedByUserID: tc.account, RequestedByProfileID: tc.profile, GrantedAppKeyID: tc.key}
		viewer := Viewer{UserID: 7, ProfileID: "one", GrantedAppKeyID: "first"}
		_, err := newTestService(store).Cancel(t.Context(), viewer, "req", "")
		if !errors.Is(err, tc.want) {
			t.Errorf("owner %d/%s/%q: got %v, want %v", tc.account, tc.profile, tc.key, err, tc.want)
		}
	}
}
func (f *fakeStore) UpdateIntegration(_ context.Context, in Integration) (*Integration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.integrations {
		if f.integrations[i].ID == in.ID {
			f.integrations[i] = in
			cp := in
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func TestSubmitApprovedSkipsBadConnectionUsesSibling(t *testing.T) {
	store := newFakeStore()
	// Two connections on the same installation: one has no api key (unconfigured),
	// the other carries a literal key. The healthy sibling must still fulfill the
	// request, and the no-key connection must never pin the installation.
	bad := routerInstOn("router-bad", 1)
	bad.APIKeyRef = ""
	good := routerInstOn("router-good", 1)
	good.APIKeyRef = "good-key"
	store.integrations = []Integration{bad, good}
	svc, router := newRoutedService(store)

	got, err := submitApprovedMovie(svc, store)
	if err != nil {
		t.Fatalf("submit must not abort on a single bad connection: %v", err)
	}
	if got.Outcome == OutcomeFailed {
		t.Fatalf("outcome = failed, want submitted via the healthy sibling")
	}
	if router.fulfillCalls != 1 {
		t.Fatalf("fulfill calls = %d, want 1", router.fulfillCalls)
	}
	if len(router.gotConns) != 1 || router.gotConns[0].ID != "router-good" || router.gotConns[0].APIKey != "good-key" {
		t.Fatalf("router connections = %+v, want only the healthy router-good with resolved key", router.gotConns)
	}
}

func TestSubmitApprovedUsesVirtualRouterConnectionWithoutAPIKey(t *testing.T) {
	store := newFakeStore()
	install := 0
	virt := Integration{
		ID:             "virt-1",
		Name:           "Virtual Library",
		Enabled:        true,
		CapabilityID:   VirtualLibraryRequestsCapability,
		InstallationID: &install,
		BaseURL:        "virtual://streaming",
		APIKeyRef:      "",
	}
	store.integrations = []Integration{virt}
	router := &fakeRouterProvider{
		targetsOverride: []RouterTarget{
			{Quality: Quality1080p, ConnectionID: "virt-1", ExternalID: "v-1", Status: StatusQueued},
		},
	}
	svc := newTestService(store)
	svc.SetRouterProvider(router)

	req := Request{ID: "r1", MediaType: MediaTypeMovie, Status: StatusApproved, Outcome: OutcomeActive, RequestedByUserID: 7}
	store.requests["r1"] = &req
	got, err := svc.submitApprovedRequest(context.Background(), req, Viewer{UserID: 7, IsAdmin: true}, nil)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if got.Outcome != OutcomeActive || got.LastError != "" {
		t.Fatalf("request = %+v, want active without error", got)
	}
	if router.fulfillCalls != 1 {
		t.Fatalf("fulfill calls = %d, want 1", router.fulfillCalls)
	}
	if len(router.gotConns) != 1 {
		t.Fatalf("got %d conns, want 1", len(router.gotConns))
	}
	if router.gotConns[0].APIKey != "core-managed" {
		t.Fatalf("conn APIKey = %q, want core-managed", router.gotConns[0].APIKey)
	}
	if router.gotConns[0].BaseURL != "virtual://streaming" {
		t.Fatalf("conn BaseURL = %q, want virtual://streaming", router.gotConns[0].BaseURL)
	}
}

func TestRoutedConnectionAllowsVirtualRouterWithoutAPIKey(t *testing.T) {
	install := 0
	fc := &fulfillContext{integrations: []Integration{{
		ID:             "virt-1",
		Name:           "Virtual Library",
		Enabled:        true,
		CapabilityID:   VirtualLibraryRequestsCapability,
		InstallationID: &install,
		BaseURL:        "",
		APIKeyRef:      "",
	}}}
	conn, installID, capID, err := (&Service{}).routedConnection(context.Background(), fc, RouteDecision{RouteName: "Virtual Route", IntegrationID: "virt-1"}, MediaTypeMovie, Quality1080p)
	if err != nil {
		t.Fatalf("routedConnection: %v", err)
	}
	if installID != 0 || capID != VirtualLibraryRequestsCapability {
		t.Fatalf("installID=%d, capID=%q", installID, capID)
	}
	if conn.APIKey != "core-managed" {
		t.Fatalf("APIKey = %q, want core-managed", conn.APIKey)
	}
	if conn.BaseURL != "virtual://streaming" {
		t.Fatalf("BaseURL = %q, want virtual://streaming", conn.BaseURL)
	}
}

func TestCreateIntegrationDefaultsVirtualRouterFields(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)
	install := 0
	created, err := svc.CreateIntegration(context.Background(), Viewer{UserID: 1, IsAdmin: true}, Integration{
		Name:           "Virtual Library",
		CapabilityID:   VirtualLibraryRequestsCapability,
		InstallationID: &install,
		BaseURL:        "",
		APIKeyRef:      "",
	})
	if err != nil {
		t.Fatalf("CreateIntegration: %v", err)
	}
	if created.BaseURL != "virtual://streaming" {
		t.Fatalf("created.BaseURL = %q, want virtual://streaming", created.BaseURL)
	}
	if created.APIKeyRef != "core-managed" {
		t.Fatalf("created.APIKeyRef = %q, want core-managed", created.APIKeyRef)
	}
}

func TestSubmitApprovedSkipsUnknownQuality(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	// Plugin returns a bogus quality alongside a valid one.
	router := &fakeRouterProvider{targetsOverride: []RouterTarget{
		{Quality: Quality("720p"), ConnectionID: "router-1", ExternalID: "ext-bad", Status: StatusQueued},
		{Quality: Quality1080p, ConnectionID: "router-1", ExternalID: "ext-hd", Status: StatusQueued},
	}}
	svc := newTestService(store)
	svc.SetRouterProvider(router)
	// Pin an HD ceiling: this test is about skipping an unknown quality, not 4K
	// entitlement, so keep it to a single requested quality (1080p).
	svc.SetEntitlementResolver(fixedCeiling{q: "1080p"})

	mustSubmitApprovedMovie(t, svc, store)
	targets, _ := store.ListTargets(context.Background(), "r1")
	if len(targets) != 1 {
		t.Fatalf("targets = %d, want 1 (720p skipped, 1080p persisted)", len(targets))
	}
	for _, tg := range targets {
		if tg.Quality == Quality("720p") {
			t.Fatalf("a 720p target was persisted: %+v", tg)
		}
	}
}

func TestSubmitApprovedSkipsUnknownConnectionTarget(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	router := &fakeRouterProvider{targetsOverride: []RouterTarget{
		{Quality: Quality1080p, ConnectionID: "missing-router", ExternalID: "ext-hd", Status: StatusQueued},
	}}
	svc := newTestService(store)
	svc.SetRouterProvider(router)
	svc.SetEntitlementResolver(fixedCeiling{q: "1080p"})

	got, err := submitApprovedMovie(svc, store)
	if err != nil {
		t.Fatalf("submit must not abort on an unknown plugin connection: %v", err)
	}
	if got.Outcome != OutcomeFailed {
		t.Fatalf("outcome = %q, want failed missing-quality target", got.Outcome)
	}
	targets, _ := store.ListTargets(context.Background(), "r1")
	if len(targets) != 1 || targets[0].IntegrationID != "" || targets[0].Status != StatusFailed {
		t.Fatalf("targets = %+v, want one failed target without unknown integration id", targets)
	}
}

func TestSubmitApprovedCoercesUnknownStatusToQueued(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInst("router-1")}
	router := &fakeRouterProvider{targetsOverride: []RouterTarget{
		{Quality: Quality1080p, ConnectionID: "router-1", ExternalID: "ext-hd", Status: Status("bogus")},
	}}
	svc := newTestService(store)
	svc.SetRouterProvider(router)
	// Pin an HD ceiling: this test is about status coercion, not 4K entitlement,
	// so keep it to a single requested quality (1080p).
	svc.SetEntitlementResolver(fixedCeiling{q: "1080p"})

	mustSubmitApprovedMovie(t, svc, store)
	targets, _ := store.ListTargets(context.Background(), "r1")
	if len(targets) != 1 || targets[0].Status != StatusQueued {
		t.Fatalf("targets = %+v, want one StatusQueued target (unknown status coerced)", targets)
	}
}

func TestSubmitApprovedUnboundInstallationDefersWithGuidance(t *testing.T) {
	store := newFakeStore()
	// A router connection that exists but is not bound to a plugin installation
	// (the migration leaves installation_id NULL for pre-existing rows).
	unbound := routerInst("router-unbound")
	unbound.InstallationID = nil
	store.integrations = []Integration{unbound}
	svc := newTestService(store)
	svc.SetRouterProvider(&fakeRouterProvider{})

	got, err := submitApprovedMovie(svc, store)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if got.Status != StatusApproved || got.Outcome != OutcomeActive ||
		got.LastError != msgRouterUnbound {
		t.Fatalf("request = %+v, want approved with unbound-installation guidance and a retry scheduled", got)
	}
}

func TestSubmitApprovedPopulatesRequesterIdentity(t *testing.T) {
	store := newFakeStore()
	store.integrations = []Integration{routerInstOn("router-1", 1)}
	service, router := newRoutedService(store)
	service.SetRequesterIdentityResolver(&fakeRequesterIdentity{email: "u@example.com", username: "bob"})

	mustSubmitApprovedMovie(t, service, store)
	if router.gotRequesterEmail != "u@example.com" || router.gotRequesterUsername != "bob" {
		t.Fatalf("descriptor identity = %q/%q, want u@example.com/bob", router.gotRequesterEmail, router.gotRequesterUsername)
	}
}

type fakeRequesterIdentity struct {
	email, username string
	err             error
	gotUserID       int
}

func (f *fakeRequesterIdentity) ResolveRequester(_ context.Context, userID int) (string, string, error) {
	f.gotUserID = userID
	return f.email, f.username, f.err
}

func TestSubmitApprovedSkipsTargetForHealthyQuality(t *testing.T) {
	store := newFakeStore()
	store.settings.ForceDualQuality = true // want 1080p + 2160p
	store.integrations = []Integration{routerInst("router-1")}
	// Seed a healthy 1080p target; the plugin (misbehaving) returns one anyway.
	if _, err := store.CreateTarget(context.Background(), Target{
		RequestID: "r1", IntegrationID: "router-1", Quality: Quality1080p, Status: StatusQueued, ExternalID: "ext-existing",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	router := &fakeRouterProvider{targetsOverride: []RouterTarget{
		{Quality: Quality1080p, ConnectionID: "router-1", ExternalID: "ext-dupe", Status: StatusQueued},
		{Quality: Quality2160p, ConnectionID: "router-1", ExternalID: "ext-uhd", Status: StatusQueued},
	}}
	svc := newTestService(store)
	svc.SetRouterProvider(router)

	req := Request{ID: "r1", MediaType: MediaTypeMovie, Status: StatusApproved, Outcome: OutcomeActive, RequestedByUserID: 7}
	store.requests["r1"] = &req
	if _, err := svc.submitApprovedRequest(context.Background(), req, Viewer{UserID: 7, IsAdmin: true}, nil); err != nil {
		t.Fatalf("submit must not error on a duplicate of a healthy quality: %v", err)
	}
	targets, _ := store.ListTargets(context.Background(), "r1")
	if len(targets) != 2 {
		t.Fatalf("targets = %d, want 2 (existing 1080p kept + new 2160p; dup 1080p skipped)", len(targets))
	}
	count1080 := 0
	for _, tg := range targets {
		if tg.Quality == Quality1080p {
			count1080++
		}
	}
	if count1080 != 1 {
		t.Fatalf("1080p targets = %d, want 1 (no duplicate persisted)", count1080)
	}
}
