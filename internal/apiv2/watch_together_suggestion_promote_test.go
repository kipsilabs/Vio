package apiv2

import (
	"context"
	"net/http"
	"testing"

	"github.com/Silo-Server/silo-server/internal/watchtogether"
)

type fakePromotion struct {
}

func (f *fakePromotion) CheckSuggestionRoomProof(room string, user int, profile, proof string) error {
	panic("unused")
}
func (f *fakePromotion) PromoteRoomSuggestion(_ context.Context, room, id string, user int, profile string) (watchtogether.Snapshot, string, error) {
	panic("unused")
}
func TestSuggestionPromotionV2(t *testing.T) {
	f := new(fakePromotion)
	deps := pilotDeps(nil, nil)
	deps.WatchTogetherSuggestionPromote = f
	h := NewHandler(deps)
	path := Prefix + "/watch-together/rooms/room/suggestions/promote"
	body := `{"suggestion_id":"winner"}`
	requireProblem(t, do(t, h, http.MethodPost, path, body, nil), TypeAuthenticationRequired)
	requireProblem(t, do(t, h, http.MethodPost, path, body, profileOwner()), TypePermissionDenied)
	headers := profileOwner()
	headers["X-Room-Token"] = "proof"
	requireProblem(t, do(t, h, http.MethodPost, path, `{}`, headers), TypeValidationFailed)
	if f.calls != 0 {
		t.Fatal("invalid dispatch")
	}
	r := do(t, h, http.MethodPost, path, body, headers)
	if r.Code != 200 || f.room != "room" || f.id != "winner" || f.user != 1 || f.profile != "p-owner" {
		t.Fatalf("%d %s %+v", r.Code, r.Body.String(), f)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{watchtogether.ErrRoomForbidden, 403}, {watchtogether.ErrSuggestionNotFound, 404}, {watchtogether.ErrRoomClosed, 409}, {watchtogether.ErrVoteRoomSelection, 409}, {watchtogether.ErrInvalidSelection, 422}, {watchtogether.ErrSuggestionPromotionUnavailable, 503}} {
		f.err = tc.err
		r = do(t, h, http.MethodPost, path, body, headers)
		if r.Code != tc.status {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
	}
	deps.WatchTogetherSuggestionPromote = nil
	requireProblem(t, do(t, NewHandler(deps), http.MethodPost, path, body, headers), TypeDependencyUnavailable)
}
