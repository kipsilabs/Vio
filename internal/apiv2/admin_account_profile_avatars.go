package apiv2

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Silo-Server/silo-server/internal/api/handlers"
)

// The administrator's avatar writes for one profile of an account: the same
// upload form and delete rules as uploadProfileAvatar and deleteProfileAvatar,
// addressed by account. The acting-admin check and, on a write, the Owner
// rules replace the household-manager check; the request identity is never
// swapped.

// AdminProfileAvatarUploadInput is the uploadAdminUserProfileAvatar request.
type AdminProfileAvatarUploadInput struct {
	ID        ID     `path:"id" doc:"The account" example:"7"`
	ProfileID string `path:"profile_id" minLength:"1" maxLength:"128" doc:"A profile of the account" example:"p-owner"`
	RawBody   huma.MultipartFormFiles[AdminProfileAvatarForm]
}

// AdminProfileAvatarForm is the uploadAdminUserProfileAvatar multipart form,
// the uploadProfileAvatar form under its own name: the contract names each
// operation's form schema once.
type AdminProfileAvatarForm ProfileAvatarForm

func registerAdminProfileAvatars(reg *Registry) {
	upload := adminAccountOperation(http.MethodPut, adminProfilePath+"/avatar", "uploadAdminUserProfileAvatar", false)
	upload.Summary = "Replace one profile's avatar with an uploaded image."
	upload.Description = "Takes the uploadProfileAvatar multipart form (part `avatar`: JPEG, PNG or WebP, at most 10 MiB; the whole request, framing included, at most 11 MiB) and answers the profile, as uploadProfileAvatar does for the signed-in account. An unsupported or unreadable image is 422 validation_failed at body.avatar, a larger file 413, and a server with no avatar store 503. 404 not_found when the profile does not belong to the account. Only the server Owner may change the Owner's or another admin account's profiles (403 permission_denied otherwise)."
	upload.MaxBodyBytes = maxAvatarFormBytes
	Register(reg, upload, func(ctx context.Context, in *AdminProfileAvatarUploadInput) (*ProfileOutput, error) {
		id, p := reg.adminProfileWriteTarget(ctx, in.ID)
		if p != nil {
			return nil, p
		}
		return reg.putProfileAvatar(ctx, id, in.ProfileID, (*ProfileAvatarForm)(in.RawBody.Data()))
	})

	clearAvatar := adminAccountOperation(http.MethodDelete, adminProfilePath+"/avatar", "deleteAdminUserProfileAvatar", false)
	clearAvatar.Summary = "Remove one profile's uploaded avatar."
	clearAvatar.Description = "Removes the profile's uploaded avatar, as deleteProfileAvatar does for the signed-in account; a preset avatar is left as is, and a profile with no upload is unchanged. Not retried automatically: a delayed retry would remove an avatar uploaded after the first success. 404 not_found when the profile does not belong to the account. Only the server Owner may change the Owner's or another admin account's profiles (403 permission_denied otherwise)."
	clearAvatar.DefaultStatus = http.StatusNoContent
	Register(reg, clearAvatar, func(ctx context.Context, in *AdminProfileInput) (*struct{}, error) {
		id, p := reg.adminProfileWriteTarget(ctx, in.ID)
		if p != nil {
			return nil, p
		}
		if _, err := reg.deps.Profiles.DeleteAvatar(ctx, handlers.ProfileAvatarDeleteCommand{
			UserID:       id,
			ProfileID:    in.ProfileID,
			AccountAdmin: true,
		}); err != nil {
			return nil, profileProblem(err)
		}
		return nil, nil
	})
}

// adminProfileWriteTarget resolves the addressed account for a profile
// service write that has no administrator path of its own (the avatar
// writes): 404 when the account does not exist, 403 when the Owner rules
// refuse. The service finds the profile only in that account's store.
func (reg *Registry) adminProfileWriteTarget(ctx context.Context, rawID ID) (int, *Problem) {
	if reg.deps.Profiles == nil {
		return 0, unavailable("profile")
	}
	view, p := reg.adminTargetAccount(ctx, rawID, true)
	if p != nil {
		return 0, p
	}
	return view.User.ID, nil
}
