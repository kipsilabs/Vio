package apiv2

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/adminjob"
	"github.com/Silo-Server/silo-server/internal/api/handlers"
	catalogsvc "github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/metadata"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/policy"
)

type fakeAdminItemMetadata struct {
	calls, userID int
	id            string
	mode          adminjob.ItemRefreshMode
	update        handlers.UpdateItemMetadataRequest
	// resultType shapes the detail the fake answers, so tests can exercise
	// leaf and non-leaf documents. Empty means movie.
	resultType string
	clear      []string
}

func (f *fakeAdminItemMetadata) CreateItemMetadataRefresh(_ context.Context, id string, mode adminjob.ItemRefreshMode, userID int) (*models.AdminJob, error) {
	f.calls++
	f.id, f.mode, f.userID = id, mode, userID
	return &models.AdminJob{ID: "item-refresh-1", JobType: adminjob.JobTypeItemRefresh, Status: adminjob.StatusQueued, CreatedByUserID: userID, RequestedAt: fixedTime()}, nil
}
func (f *fakeAdminItemMetadata) ResolveItemMetadataRefresh(_ context.Context, id string, mode adminjob.ItemRefreshMode) (*adminjob.ItemRefreshRequest, error) {
	f.id, f.mode = id, mode
	return &adminjob.ItemRefreshRequest{RequestedContentID: id, Mode: mode}, nil
}
func (f *fakeAdminItemMetadata) QueueItemMetadataRefresh(_ context.Context, payload *adminjob.ItemRefreshRequest, userID int) (*models.AdminJob, error) {
	f.calls++
	f.id, f.userID = payload.RequestedContentID, userID
	return &models.AdminJob{ID: "item-refresh-1", JobType: adminjob.JobTypeItemRefresh, Status: adminjob.StatusQueued, CreatedByUserID: userID, RequestedAt: fixedTime()}, nil
}
func (f *fakeAdminItemMetadata) UpdateCatalogItemMetadata(_ context.Context, id string, req handlers.UpdateItemMetadataRequest, cleared []string) (*catalogsvc.ItemDetail, error) {
	f.calls++
	f.id, f.update, f.clear = id, req, cleared
	resultType := f.resultType
	if resultType == "" {
		resultType = "movie"
	}
	return &catalogsvc.ItemDetail{ContentID: id, Title: "Updated", Type: resultType}, nil
}

// fakeVirtualDiscoverySource answers only the eligibility read; the editor
// route never starts a discovery, so Discover is not implemented.
type fakeVirtualDiscoverySource struct {
	hasVirtual bool
	err        error
}

func (f *fakeVirtualDiscoverySource) DiscoverVirtualCandidates(context.Context, int, string, string, catalogsvc.AccessFilter, handlers.VirtualDiscoveryMode) ([]catalogsvc.FileVersion, error) {
	return nil, nil
}

func (f *fakeVirtualDiscoverySource) HasVirtualSource(context.Context, string) (bool, error) {
	return f.hasVirtual, f.err
}

// TestUpdateAdminItemMetadataShapesHasVirtualSource pins the editor
// document's hint eligibility: leaf virtual media carry the boolean,
// non-leaf media leave it out, matching the read detail's contract.
func TestUpdateAdminItemMetadataShapesHasVirtualSource(t *testing.T) {
	for _, tc := range []struct {
		name       string
		resultType string
		hasVirtual bool
		wantField  bool
		wantValue  bool
	}{
		{name: "virtual movie", resultType: "movie", hasVirtual: true, wantField: true, wantValue: true},
		{name: "local movie", resultType: "movie", hasVirtual: false, wantField: false},
		{name: "series", resultType: "series", hasVirtual: true, wantField: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := pilotDeps(nil, nil)
			f := &fakeAdminItemMetadata{resultType: tc.resultType}
			deps.AdminItemMetadata = f
			deps.PermissionGates[policy.PermissionMetadataCuration] = adminTranslationGate
			deps.VirtualCandidatesDiscovery = &fakeVirtualDiscoverySource{hasVirtual: tc.hasVirtual}
			h := newTestHandler(t, deps)

			rec := do(t, h, "PATCH", Prefix+"/admin/items/item-1/metadata", `{"title":"Updated"}`, bearer(memberToken))
			if rec.Code != 200 {
				t.Fatalf("update: %d %s", rec.Code, rec.Body)
			}
			var detail CatalogItemDetail
			decodeJSON(t, rec.Body, &detail)
			if tc.wantField {
				if detail.HasVirtualSource == nil || *detail.HasVirtualSource != tc.wantValue {
					t.Fatalf("has_virtual_source = %v, want %v", detail.HasVirtualSource, tc.wantValue)
				}
			} else if detail.HasVirtualSource != nil {
				t.Fatalf("has_virtual_source = %v, want absent", *detail.HasVirtualSource)
			}
		})
	}
}
func TestAdminItemMetadataTransport(t *testing.T) {
	deps := pilotDeps(nil, nil)
	f := &fakeAdminItemMetadata{}
	deps.AdminItemMetadata = f
	deps.PermissionGates[policy.PermissionMetadataCuration] = adminTranslationGate
	h := newTestHandler(t, deps)
	path := Prefix + "/admin/items/item-1"
	rec := do(t, h, "POST", path+"/refresh-metadata", `{}`, bearer(memberToken))
	if rec.Code != 202 || f.calls != 1 || f.mode != adminjob.ItemRefreshModeQuick || f.userID != 1 || rec.Header().Get("Location") != Prefix+"/admin/jobs/item-refresh-1" {
		t.Fatalf("refresh: %d %s %#v", rec.Code, rec.Body, f)
	}
	rec = do(t, h, "PATCH", path+"/metadata", `{"overview":"","genres":[],"year":0,"title":null}`, bearer(memberToken))
	if rec.Code != 200 || f.update.Overview == nil || *f.update.Overview != "" || f.update.Genres == nil || len(*f.update.Genres) != 0 || f.update.Year == nil || *f.update.Year != 0 || f.update.Title != nil || len(f.clear) != 0 || !strings.Contains(rec.Body.String(), `"title":"Updated"`) {
		t.Fatalf("update: %d %s %#v", rec.Code, rec.Body, f.update)
	}
	// An explicit null clears a nullable member; omission and a null on a
	// member that cannot be cleared leave the value alone.
	rec = do(t, h, "PATCH", path+"/metadata", `{"rating_imdb":null,"release_date":null,"air_date":null,"rating_tmdb":6.5,"year":null}`, bearer(memberToken))
	if rec.Code != 200 || !slices.Equal(f.clear, []string{"rating_imdb", "release_date", "air_date"}) || f.update.RatingIMDB != nil || f.update.RatingTMDB == nil || *f.update.RatingTMDB != 6.5 || f.update.Year != nil {
		t.Fatalf("clear: %d %s clear=%v %#v", rec.Code, rec.Body, f.clear, f.update)
	}
	// status is the match status; a null is omission, like the other members
	// that cannot be cleared.
	rec = do(t, h, "PATCH", path+"/metadata", `{"status":"matched"}`, bearer(memberToken))
	if rec.Code != 200 || f.update.Status == nil || *f.update.Status != "matched" {
		t.Fatalf("match status: %d %s %#v", rec.Code, rec.Body, f.update)
	}
	rec = do(t, h, "PATCH", path+"/metadata", `{"status":null}`, bearer(memberToken))
	if rec.Code != 200 || f.update.Status != nil {
		t.Fatalf("null status: %d %s %#v", rec.Code, rec.Body, f.update)
	}
	before := f.calls
	rec = do(t, h, "POST", path+"/refresh-metadata", `{"mode":"wrong"}`, bearer(memberToken))
	if rec.Code != 422 || f.calls != before {
		t.Fatalf("invalid mode: %d", rec.Code)
	}
	rec = do(t, h, "PATCH", path+"/metadata", `{"status":"Ended"}`, bearer(memberToken))
	if rec.Code != 422 || f.calls != before {
		t.Fatalf("invalid status: %d %s", rec.Code, rec.Body)
	}
	for _, tc := range []struct{ method, path string }{{"POST", "/refresh-metadata"}, {"PATCH", "/metadata"}} {
		rec = do(t, h, tc.method, Prefix+"/admin/items/forbidden"+tc.path, `{}`, bearer(adminToken))
		if rec.Code != 403 || f.calls != before {
			t.Fatalf("permission: %d calls=%d", rec.Code, f.calls)
		}
	}
}
func TestAdminItemMetadataRejectsMalformedDates(t *testing.T) {
	deps := pilotDeps(nil, nil)
	f := &fakeAdminItemMetadata{}
	deps.AdminItemMetadata = f
	deps.PermissionGates[policy.PermissionMetadataCuration] = adminTranslationGate
	h := newTestHandler(t, deps)
	path := Prefix + "/admin/items/item-1/metadata"
	// Each date member once: values that don't parse, and year 0, which
	// time.Parse accepts but PostgreSQL's date type does not. Every bad member
	// is named and nothing reaches the service.
	p := requireProblem(t, do(t, h, "PATCH", path, `{"release_date":"","first_air_date":"2024-02-30","last_air_date":"0000-01-01","air_date":"2024-02-29T00:00:00Z","title":"Kept"}`, bearer(memberToken)), TypeValidationFailed)
	var locations []string
	for _, e := range p.Errors {
		if e.Code != codeInvalid {
			t.Fatalf("errors = %+v", p.Errors)
		}
		locations = append(locations, e.Location)
	}
	if !slices.Equal(locations, []string{"body.release_date", "body.first_air_date", "body.last_air_date", "body.air_date"}) || f.calls != 0 {
		t.Fatalf("errors = %+v calls=%d", p.Errors, f.calls)
	}
	// A real date is accepted and null still clears.
	rec := do(t, h, "PATCH", path, `{"release_date":"2024-02-29","air_date":null}`, bearer(memberToken))
	if rec.Code != 200 || f.calls != 1 || !slices.Equal(f.clear, []string{"air_date"}) {
		t.Fatalf("valid date: %d %s clear=%v", rec.Code, rec.Body, f.clear)
	}
}
func adminCatalogItemMetadataFixtureCases() []fixtureCase {
	return []fixtureCase{
		{name: "admin_item_refresh_queued", operationID: "refreshAdminItemMetadata", method: "POST", path: Prefix + "/admin/items/item-1/refresh-metadata", body: `{"mode":"complete"}`, headers: bearer(memberToken), status: 202, schema: "#/components/schemas/AdminTaskJob", assertHeaders: []string{"Content-Type", "Location", "Retry-After"}, scenario: "A delegated curator receives a persisted refresh job without administrator-only payloads."},
		{name: "admin_item_metadata_updated", operationID: "updateAdminItemMetadata", method: "PATCH", path: Prefix + "/admin/items/item-1/metadata", body: `{"title":"Updated"}`, headers: bearer(memberToken), status: 200, schema: "#/components/schemas/CatalogItemDetail", assertHeaders: []string{"Content-Type"}, scenario: "Successful curation returns canonical catalog detail after persistence."},
	}
}

// Lock changes that contradict each other are refused, and one lock added while
// another is removed is accepted.
func TestLockChangesRejectContradictions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    AdminItemMetadataUpdate
		refused bool
	}{
		{"add one, remove the last field", AdminItemMetadataUpdate{LockFields: []int{14}, UnlockFields: []int{int(metadata.FieldLanguage)}}, false},
		{"with a replacement list", AdminItemMetadataUpdate{LockedFields: &[]int{}, LockFields: []int{14}}, true},
		{"the same lock both ways", AdminItemMetadataUpdate{LockFields: []int{14}, UnlockFields: []int{14}}, true},
		{"no such field", AdminItemMetadataUpdate{UnlockFields: []int{1 << 40}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if problem := rejectMalformedMetadataDates(tc.body); (problem != nil) != tc.refused {
				t.Errorf("problem = %v, want refused %v", problem, tc.refused)
			}
		})
	}
}
