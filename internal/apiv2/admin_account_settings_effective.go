package apiv2

import (
	"context"
	"net/http"
	"strings"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/api/handlers"
)

// The administrator's effective-settings read: what each setting resolves to
// for an account or one of its profiles, under that target's own access
// policy. It mirrors listEffectiveSettings, but the target is named in the
// path and query instead of coming from the request's claims and headers.

// adminAccountSettingsEffective is the slice of *handlers.SettingValuesHandler
// the effective read uses, asserted on reg.deps.AdminAccountSettings.
type adminAccountSettingsEffective interface {
	ResolveAdminEffectiveSettings(context.Context, int, handlers.EffectiveSettingsQuery, *access.Scope) ([]handlers.EffectiveSettingValueView, error)
}

func (reg *Registry) adminAccountSettingsEffective() (adminAccountSettingsEffective, *Problem) {
	svc, ok := reg.deps.AdminAccountSettings.(adminAccountSettingsEffective)
	if !ok {
		return nil, unavailable("administrator settings")
	}
	return svc, nil
}

// AdminEffectiveSettingsInput is the listAdminUserEffectiveSettings request.
type AdminEffectiveSettingsInput struct {
	ID           ID       `path:"id" doc:"The account" example:"7"`
	Keys         []string `query:"keys,explode" maxItems:"200" doc:"The setting keys to resolve, one keys parameter per key; absent resolves every server-stored setting" example:"[\"ui.theme\"]"`
	LibraryIDs   []ID     `query:"library_ids,explode" maxItems:"200" doc:"Libraries whose profile_library values take part, one library_ids parameter per id" example:"[\"3\"]"`
	SeriesIDs    []string `query:"series_ids,explode" maxItems:"200" doc:"Series whose profile_series values take part, one series_ids parameter per id" example:"[\"tv:12345\"]"`
	ProfileID    ID       `query:"profile_id" doc:"The account's profile to resolve for, under that profile's own access policy; absent resolves the account scope and the defaults only, under the account's own access policy" example:"p-owner"`
	DeviceID     string   `query:"device_id" maxLength:"128" doc:"A registered device of the profile whose profile_device values take part; absent leaves that layer out. Needs profile_id" example:"tv-1"`
	ClientFamily string   `query:"client_family" enum:"tv,mobile,tablet,desktop,web" doc:"The client family whose profile_client values take part; absent leaves that layer out" example:"tv"`
}

func registerAdminAccountSettingsEffective(reg *Registry) {
	list := adminAccountOperation(http.MethodGet, "/{id}/settings/values/effective", "listAdminUserEffectiveSettings", false)
	list.Summary = "Resolve an account's effective settings."
	list.Description = "The value each setting resolves to for the account, or for one of its profiles, through the contract's resolution order (default, account, profile, profile_client, profile_device, profile_library, profile_series), with the profile's own access policy applied (constrained, constrained_by, permitted_values): the body listEffectiveSettings answers that profile. A layer takes part only when its identity is named: profile_id for the profile layers, device_id, client_family, library_ids and series_ids for theirs. Unlike listEffectiveSettings, an absent device is not refused; profile_device values then take no part. 404 not_found when the account does not exist, the profile is not on it, or the device is not registered to the profile."
	Register(reg, list, func(ctx context.Context, in *AdminEffectiveSettingsInput) (*EffectiveSettingCollectionOutput, error) {
		svc, p := reg.adminAccountSettingsEffective()
		if p != nil {
			return nil, p
		}
		userID, q, scope, p := reg.adminEffectiveQuery(ctx, in)
		if p != nil {
			return nil, p
		}
		views, err := svc.ResolveAdminEffectiveSettings(ctx, userID, q, scope)
		if err != nil {
			return nil, settingValueProblem(err, map[string]string{
				fieldLibraryID: locationQueryLibraryIDs, fieldSeriesID: locationQuerySeriesIDs,
			})
		}
		items, p := effectiveSettingValuesOf(views)
		if p != nil {
			return nil, p
		}
		return &EffectiveSettingCollectionOutput{Body: EffectiveSettingCollection{
			Collection: NewCollection(items), Revision: reg.deps.SettingValues.ContractRevision(),
		}}, nil
	})
}

// adminEffectiveQuery resolves whose settings the request targets: the
// account with its own scope, or one of its profiles with that profile's
// scope.
func (reg *Registry) adminEffectiveQuery(ctx context.Context, in *AdminEffectiveSettingsInput) (int, handlers.EffectiveSettingsQuery, *access.Scope, *Problem) {
	libraries := make([]int, 0, len(in.LibraryIDs))
	for _, id := range in.LibraryIDs {
		n, err := intOfID(id)
		if err != nil || n <= 0 {
			return 0, handlers.EffectiveSettingsQuery{}, nil, validationProblem(locationQueryLibraryIDs, codeInvalid, "library_ids must be positive library identifiers.")
		}
		libraries = append(libraries, n)
	}
	q := handlers.EffectiveSettingsQuery{
		Keys: in.Keys, DeviceID: strings.TrimSpace(in.DeviceID), ClientFamily: in.ClientFamily,
		LibraryIDs: libraries, SeriesIDs: in.SeriesIDs, Admin: true,
	}
	if in.ProfileID == "" {
		view, p := reg.adminTargetAccount(ctx, in.ID, false)
		if p != nil {
			return 0, q, nil, p
		}
		if q.DeviceID != "" {
			return 0, q, nil, validationProblem("query.device_id", codeInvalid, "A device belongs to a profile; name the profile with profile_id.")
		}
		resolved, p := reg.adminResolveAccountScope(ctx, view.User.ID)
		if p != nil {
			return 0, q, nil, p
		}
		return view.User.ID, q, &resolved, nil
	}
	target, p := reg.adminProfileTarget(ctx, in.ID, string(in.ProfileID), adminTargetOptions{})
	if p != nil {
		return 0, q, nil, p
	}
	q.ActiveProfileID = target.ProfileID
	return target.UserID, q, &target.Scope, nil
}
