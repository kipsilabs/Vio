package recommendations

import (
	"context"
	"fmt"
	"testing"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// fakeSignalRepo answers the signal reads the kept tests reach; any other call
// panics on the nil embedded interface.
type fakeSignalRepo struct{ signalRepo }

func (r *fakeSignalRepo) GetWatchedItemIDSet(context.Context, int, string) (map[string]struct{}, error) {
	return nil, nil
}

func (r *fakeSignalRepo) GetFavoriteItemIDs(context.Context, int, string) ([]string, error) {
	return nil, nil
}

func (r *fakeSignalRepo) GetNotInterestedMarks(context.Context, int, string) ([]NotInterestedMark, error) {
	return nil, nil
}

func (r *fakeSignalRepo) ResolveCanonicalItemIDs(_ context.Context, contentIDs []string) (map[string]string, error) {
	resolved := make(map[string]string, len(contentIDs))
	for _, id := range contentIDs {
		resolved[id] = id
	}
	return resolved, nil
}

func (r *fakeSignalRepo) ResolveCanonicalItemIDSet(ctx context.Context, contentIDs []string) (map[string]struct{}, error) {
	resolved, err := r.ResolveCanonicalItemIDs(ctx, contentIDs)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(resolved))
	for _, id := range resolved {
		set[id] = struct{}{}
	}
	return set, nil
}

type fakeSignalProvider struct {
	store userstore.UserStore
}

func (p fakeSignalProvider) ForUser(context.Context, int) (userstore.UserStore, error) {
	return p.store, nil
}

func (p fakeSignalProvider) Close() error {
	return nil
}

type fakeSignalStore struct {
	userstore.UserStore

	profile *userstore.Profile
}

func (s *fakeSignalStore) GetProfile(context.Context, string) (*userstore.Profile, error) {
	return s.profile, nil
}

// profileSignalRepo answers each read with what only that profile has.
type profileSignalRepo struct{ fakeSignalRepo }

func (*profileSignalRepo) GetWatchedItemIDSet(_ context.Context, userID int, profileID string) (map[string]struct{}, error) {
	return map[string]struct{}{fmt.Sprintf("watched-%d-%s", userID, profileID): {}}, nil
}

func (*profileSignalRepo) GetNotInterestedMarks(_ context.Context, userID int, profileID string) ([]NotInterestedMark, error) {
	return []NotInterestedMark{{MediaItemID: fmt.Sprintf("marked-%d-%s", userID, profileID)}}, nil
}

// What one profile watched or marked never filters another's rows, on the same
// account or a different one, when one request reads for both.
func TestSignalMemoKeepsProfilesApart(t *testing.T) {
	ctx := WithSignalMemo(t.Context())
	reader := NewSignalReader(&profileSignalRepo{}, nil)
	for range 2 { // The second round is answered from the memo.
		for _, viewer := range []struct {
			userID    int
			profileID string
		}{{1, "a"}, {1, "b"}, {2, "a"}} {
			own := fmt.Sprintf("%d-%s", viewer.userID, viewer.profileID)
			watched, err := reader.WatchedItemIDSet(ctx, viewer.userID, viewer.profileID)
			if _, ok := watched["watched-"+own]; err != nil || !ok || len(watched) != 1 {
				t.Errorf("profile %s: watched = %v, %v, want its own", own, watched, err)
			}
			marks, err := reader.NotInterestedMarks(ctx, viewer.userID, viewer.profileID)
			if err != nil || len(marks) != 1 || marks[0].MediaItemID != "marked-"+own {
				t.Errorf("profile %s: marks = %v, %v, want its own", own, marks, err)
			}
		}
	}
}

// On the Postgres user store the recent completions Because You Watched
// anchors on are one repo query and the store's completed progress is never
// paged: library sections read fifty deep on every load. A store outside
// Postgres is walked.
func TestRecentCompletedReadsTheRepoUnlessTheStoreIsOutsidePostgres(t *testing.T) {
	for _, outside := range []bool{false, true} {
		store := &fakeSignalStore{progress: []userstore.WatchProgress{{ProfileID: "p1", MediaItemID: "in-store", Completed: true, UpdatedAt: "2026-10-01T12:00:00Z"}}}
		repo := &fakeSignalRepo{fallbackRecentCompleted: []string{"in-postgres"}}
		ids, err := NewSignalReader(repo, fakeSignalProvider{store: store}).WithUserStoreOutsidePostgres(outside).RecentCompletedItemIDs(t.Context(), 7, "p1", anchorCandidateLimit)
		if err != nil {
			t.Fatal(err)
		}
		want, wantWalks := []string{"in-postgres"}, 0
		if outside {
			want, wantWalks = []string{"in-store"}, 1
		}
		if !slices.Equal(ids, want) || store.progressPages["completed"] != wantWalks {
			t.Fatalf("outside postgres %v: recent completed = %v, progress pages walked = %d; want %v and %d",
				outside, ids, store.progressPages["completed"], want, wantWalks)
		}
	}
}

// fakeRatedItems lists a profile's ratings from memory.
type fakeRatedItems []string

func (f fakeRatedItems) ListAll(context.Context, int, string) ([]catalog.UserRating, error) {
	out := make([]catalog.UserRating, len(f))
	for i, id := range f {
		out[i] = catalog.UserRating{MediaItemID: id, Score: 8}
	}
	return out, nil
}

// profileSignalRepo answers each read with what only that profile has.
type profileSignalRepo struct{ fakeSignalRepo }

func (*profileSignalRepo) GetWatchedItemIDSet(_ context.Context, userID int, profileID string) (map[string]struct{}, error) {
	return map[string]struct{}{fmt.Sprintf("watched-%d-%s", userID, profileID): {}}, nil
}

func (*profileSignalRepo) GetNotInterestedMarks(_ context.Context, userID int, profileID string) ([]NotInterestedMark, error) {
	return []NotInterestedMark{{MediaItemID: fmt.Sprintf("marked-%d-%s", userID, profileID)}}, nil
}

// What one profile watched or marked never filters another's rows, on the same
// account or a different one, when one request reads for both.
func TestSignalMemoKeepsProfilesApart(t *testing.T) {
	ctx := WithSignalMemo(t.Context())
	reader := NewSignalReader(&profileSignalRepo{}, nil)
	for range 2 { // The second round is answered from the memo.
		for _, viewer := range []struct {
			userID    int
			profileID string
		}{{1, "a"}, {1, "b"}, {2, "a"}} {
			own := fmt.Sprintf("%d-%s", viewer.userID, viewer.profileID)
			watched, err := reader.WatchedItemIDSet(ctx, viewer.userID, viewer.profileID)
			if _, ok := watched["watched-"+own]; err != nil || !ok || len(watched) != 1 {
				t.Errorf("profile %s: watched = %v, %v, want its own", own, watched, err)
			}
			marks, err := reader.NotInterestedMarks(ctx, viewer.userID, viewer.profileID)
			if err != nil || len(marks) != 1 || marks[0].MediaItemID != "marked-"+own {
				t.Errorf("profile %s: marks = %v, %v, want its own", own, marks, err)
			}
		}
	}
}
