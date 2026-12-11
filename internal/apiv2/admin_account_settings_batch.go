package apiv2

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/Silo-Server/silo-server/internal/api/handlers"
)

// An administrator's batch write of setting values: every entry is validated
// as the single write or delete would validate it, then all are written in
// one store transaction. A refused entry names its position and member and
// nothing is written.

// adminAccountSettingsBatch is the slice of *handlers.SettingValuesHandler the
// batch uses, asserted on reg.deps.AdminAccountSettings.
type adminAccountSettingsBatch interface {
	BatchAdminAccountSettings(context.Context, int, []handlers.AdminSettingBatchEntry) ([]handlers.ExplicitSettingValueView, error)
}

func (reg *Registry) adminAccountSettingsBatch() (adminAccountSettingsBatch, *Problem) {
	svc, ok := reg.deps.AdminAccountSettings.(adminAccountSettingsBatch)
	if !ok {
		return nil, unavailable("administrator settings batch")
	}
	return svc, nil
}

// AdminSettingBatchEntry is one entry of an administrator settings batch: the
// identity setAdminUserSettingValue takes in its path and query, and either
// the value to store there or delete.
type AdminSettingBatchEntry struct {
	Key          string    `json:"key" required:"true" minLength:"1" maxLength:"128" doc:"The setting key, as defined in the settings contract" example:"ui.theme"`
	Scope        string    `json:"scope" required:"true" enum:"account,profile,profile_client,profile_device,profile_library,profile_series" doc:"The scope the value is stored at" example:"profile"`
	ProfileID    ID        `json:"profile_id,omitempty" doc:"The account's profile the value belongs to; required for every scope but account, and refused at account scope" example:"p-owner"`
	ClientFamily string    `json:"client_family,omitempty" enum:"tv,mobile,tablet,desktop,web" doc:"The client family of a profile_client value; required at that scope and refused at every other" example:"tv"`
	DeviceID     string    `json:"device_id,omitempty" maxLength:"128" doc:"The device of a profile_device value; required at that scope and refused at every other" example:"tv-1"`
	LibraryID    ID        `json:"library_id,omitempty" doc:"The library of a profile_library value; required at that scope and refused at every other" example:"3"`
	SeriesID     string    `json:"series_id,omitempty" maxLength:"128" doc:"The series of a profile_series value; required at that scope and refused at every other" example:"tv:12345"`
	Value        JSONValue `json:"value,omitempty" doc:"The value to store, validated and normalized against the key's value_schema; required unless delete is true, and absent when it is"`
	Delete       bool      `json:"delete,omitempty" doc:"true clears the value at this identity so it inherits again; clearing a value that is not stored changes nothing" example:"false"`
}

// AdminSettingBatch is the updateAdminUserSettingValues request body.
type AdminSettingBatch struct {
	Entries []AdminSettingBatchEntry `json:"entries" required:"true" minItems:"1" maxItems:"200" doc:"The values to store or clear, applied together or not at all; no two entries may change the same stored value"`
}

// AdminSettingBatchInput is the updateAdminUserSettingValues request.
type AdminSettingBatchInput struct {
	ID   ID `path:"id" doc:"The account" example:"7"`
	Body AdminSettingBatch
}

// The batch entry's scope and client-family member names, as the settings
// seam spells them.
const (
	fieldScope        = "scope"
	fieldClientFamily = "client_family"
)

// adminBatchEntryFields are the seam's field names that are members of a
// batch entry, so a refusal locates at body.entries[i].<member>.
var adminBatchEntryFields = map[string]bool{
	fieldKey: true, fieldScope: true, "profile_id": true, fieldClientFamily: true, fieldDeviceID: true,
	fieldLibraryID: true, fieldSeriesID: true, "value": true,
}

// adminSettingBatchProblem renders the batch's refusal. A refused entry is a
// validation failure located at that entry, whatever status a single write of
// it would answer (an unknown key, profile or library included): the account
// the path names exists, and the entry is request input. Every member of the
// entry the seam refused gets its own error at body.entries[i].<member>.
func adminSettingBatchProblem(err error) *Problem {
	var entryErr *handlers.SettingBatchEntryError
	if errors.As(err, &entryErr) && entryErr.Err.Status < http.StatusInternalServerError {
		entry := "body.entries[" + strconv.Itoa(entryErr.Index) + "]"
		locate := func(field string) string {
			if adminBatchEntryFields[field] {
				return entry + "." + field
			}
			return entry
		}
		var members handlers.SettingMemberErrors
		if !errors.As(entryErr.Err, &members) {
			members = handlers.SettingMemberErrors{entryErr.Err}
		}
		return settingMemberProblem(members, locate)
	}
	var apiErr *handlers.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotImplemented {
		return NewProblem(TypeCapabilityUnsupported, apiErr.Message)
	}
	return settingValueProblem(err, map[string]string{"entries": "body.entries"})
}

// settingMemberProblem is 422 validation_failed with one error per refused
// member, each at the location locate gives its field.
func settingMemberProblem(members handlers.SettingMemberErrors, locate func(field string) string) *Problem {
	p := NewProblem(TypeValidationFailed, "The request did not pass validation; see errors.")
	for _, m := range members {
		p = p.WithErrors(ProblemError{Location: locate(m.Field), Code: codeInvalid, Detail: m.Message})
	}
	return p
}

// explicitSettingValueOf converts a stored value view for the response.
func explicitSettingValueOf(v handlers.ExplicitSettingValueView) (ExplicitSettingValue, *Problem) {
	updatedAt, p := storedInstant(v.UpdatedAt)
	if p != nil {
		return ExplicitSettingValue{}, p
	}
	return ExplicitSettingValue{
		Key: v.Key, Scope: v.Scope, ProfileID: ID(v.ProfileID), ClientFamily: v.ClientFamily, DeviceID: v.DeviceID,
		LibraryID: optionalIntID(v.LibraryID), SeriesID: v.SeriesID, IsSet: v.IsSet, Value: JSONValue(v.Value),
		Revision: v.Revision, UpdatedAt: updatedAt,
	}, nil
}

func registerAdminAccountSettingsBatch(reg *Registry) {
	op := adminAccountOperation(http.MethodPut, "/{id}/settings/values/batch", "updateAdminUserSettingValues", false)
	op.RetrySafety = RetrySafetyNaturalIdempotent
	op.Summary = "Store and clear several setting values on an account at once."
	op.Description = "Every entry is validated as setAdminUserSettingValue or deleteAdminUserSettingValue would validate it, then all are written in one transaction: a refused entry is 422 validation_failed located at body.entries[i], and nothing is written. Entries addressing a profile, library or setting that does not exist are refused the same way. Clearing a value that is not stored changes nothing, so the batch can be repeated. A store that cannot write the batch atomically answers 501 capability_unsupported instead of writing part of it. Answers each addressed value after the batch, in entry order, as listSettingValues reports a value. Only the server Owner may change the Owner's or another admin account's settings (403 permission_denied otherwise)."
	op.Errors = append(op.Errors, http.StatusNotImplemented)
	Register(reg, op, func(ctx context.Context, in *AdminSettingBatchInput) (*SettingValueCollectionOutput, error) {
		svc, p := reg.adminAccountSettingsBatch()
		if p != nil {
			return nil, p
		}
		userID, p := reg.adminAccountSettingTarget(ctx, in.ID, true)
		if p != nil {
			return nil, p
		}
		entries := make([]handlers.AdminSettingBatchEntry, 0, len(in.Body.Entries))
		for _, e := range in.Body.Entries {
			entries = append(entries, handlers.AdminSettingBatchEntry{
				Identity: handlers.SettingIdentityRequest{
					Key: e.Key, Scope: e.Scope, ProfileID: string(e.ProfileID), ClientFamily: e.ClientFamily,
					DeviceID: e.DeviceID, LibraryID: string(e.LibraryID), SeriesID: e.SeriesID,
				},
				Value:  json.RawMessage(e.Value),
				Delete: e.Delete,
			})
		}
		views, err := svc.BatchAdminAccountSettings(ctx, userID, entries)
		if err != nil {
			return nil, adminSettingBatchProblem(err)
		}
		items := make([]ExplicitSettingValue, 0, len(views))
		for _, v := range views {
			item, p := explicitSettingValueOf(v)
			if p != nil {
				return nil, p
			}
			items = append(items, item)
		}
		return &SettingValueCollectionOutput{Body: SettingValueCollection{
			Collection: NewCollection(items), Revision: reg.deps.AdminAccountSettings.ContractRevision(),
		}}, nil
	})
}
