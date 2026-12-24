package apiv2

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
)

// AdminNavigationShortcutInput is the updateAdminUserProfileNavigationShortcut
// request.
type AdminNavigationShortcutInput struct {
	ID        ID     `path:"id" doc:"The account" example:"7"`
	ProfileID string `path:"profile_id" minLength:"1" maxLength:"128" doc:"A profile of the account" example:"p-owner"`
	Body      NavigationShortcutMutation
}

func registerAdminProfileNavigationShortcut(reg *Registry) {
	shortcut := adminAccountOperation(http.MethodPut, adminProfilePath+"/settings/values/nav.shortcuts/item", "updateAdminUserProfileNavigationShortcut", false)
	shortcut.RetrySafety = RetrySafetyNaturalIdempotent
	shortcut.Summary = "Add or remove one navigation shortcut of a profile."
	shortcut.Description = "Takes the updateNavigationShortcut body and applies it to the profile's nav.shortcuts document with the same compare-and-set loop, answering the stored document. 404 not_found when the profile does not belong to the account. 409 conflict, safe to retry, when concurrent shortcut updates exhaust the loop. Only the server Owner may change the Owner's or another admin account's profiles (403 permission_denied otherwise)."
	shortcut.Errors = append(shortcut.Errors, http.StatusConflict)
	shortcut.Responses = map[string]*huma.Response{
		strconv.Itoa(http.StatusConflict): {Description: navigationShortcutConflictDescription},
	}
	Register(reg, shortcut, func(ctx context.Context, in *AdminNavigationShortcutInput) (*SettingValueOutput, error) {
		if reg.deps.SettingValues == nil {
			return nil, unavailable("setting values")
		}
		target, p := reg.adminProfileTarget(ctx, in.ID, in.ProfileID, adminTargetOptions{Write: true})
		if p != nil {
			return nil, p
		}
		view, err := reg.deps.SettingValues.SetNavigationShortcut(ctx, target.UserID, target.ProfileID, json.RawMessage(in.Body.Item), in.Body.Present)
		if err != nil {
			return nil, settingValueProblem(err, nil)
		}
		body, p := settingValueOf(view)
		if p != nil {
			return nil, p
		}
		return &SettingValueOutput{Body: body}, nil
	})
}
