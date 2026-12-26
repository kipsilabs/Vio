package apiv2

import (
	"cmp"
	"context"
	"slices"
	"time"

	mediarequests "github.com/Silo-Server/silo-server/internal/requests"
)

// fakeRequests is a MediaRequestService over a fixed request list and
// canned provider answers; it records the last call it saw.
type fakeRequests struct {
	requests []*mediarequests.Request
	err      error

	lastViewer       mediarequests.Viewer
	lastFilter       mediarequests.ListFilter
	lastCreate       mediarequests.CreateRequestInput
	lastDetailSource string
	lastCall         string
	lastArgs         []any
}

// fixtureMediaRequest is an approved movie request with one queued target.
// The target names its download server and routing rule, which only an
// admin sees.
func fixtureMediaRequest(id string, tmdbID int) *mediarequests.Request {
	year := 1995
	approved := fixedTime()
	return &mediarequests.Request{
		ID: id, Provider: "tmdb", MediaType: mediarequests.MediaTypeMovie, TMDBID: tmdbID, Title: "Heat", Year: &year,
		Status: mediarequests.StatusApproved, Outcome: mediarequests.OutcomeActive, RequestedByUserID: 1, RequestedByProfileID: "p-owner",
		IntegrationKind: "radarr", Targets: []mediarequests.Target{{
			ID: 42, RequestID: id, IntegrationID: "integration-1", IntegrationKind: "radarr", InstanceName: "Radarr",
			Quality: mediarequests.Quality1080p, ExternalID: "7", ExternalStatus: "queued", Status: mediarequests.StatusQueued,
			RouteName: "Movies", CreatedAt: fixedTime(), UpdatedAt: fixedTime(),
		}},
		CreatedAt: fixedTime(), UpdatedAt: fixedTime(), ApprovedAt: &approved,
	}
}

func (f *fakeRequests) record(viewer mediarequests.Viewer, call string, args ...any) error {
	f.lastViewer, f.lastCall, f.lastArgs = viewer, call, args
	return f.err
}

func (f *fakeRequests) Search(_ context.Context, viewer mediarequests.Viewer, query string, mediaType mediarequests.MediaType, page int) (*mediarequests.MediaPage, error) {
	panic("unused")
}

func (f *fakeRequests) DiscoverRow(_ context.Context, viewer mediarequests.Viewer, rowID string, page int) (*mediarequests.DiscoverySection, error) {
	panic("unused")
}

func (f *fakeRequests) DiscoverRows(_ context.Context, viewer mediarequests.Viewer) (*mediarequests.DiscoverLayoutPage, error) {
	panic("unused")
}

func (f *fakeRequests) GetDetail(_ context.Context, viewer mediarequests.Viewer, mediaType mediarequests.MediaType, tmdbID int) (*mediarequests.MediaDetail, error) {
	panic("unused")
}

func (f *fakeRequests) CreateRequest(_ context.Context, viewer mediarequests.Viewer, input mediarequests.CreateRequestInput) (*mediarequests.Request, error) {
	f.lastCreate = input
	if err := f.record(viewer, "create"); err != nil {
		return nil, err
	}
	req := fixtureMediaRequest("r-new", input.TMDBID)
	req.Title, req.Status, req.Targets, req.ApprovedAt = input.Title, mediarequests.StatusPending, nil, nil
	return req, nil
}

func (f *fakeRequests) ListMine(_ context.Context, viewer mediarequests.Viewer, filter mediarequests.ListFilter) ([]*mediarequests.Request, error) {
	f.lastFilter = filter
	if err := f.record(viewer, "listMine"); err != nil {
		return nil, err
	}
	var out []*mediarequests.Request
	for _, r := range f.requests {
		if r.RequestedByUserID != viewer.UserID {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *mediarequests.Request) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	})
	out = out[filter.Offset:]
	return out, nil
}

func (f *fakeRequests) GetRequest(_ context.Context, viewer mediarequests.Viewer, id string) (*mediarequests.Request, error) {
	panic("unused")
}

func (f *fakeRequests) ListStudios(_ context.Context, viewer mediarequests.Viewer) ([]mediarequests.DiscoverBrandCard, error) {
	panic("unused")
}

func (f *fakeRequests) ListNetworks(_ context.Context, viewer mediarequests.Viewer) ([]mediarequests.DiscoverBrandCard, error) {
	panic("unused")
}

func (f *fakeRequests) ListGenres(_ context.Context, viewer mediarequests.Viewer) ([]mediarequests.DiscoverBrandCard, error) {
	panic("unused")
}

func (f *fakeRequests) BrowseStudio(_ context.Context, viewer mediarequests.Viewer, slug, sort string, page int) (*mediarequests.DiscoverBrowseResponse, error) {
	panic("unused")
}

func (f *fakeRequests) BrowseNetwork(_ context.Context, viewer mediarequests.Viewer, slug, sort string, page int) (*mediarequests.DiscoverBrowseResponse, error) {
	panic("unused")
}

func (f *fakeRequests) BrowseGenre(_ context.Context, viewer mediarequests.Viewer, slug string, mediaType mediarequests.MediaType, sort string, page int) (*mediarequests.DiscoverBrowseResponse, error) {
	panic("unused")
}

func (f *fakeRequests) Follow(_ context.Context, viewer mediarequests.Viewer, target mediarequests.FollowTarget) (mediarequests.RequestState, error) {
	panic("unused")
}

func (f *fakeRequests) Unfollow(_ context.Context, viewer mediarequests.Viewer, target mediarequests.FollowTarget) error {
	panic("unused")
}

// SeasonRequestState offers season 1 and reports season 2 as requested by
// someone else, not yet followed by the viewer.
func (f *fakeRequests) SeasonRequestState(_ context.Context, _ mediarequests.Viewer, title mediarequests.SeasonRequestTitle) (mediarequests.SeasonRequestState, error) {
	switch title.Season {
	case 1:
		return mediarequests.SeasonRequestState{State: mediarequests.SeasonRequestRequestable, Request: &mediarequests.CreateRequestInput{
			MediaType: mediarequests.MediaTypeSeries, TMDBID: title.TMDBID, TVDBID: title.TVDBID, IMDbID: title.IMDbID, Title: title.Title, Year: title.Year, Seasons: []int{title.Season},
		}}, nil
	case 2:
		return mediarequests.SeasonRequestState{State: mediarequests.SeasonRequestRequested, TMDBID: title.TMDBID}, nil
	}
	return mediarequests.SeasonRequestState{State: mediarequests.SeasonRequestNone}, nil
}

func requestDeps(svc *fakeRequests) Dependencies {
	deps := pilotDeps(nil, nil)
	if svc != nil {
		deps.Requests = svc
	}
	return deps
}

func fixtureRequests() *fakeRequests {
	other := fixtureMediaRequest("r-3", 951)
	other.RequestedByUserID, other.RequestedByProfileID = 2, "p-primary"
	pending := fixtureMediaRequest("r-2", 950)
	pending.Status = mediarequests.StatusPending
	// r-1 is downloading, so the fixtures show a request with download
	// progress next to ones without.
	downloading := fixtureMediaRequest("r-1", 949)
	downloading.Status = mediarequests.StatusDownloading
	downloading.Targets[0].Status = mediarequests.StatusDownloading
	downloading.Targets[0].Download = fixtureDownload()
	return &fakeRequests{requests: []*mediarequests.Request{downloading, pending, other}}
}

// fixtureDownload is a 4 GiB download 43% of the way.
func fixtureDownload() *mediarequests.DownloadProgress {
	eta := fixedTime().Add(12 * time.Minute)
	return &mediarequests.DownloadProgress{
		Phase: mediarequests.DownloadPhaseDownloading, BytesTotal: 4294967296, BytesLeft: 2448131358,
		EstimatedCompletion: &eta, Downloads: 1, UpdatedAt: fixedTime(),
	}
}

var requestOwner = with(bearer(memberToken), "X-Profile-Id", "p-owner")

func TestCreateRequest(t *testing.T) {
	svc := fixtureRequests()
	h := newTestHandler(t, requestDeps(svc))
	body := `{"media_type":"series","tmdb_id":1399,"title":"Game of Thrones","year":2011,"tvdb_id":121361,"season_source":"tmdb"}`
	rec := do(t, h, http.MethodPost, "/api/v2/requests", body, requestOwner)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		ID, Status, MediaType, Title string
		TMDBID                       int    `json:"tmdb_id"`
		Targets                      []any  `json:"targets"`
		RequestedByUserID            string `json:"requested_by_user_id"`
		CreatedAt                    string `json:"created_at"`
	}
	decodeBody(t, rec.Body, &got)
	if got.ID != "r-new" || got.Status != "pending" || got.TMDBID != 1399 || got.Title != "Game of Thrones" || got.Targets == nil || got.RequestedByUserID != "1" || got.CreatedAt != "2026-01-02T03:04:05.678Z" {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if svc.lastViewer != (mediarequests.Viewer{UserID: 1, ProfileID: "p-owner"}) || svc.lastCreate.MediaType != mediarequests.MediaTypeSeries || svc.lastCreate.TVDBID == nil || *svc.lastCreate.TVDBID != 121361 {
		t.Fatalf("viewer %+v create %+v", svc.lastViewer, svc.lastCreate)
	}
	if svc.lastCreate.SeasonSource != "tmdb" {
		t.Fatalf("season source = %q, want tmdb", svc.lastCreate.SeasonSource)
	}

	// A second active request for the same media is a 409, never a duplicate.
	rec = do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"movie","tmdb_id":949,"title":"Heat"}`, requestOwner)
	requireProblem(t, rec, TypeConflict)

	// Typed validation: the media type enum and a blank title.
	rec = do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"tv","tmdb_id":949,"title":""}`, requestOwner)
	p := requireProblem(t, rec, TypeValidationFailed)
	if len(p.Errors) != 2 {
		t.Fatalf("errors = %+v", p.Errors)
	}
	// An unknown member is refused.
	requireProblem(t, do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"movie","tmdb_id":1,"title":"x","quality":"4k"}`, requestOwner), TypeValidationFailed)

	// A season refused by the service names the seasons field.
	svc.err = &mediarequests.ValidationError{FieldErrors: map[string]string{"seasons": "Season numbers start at 1."}}
	p = requireProblem(t, do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"series","tmdb_id":1399,"title":"x","seasons":[0]}`, requestOwner), TypeValidationFailed)
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.seasons" {
		t.Fatalf("errors = %+v, want one at body.seasons", p.Errors)
	}
	svc.err = nil

	// Service decisions render as problems.
	svc.err = mediarequests.QuotaError{Used: 5, Limit: 5, WindowDays: 7}
	rec = do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"movie","tmdb_id":7,"title":"x"}`, requestOwner)
	if p := requireProblem(t, rec, TypeRateLimited); !strings.Contains(p.Detail, "5 of 5") {
		t.Fatalf("detail = %q", p.Detail)
	}
	svc.err = mediarequests.ErrRequestsDisabled
	requireProblem(t, do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"movie","tmdb_id":7,"title":"x"}`, requestOwner), TypeCapabilityDisabled)
	svc.err = mediarequests.ErrUserBlocked
	requireProblem(t, do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"movie","tmdb_id":7,"title":"x"}`, requestOwner), TypePermissionDenied)
	svc.err = &mediarequests.ValidationError{FieldErrors: map[string]string{"root_folder": "pick one"}, FormError: "Radarr rejected the request"}
	p = requireProblem(t, do(t, h, http.MethodPost, "/api/v2/requests", `{"media_type":"movie","tmdb_id":7,"title":"x"}`, requestOwner), TypeValidationFailed)
	if p.Detail != "Radarr rejected the request" || len(p.Errors) != 1 || p.Errors[0].Location != "body.root_folder" {
		t.Fatalf("problem = %+v", p)
	}
}

func TestGetRequest(t *testing.T) {
	h := newTestHandler(t, requestDeps(fixtureRequests()))
	rec := do(t, h, http.MethodGet, "/api/v2/requests/r-1", "", requestOwner)
	var got struct {
		ID      string `json:"id"`
		Targets []struct {
			ID        string `json:"id"`
			RequestID string `json:"request_id"`
		} `json:"targets"`
		ApprovedAt string `json:"approved_at"`
	}
	decodeBody(t, rec.Body, &got)
	if rec.Code != 200 || got.ID != "r-1" || len(got.Targets) != 1 || got.Targets[0].ID != "42" || got.Targets[0].RequestID != "r-1" || got.ApprovedAt != "2026-01-02T03:04:05.678Z" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	requireProblem(t, do(t, h, http.MethodGet, "/api/v2/requests/r-404", "", requestOwner), TypeNotFound)
	// Another account's request is forbidden to a member and visible to an admin.
	requireProblem(t, do(t, h, http.MethodGet, "/api/v2/requests/r-3", "", requestOwner), TypePermissionDenied)
	if rec := do(t, h, http.MethodGet, "/api/v2/requests/r-3", "", with(bearer(adminToken), "X-Profile-Id", "p-primary")); rec.Code != 200 {
		t.Fatalf("admin: %d %s", rec.Code, rec.Body.String())
	}
}

// A request's download server details are for admins only: the servers and
// routing rules a request went to, the servers' own ids and raw statuses, and
// errors that can name them.
var (
	adminRequestMembers = []string{"integration_kind", "external_id", "external_status", "last_error"}
	adminTargetMembers  = []string{"integration_id", "integration_kind", "instance_name", "external_id", "external_status", "last_error", "route_name"}
	// serverRequestMembers and serverTargetMembers are the ones
	// fixtureMediaRequest fills; withSubmissionErrors fills the rest.
	serverRequestMembers = []string{"integration_kind"}
	serverTargetMembers  = []string{"integration_id", "integration_kind", "instance_name", "external_id", "external_status", "route_name"}
	// requesterTargetMembers are what every viewer gets on a target.
	requesterTargetMembers = []string{"id", "request_id", "quality", "is_anime", "status", "created_at", "updated_at"}
)

// withSubmissionErrors adds the rest of the admin details: the errors a failed
// submission leaves, which name a server and a routing rule, and the request's
// own server fields.
func withSubmissionErrors(r *mediarequests.Request) {
	r.ExternalID, r.ExternalStatus = "3", "5"
	r.LastError = `route "Movies" sends to "Radarr", which is disabled`
	for i := range r.Targets {
		r.Targets[i].LastError = `Post "http://radarr.lan:7878/api/v3/movie": connection refused`
	}
}
