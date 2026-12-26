package apiv2

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/watchtogether"
)

type fakeRoomStart struct {
}

func (f *fakeRoomStart) StartWatchTogetherPlayback(_ context.Context, room string, user int, profile string) (watchtogether.Snapshot, string, error) {
	panic("unused")
}

func TestWatchTogetherStart(t *testing.T) {
	f := new(fakeRoomStart)
	deps := pilotDeps(nil, nil)
	deps.WatchTogetherStart = f
	h := NewHandler(deps)
	path := Prefix + "/watch-together/rooms/room/playback/start"
	requireProblem(t, do(t, h, http.MethodPost, path, "", nil), TypeAuthenticationRequired)
	if f.calls != 0 {
		t.Fatal("unauthenticated dispatch")
	}
	rec := do(t, h, http.MethodPost, path, "", profileOwner())
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"phase":"playing"`) || !strings.Contains(body, `"playback_state":"waiting"`) || !strings.Contains(body, `"selection_revision":1`) || f.user != 1 || f.profile != "p-owner" || f.room != "room" {
		t.Fatalf("%d %s %+v", rec.Code, body, f)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{watchtogether.ErrRoomForbidden, 403}, {watchtogether.ErrRoomNotFound, 404}, {watchtogether.ErrRoomClosed, 409}, {watchtogether.ErrNoStagedSelection, 409}} {
		f.err = tc.err
		rec = do(t, h, http.MethodPost, path, "", profileOwner())
		if rec.Code != tc.status {
			t.Fatalf("%v: %d %s", tc.err, rec.Code, rec.Body.String())
		}
	}
	deps.WatchTogetherStart = nil
	requireProblem(t, do(t, NewHandler(deps), http.MethodPost, path, "", profileOwner()), TypeDependencyUnavailable)
}
