package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary"
)

// fakeRefreshDetail is the watch-detail seam: it answers a fixed detail or a
// fixed error, and can answer a different detail after the refresh so a test
// can prove the response is the post-refresh list.
type fakeRefreshDetail struct {
	mu     sync.Mutex
	detail *catalog.WatchDetail
	post   *catalog.WatchDetail
	err    error
	calls  int
}

func (f *fakeRefreshDetail) WatchDetail(_ context.Context, _ int, _ string, _ string, _ catalog.AccessFilter) (*catalog.WatchDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if f.calls > 1 && f.post != nil {
		return f.post, nil
	}
	return f.detail, nil
}

func refreshTestSource(id int, contentID, path string) *models.MediaFile {
	return &models.MediaFile{
		ID: id, ContentID: contentID, FilePath: path,
		Container: "virtual", MediaFolderID: 3, VirtualOwnerInstallationID: 5,
	}
}

func refreshTestDetail() *catalog.WatchDetail {
	return &catalog.WatchDetail{Versions: []catalog.FileVersion{{
		FileID: 7, Resolution: "1080p", CodecVideo: "h264", CodecAudio: "aac", Container: "mkv",
		AddedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}}}
}

func TestVirtualCandidatesDiscoveryUsesCacheAndPreservesFailures(t *testing.T) {
	for _, kind := range []string{"movie", "episode", "series"} {
		for _, unavailable := range []bool{false, true} {
			listed, persisted := 0, 0
			detail := refreshTestDetail()
			detail.Type = kind
			service := &VirtualCandidatesRefreshService{
				Detail: &fakeRefreshDetail{detail: detail},
				ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
					listed++
					if unavailable {
						return nil, errors.New("provider unavailable")
					}
					return []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}, nil
				}),
				ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
					t.Fatal("discovery forced a provider refresh")
					return nil, nil
				}),
				ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
					return []*models.MediaFile{refreshTestSource(7, "movie:x", "virtual://movie/x")}, nil
				},
				Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
					persisted++
					return nil
				},
			}
			_, err := service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryDetail)
			if kind == "series" {
				if err == nil || listed != 0 || persisted != 0 {
					t.Fatalf("whole series discovery: err=%v listed=%d persisted=%d", err, listed, persisted)
				}
			} else if unavailable {
				if err == nil || listed != 1 || persisted != 0 {
					t.Fatalf("failed discovery: err=%v listed=%d persisted=%d", err, listed, persisted)
				}
			} else if err != nil || listed != 1 || persisted != 1 {
				t.Fatalf("discovery: err=%v listed=%d persisted=%d", err, listed, persisted)
			}
		}
	}
}

// TestVirtualCandidatesDiscoveryEmptyListingIsEmptySuccess proves a provider
// answer with zero candidates is a valid empty discovery, not a dependency
// failure: it succeeds with an empty result and leaves stored rows untouched.
func TestVirtualCandidatesDiscoveryEmptyListingIsEmptySuccess(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	persisted := 0
	detail := refreshTestDetail()
	detail.Type = "movie"
	detailReader := &fakeRefreshDetail{detail: detail}
	service := &VirtualCandidatesRefreshService{
		Detail: detailReader,
		ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return []VirtualPlaybackStream{}, nil
		}),
		ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			t.Fatal("discovery forced a provider refresh")
			return nil, nil
		}),
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			persisted++
			return nil
		},
	}
	service.ScheduleDefaultFileProbe = func(string, *models.MediaFile, []VirtualPlaybackStream, catalog.AccessFilter) {
		t.Fatal("an empty listing must not schedule a pre-play probe chain")
	}
	versions, err := service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryDetail)
	if err != nil {
		t.Fatalf("empty listing must not be a discovery failure: %v", err)
	}
	if len(versions) != 0 {
		t.Fatalf("versions = %+v, want the provider's empty result", versions)
	}
	if persisted != 0 {
		t.Fatalf("persist calls = %d, want 0 on an empty listing", persisted)
	}
	if detailReader.calls != 1 {
		t.Fatalf("detail reads = %d, want only the pre-discovery read", detailReader.calls)
	}
}

// TestVirtualCandidatesDiscoveryWarmsTheResolvedDefaultOnlyForDetailReads
// pins the default warm-up boundary: a detail read without an explicit
// selection warms the top-sorted version it resolved, while a selection read
// (owned by the watch-detail select path), a listing-only read, and a refresh
// job schedule nothing.
func TestVirtualCandidatesDiscoveryWarmsTheResolvedDefaultOnlyForDetailReads(t *testing.T) {
	type warmCall struct {
		contentID string
		fileID    int
		filter    catalog.AccessFilter
	}
	cases := []struct {
		name       string
		selectedID int
		run        func(*VirtualCandidatesRefreshService, catalog.AccessFilter) error
		wantWarm   bool
	}{
		{
			name: "detail default",
			run: func(s *VirtualCandidatesRefreshService, filter catalog.AccessFilter) error {
				_, err := s.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", filter, VirtualDiscoveryDetail)
				return err
			},
			wantWarm: true,
		},
		{
			name:       "detail explicit selection is owned by the select path",
			selectedID: 8,
			run: func(s *VirtualCandidatesRefreshService, filter catalog.AccessFilter) error {
				_, err := s.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", filter, VirtualDiscoveryDetail)
				return err
			},
		},
		{
			name: "listing only",
			run: func(s *VirtualCandidatesRefreshService, filter catalog.AccessFilter) error {
				_, err := s.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", filter, VirtualDiscoveryListingOnly)
				return err
			},
		},
		{
			name: "refresh job",
			run: func(s *VirtualCandidatesRefreshService, filter catalog.AccessFilter) error {
				_, err := s.RefreshVirtualCandidates(context.Background(), 1, "profile", "movie:x", filter)
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := refreshTestSource(7, "movie:x", "virtual://movie/x")
			detail := refreshTestDetail()
			detail.Type = "movie"
			detail.Versions[0].FilePath = "virtual://movie/x?result=default"
			var warmCalls []warmCall
			service := &VirtualCandidatesRefreshService{
				Detail: &fakeRefreshDetail{detail: detail, post: detail},
				ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
					return []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}, nil
				}),
				ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
					return []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}, nil
				}),
				ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
					return []*models.MediaFile{source}, nil
				},
				Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
					return nil
				},
				ScheduleDefaultFileWarm: func(contentID string, fileID int, filter catalog.AccessFilter) {
					warmCalls = append(warmCalls, warmCall{contentID: contentID, fileID: fileID, filter: filter})
				},
			}
			if err := tc.run(service, catalog.AccessFilter{SelectedFileID: tc.selectedID}); err != nil {
				t.Fatalf("discovery: %v", err)
			}
			if !tc.wantWarm {
				if len(warmCalls) != 0 {
					t.Fatalf("warm calls = %+v, want none", warmCalls)
				}
				return
			}
			if len(warmCalls) != 1 {
				t.Fatalf("warm calls = %+v, want exactly one", warmCalls)
			}
			got := warmCalls[0]
			if got.contentID != "movie:x" || got.fileID != detail.Versions[0].FileID {
				t.Fatalf("warm call = %+v, want content movie:x and the resolved default file %d", got, detail.Versions[0].FileID)
			}
			if got.filter.SelectedFileID != 0 {
				t.Fatalf("warm filter selected_file_id = %d, want the detail read's empty selection", got.filter.SelectedFileID)
			}
		})
	}
}

// TestVirtualCandidatesDiscoveryDoesNotWarmWithoutAResolvedDefault pins that a
// detail read whose final version list is empty has no default row to warm.
func TestVirtualCandidatesDiscoveryDoesNotWarmWithoutAResolvedDefault(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	detail := refreshTestDetail()
	detail.Type = "movie"
	detailReader := &fakeRefreshDetail{detail: detail}
	detailReader.post = &catalog.WatchDetail{Type: "movie"}
	service := &VirtualCandidatesRefreshService{
		Detail: detailReader,
		ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}, nil
		}),
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			return nil
		},
		ScheduleDefaultFileWarm: func(string, int, catalog.AccessFilter) {
			t.Fatal("a detail with no resolved default must not schedule a warm-up")
		},
	}
	if _, err := service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryDetail); err != nil {
		t.Fatalf("discovery: %v", err)
	}
}

// TestVirtualCandidatesDiscoverySchedulesProbeAfterPersist pins the ordering
// the pre-play probe chain depends on: a non-empty discovery persists the
// listing first and schedules the chain from inside the shared work afterwards.
func TestVirtualCandidatesDiscoverySchedulesProbeAfterPersist(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	streams := []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}
	detail := refreshTestDetail()
	detail.Type = "movie"
	var order []string
	service := &VirtualCandidatesRefreshService{
		Detail: &fakeRefreshDetail{detail: detail},
		ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return streams, nil
		}),
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Persist: func(_ context.Context, got *models.MediaFile, _ []VirtualPlaybackStream) error {
			if got == nil || got.ID != source.ID {
				t.Fatalf("persist source = %+v, want %+v", got, source)
			}
			order = append(order, "persist")
			return nil
		},
	}
	service.ScheduleDefaultFileProbe = func(contentID string, got *models.MediaFile, gotStreams []VirtualPlaybackStream, gotFilter catalog.AccessFilter) {
		order = append(order, "schedule")
		if contentID != "movie:x" {
			t.Fatalf("probe chain content = %q, want movie:x", contentID)
		}
		if got == nil || got.ID != source.ID {
			t.Fatalf("probe chain source = %+v, want %+v", got, source)
		}
		if len(gotStreams) != len(streams) || gotStreams[0].URI != streams[0].URI {
			t.Fatalf("probe chain streams = %+v, want the persisted listing", gotStreams)
		}
		if !slices.Equal(gotFilter.AllowedLibraryIDs, []int{42}) || gotFilter.MaxContentRating != "PG-13" {
			t.Fatalf("probe chain filter = %+v, want the discovery request's filter", gotFilter)
		}
	}
	filter := catalog.AccessFilter{AllowedLibraryIDs: []int{42}, MaturityLimits: access.MaturityLimits{MaxContentRating: "PG-13"}}
	if _, err := service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", filter, VirtualDiscoveryDetail); err != nil {
		t.Fatalf("discovery: %v", err)
	}
	if len(order) != 2 || order[0] != "persist" || order[1] != "schedule" {
		t.Fatalf("discovery order = %v, want [persist schedule]", order)
	}
}

// TestVirtualCandidatesDiscoveryProviderFailureStaysRetryable proves genuine
// provider failure still maps to the retryable 503, unlike an empty listing.
func TestVirtualCandidatesDiscoveryProviderFailureStaysRetryable(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	persisted := 0
	detail := refreshTestDetail()
	detail.Type = "movie"
	service := &VirtualCandidatesRefreshService{
		Detail: &fakeRefreshDetail{detail: detail},
		ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return nil, errors.New("provider offline")
		}),
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			persisted++
			return nil
		},
	}
	_, err := service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryDetail)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "unavailable" {
		t.Fatalf("err = %v, want a retryable 503 APIError", err)
	}
	if !strings.Contains(apiErr.Message, "could not be reached") {
		t.Fatalf("message = %q, want the provider-reachability answer", apiErr.Message)
	}
	if persisted != 0 {
		t.Fatalf("persist calls = %d, want 0 on provider failure", persisted)
	}
}

// TestVirtualCandidatesRefreshServiceRefreshesAndReturnsList covers the happy
// path: the item's virtual source group is force-listed, persisted through the
// candidate sink with the provider-neutral source row, and the post-refresh
// watch-detail versions are returned.
func TestVirtualCandidatesRefreshServiceRefreshesAndReturnsList(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	candidate := refreshTestSource(8, "movie:x", "virtual://movie/x?result=old")

	var listPaths []string
	var persistedSource *models.MediaFile
	var persistedStreams []VirtualPlaybackStream
	detail := &fakeRefreshDetail{detail: refreshTestDetail()}
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(_ context.Context, path string, _ int, _ string, _ int) ([]VirtualPlaybackStream, error) {
			listPaths = append(listPaths, path)
			return []VirtualPlaybackStream{{
				ID: "new", URI: path + "?result=new", Resolution: "2160p",
			}}, nil
		}),
		Persist: func(_ context.Context, s *models.MediaFile, streams []VirtualPlaybackStream) error {
			persistedSource = s
			persistedStreams = streams
			return nil
		},
		ContentFiles: func(_ context.Context, contentID string) ([]*models.MediaFile, error) {
			if contentID == "movie:x" {
				return []*models.MediaFile{candidate, source}, nil
			}
			return nil, nil
		},
		Detail: detail,
	}

	_, streams, err := refreshSources(svc, "movie:x", 1, "p-owner")
	if err != nil {
		t.Fatalf("RefreshSources: %v", err)
	}
	if len(listPaths) != 1 || listPaths[0] != "virtual://movie/x" {
		t.Fatalf("listed paths = %v, want the neutral source", listPaths)
	}
	if persistedSource == nil || persistedSource.FilePath != "virtual://movie/x" || persistedSource.VirtualOwnerInstallationID != 5 {
		t.Fatalf("persisted source = %+v", persistedSource)
	}
	if len(persistedStreams) != 1 || persistedStreams[0].URI != "virtual://movie/x?result=new" {
		t.Fatalf("persisted streams = %+v", persistedStreams)
	}
	if len(streams) != 1 || streams[0].URI != "virtual://movie/x?result=new" {
		t.Fatalf("returned streams = %+v, want the freshly listed set", streams)
	}
	// RefreshSources does not read the detail: access was enforced when the job
	// was accepted.
	if detail.calls != 0 {
		t.Fatalf("detail reads = %d, want 0", detail.calls)
	}
}

// refreshSources drives the job's provider step for a test.
func refreshSources(svc *VirtualCandidatesRefreshService, contentID string, userID int, profileID string) ([]*models.MediaFile, []VirtualPlaybackStream, error) {
	return svc.RefreshSources(context.Background(), contentID, userID, profileID)
}

func refreshSourcesCtx(svc *VirtualCandidatesRefreshService, ctx context.Context, contentID string, userID int, profileID string) ([]*models.MediaFile, []VirtualPlaybackStream, error) {
	return svc.RefreshSources(ctx, contentID, userID, profileID)
}

// TestVirtualCandidatesRefreshServiceEpisodeSource proves an episode content id
// resolves its source through the episode lookup and still lists the neutral
// group.
func TestVirtualCandidatesRefreshServiceEpisodeSource(t *testing.T) {
	episode := refreshTestSource(21, "series:y", "virtual://series/y/1/2")
	var listed string
	persisted := 0
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(_ context.Context, path string, _ int, _ string, _ int) ([]VirtualPlaybackStream, error) {
			listed = path
			return []VirtualPlaybackStream{{ID: "a", URI: path + "?result=a"}}, nil
		}),
		Persist: func(_ context.Context, _ *models.MediaFile, _ []VirtualPlaybackStream) error {
			persisted++
			return nil
		},
		EpisodeFiles: func(_ context.Context, episodeID string) ([]*models.MediaFile, error) {
			if episodeID == "episode:y:1:2" {
				return []*models.MediaFile{episode}, nil
			}
			return nil, nil
		},
		Detail: &fakeRefreshDetail{detail: refreshTestDetail()},
	}
	if _, _, err := refreshSources(svc, "episode:y:1:2", 1, "p"); err != nil {
		t.Fatalf("RefreshVirtualCandidates: %v", err)
	}
	if listed != "virtual://series/y/1/2" || persisted != 1 {
		t.Fatalf("listed=%q persisted=%d", listed, persisted)
	}
}

// TestVirtualCandidatesRefreshServiceNonVirtualIsClientError proves an item
// with no virtual rows is a 4xx problem, not a provider failure.
func TestVirtualCandidatesRefreshServiceNonVirtualIsClientError(t *testing.T) {
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			t.Fatal("provider listed for a non-virtual item")
			return nil, nil
		}),
		Persist:      func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error { return nil },
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) { return nil, nil },
		Detail:       &fakeRefreshDetail{detail: refreshTestDetail()},
	}
	_, _, err := refreshSources(svc, "movie:local", 1, "p")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("err = %v, want a 422 APIError", err)
	}
}

// TestVirtualCandidatesRefreshServiceProviderFailureIsRetryable proves a
// provider failure is a retryable 503 and never persists.
func TestVirtualCandidatesRefreshServiceProviderFailureIsRetryable(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	persisted := 0
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return nil, errors.New("provider offline")
		}),
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			persisted++
			return nil
		},
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Detail: &fakeRefreshDetail{detail: refreshTestDetail()},
	}
	_, _, err := refreshSources(svc, "movie:x", 1, "p")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want a 503 APIError", err)
	}
	if persisted != 0 {
		t.Fatalf("persist calls = %d, want 0 on provider failure", persisted)
	}
}

// TestVirtualCandidatesRefreshServiceEmptyListingIsRetryable proves a
// zero-count provider answer is treated as a retryable provider failure and
// never reaches the persistence sink: an empty listing must not overwrite or
// sweep the stored candidate state.
func TestVirtualCandidatesRefreshServiceEmptyListingIsRetryable(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	persisted := 0
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return []VirtualPlaybackStream{}, nil
		}),
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			persisted++
			return nil
		},
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Detail: &fakeRefreshDetail{detail: refreshTestDetail()},
	}
	_, _, err := refreshSources(svc, "movie:x", 1, "p")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want a retryable 503 APIError for an empty listing", err)
	}
	if persisted != 0 {
		t.Fatalf("persist calls = %d, want 0 on an empty listing", persisted)
	}
}

// TestVirtualCandidatesRefreshServiceAllowEmptyListingSucceeds proves the
// async refresh job's allow-empty path treats a zero-count provider answer as
// an empty success without touching stored candidates, so the job continues to
// its indexer search instead of aborting at the provider stage.
func TestVirtualCandidatesRefreshServiceAllowEmptyListingSucceeds(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	persisted := 0
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return []VirtualPlaybackStream{}, nil
		}),
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			persisted++
			return nil
		},
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
	}
	sources, streams, err := svc.RefreshSourcesAllowEmpty(context.Background(), "movie:x", 1, "p")
	if err != nil {
		t.Fatalf("RefreshSourcesAllowEmpty: %v", err)
	}
	if len(sources) != 1 || len(streams) != 0 {
		t.Fatalf("sources = %d, streams = %d, want 1 source and an empty listing", len(sources), len(streams))
	}
	if persisted != 0 {
		t.Fatalf("persist calls = %d, want 0 on an empty listing", persisted)
	}
}

// TestVirtualCandidatesRefreshServiceCoalescesConcurrentCalls proves two
// concurrent refreshes of one title share a single provider re-list instead of
// storming the provider.
func TestVirtualCandidatesRefreshServiceCoalescesConcurrentCalls(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	var listCalls int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(_ context.Context, path string, _ int, _ string, _ int) ([]VirtualPlaybackStream, error) {
			if atomic.AddInt32(&listCalls, 1) == 1 {
				enteredOnce.Do(func() { close(entered) })
				<-release
			}
			return []VirtualPlaybackStream{{ID: "a", URI: path + "?result=a"}}, nil
		}),
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error { return nil },
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Detail: &fakeRefreshDetail{detail: refreshTestDetail()},
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = refreshSources(svc, "movie:x", 1, "p")
		}(i)
	}
	// Wait until the first caller is inside the provider list, then give the
	// second caller a moment to join the in-flight refresh before releasing.
	<-entered
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("refresh %d: %v", i, err)
		}
	}
	if got := atomic.LoadInt32(&listCalls); got != 1 {
		t.Fatalf("provider list calls = %d, want 1 (coalesced)", got)
	}
}

// TestVirtualCandidatesRefreshServiceWaiterCancelDoesNotAbortSharedWork proves
// a waiter that disconnects does not cancel the shared provider re-list. The
// proof is channel-synced, not timing: the provider mock blocks until
// released, the cancel lands while it is blocked, and the test then waits for
// the background persist to land. If the shared work were bound to the waiter
// (the old bug), the persist would never run and the wait times out.
func TestVirtualCandidatesRefreshServiceWaiterCancelDoesNotAbortSharedWork(t *testing.T) {
	source := refreshTestSource(8, "movie:y", "virtual://movie/y")
	var listCalls int32
	entered := make(chan struct{})
	release := make(chan struct{})
	persisted := make(chan struct{})
	var enteredOnce, persistedOnce sync.Once
	svc := &VirtualCandidatesRefreshService{
		ListFresh: VirtualPlaybackStreamListerFunc(func(ctx context.Context, path string, _ int, _ string, _ int) ([]VirtualPlaybackStream, error) {
			atomic.AddInt32(&listCalls, 1)
			enteredOnce.Do(func() { close(entered) })
			<-release
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			default:
			}
			return []VirtualPlaybackStream{{ID: "a", URI: path + "?result=a"}}, nil
		}),
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			persistedOnce.Do(func() { close(persisted) })
			return nil
		},
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Detail: &fakeRefreshDetail{detail: refreshTestDetail()},
	}

	// One waiter joins the shared refresh; entered proves the provider call
	// is running inside the singleflight registration.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelErr := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		_, _, err := refreshSourcesCtx(svc, cancelCtx, "movie:y", 1, "p")
		cancelErr <- err
	}()
	<-started
	<-entered
	// The waiter disconnects while the provider is blocked. It must observe
	// its own interruption, while the shared work continues detached. Bound
	// the wait: with the old blocking behavior this receive would hang
	// forever instead of reaching any later timeout.
	cancel()
	select {
	case err := <-cancelErr:
		if err == nil {
			t.Fatal("canceled waiter got nil error, want an interruption error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("canceled waiter never returned: shared work is bound to the waiter context")
	}
	close(release)
	select {
	case <-persisted:
	case <-time.After(10 * time.Second):
		t.Fatal("shared provider work was aborted by the waiter cancel: persist never ran")
	}

	// A fresh waiter afterwards gets a good list — the cancel neither aborted
	// the first wave nor poisoned the shared state. No provider-call assertion
	// here: singleflight forgets completed calls, so a fresh waiter may join
	// the first wave (1 call) or start its own (2 calls) depending on timing,
	// and either is correct.
	if _, _, err := refreshSources(svc, "movie:y", 1, "p"); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if got := atomic.LoadInt32(&listCalls); got < 1 || got > 2 {
		t.Fatalf("provider list calls = %d, want 1 or 2 (join or fresh wave)", got)
	}
}

// TestVirtualCandidatesRefreshServiceProviderCauseSurfaces proves a failed
// provider listing keeps its underlying cause in the retryable 503: the async
// job persists exactly this message, so the version-list banner can only show
// what is kept here. Transport errors embed the request URL, which may carry
// credentials, so only the host plus the root cause may surface.
func TestVirtualCandidatesRefreshServiceProviderCauseSurfaces(t *testing.T) {
	cases := []struct {
		name    string
		listErr error
		wantSub string
		notSub  []string
	}{
		{
			name:    "id translation failure passes through",
			listErr: fmt.Errorf("%w: %w", ErrVirtualRefreshProvider, errors.New("TVMaze returned status 429 for TVDB series ID 424536")),
			wantSub: "TVMaze returned status 429 for TVDB series ID 424536",
		},
		{
			name:    "fail-fast backoff passes through",
			listErr: fmt.Errorf("%w: %w", ErrVirtualRefreshProvider, errors.New("provider listing failed recently")),
			wantSub: "provider listing failed recently",
		},
		{
			name: "transport error is reduced to host plus root cause",
			listErr: fmt.Errorf("%w: %w", ErrVirtualRefreshProvider,
				fmt.Errorf("lookup TVDB series ID 424536: %w", &url.Error{
					Op:  "Get",
					URL: "https://provider.example/streams?token=secret-token-123",
					Err: errors.New("connection refused"),
				})),
			wantSub: "provider.example: connection refused",
			notSub:  []string{"secret-token-123", "https://provider.example"},
		},
		{
			name:    "bare sentinel keeps the generic message",
			listErr: ErrVirtualRefreshProvider,
			wantSub: "The provider could not be reached; try again.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := refreshTestSource(7, "series:x", "virtual://series/x")
			svc := &VirtualCandidatesRefreshService{
				ListFresh: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
					return nil, tc.listErr
				}),
				Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
					t.Fatal("persist must not run on provider failure")
					return nil
				},
				ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
					return []*models.MediaFile{source}, nil
				},
				Detail: &fakeRefreshDetail{detail: refreshTestDetail()},
			}
			_, _, err := refreshSources(svc, "series:x", 1, "p")
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable {
				t.Fatalf("err = %v, want a 503 APIError", err)
			}
			if !strings.Contains(apiErr.Message, tc.wantSub) {
				t.Fatalf("message = %q, want substring %q", apiErr.Message, tc.wantSub)
			}
			for _, banned := range tc.notSub {
				if strings.Contains(apiErr.Message, banned) {
					t.Fatalf("message = %q, must not contain %q", apiErr.Message, banned)
				}
			}
		})
	}
}

// TestVirtualCandidatesListingOnlyDiscoverySchedulesNoProbe pins the trigger
// boundary: the explicit discover operation is a listing surface, so it lists
// and persists candidates and prepares nothing.
func TestVirtualCandidatesListingOnlyDiscoverySchedulesNoProbe(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	streams := []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}
	detail := refreshTestDetail()
	detail.Type = "movie"
	persisted := 0
	service := &VirtualCandidatesRefreshService{
		Detail: &fakeRefreshDetail{detail: detail},
		ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return streams, nil
		}),
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			persisted++
			return nil
		},
	}
	service.ScheduleDefaultFileProbe = func(string, *models.MediaFile, []VirtualPlaybackStream, catalog.AccessFilter) {
		t.Fatal("a listing-only discovery must not schedule a pre-play probe chain")
	}

	versions, err := service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryListingOnly)
	if err != nil {
		t.Fatalf("listing-only discovery: %v", err)
	}
	if len(versions) == 0 {
		t.Fatal("listing-only discovery returned no versions; it must still list")
	}
	if persisted != 1 {
		t.Fatalf("persist calls = %d, want 1: a listing-only run still persists its listing", persisted)
	}
}

// TestVirtualCandidatesListingOnlyAndDetailFlightsDoNotCoalesce pins that the
// two intents are separate work: a listing-only run in flight must not decide
// whether a detail read gets its preparation.
func TestVirtualCandidatesListingOnlyAndDetailFlightsDoNotCoalesce(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	streams := []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}
	detail := refreshTestDetail()
	detail.Type = "movie"
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	service := &VirtualCandidatesRefreshService{
		Detail: &fakeRefreshDetail{detail: detail},
		ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			started <- struct{}{}
			<-release
			return streams, nil
		}),
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error { return nil },
	}
	var scheduled atomic.Int32
	service.ScheduleDefaultFileProbe = func(string, *models.MediaFile, []VirtualPlaybackStream, catalog.AccessFilter) {
		scheduled.Add(1)
	}

	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryListingOnly)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("listing-only run never reached the provider")
	}
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryDetail)
	}()
	// The per-source critical section makes the detail run wait for the
	// listing's list-and-persist; release the listing, then expect the
	// detail run's own provider call.
	close(release)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("detail discovery did not issue its own provider call")
	}
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("discovery run did not finish")
		}
	}
	if got := scheduled.Load(); got != 1 {
		t.Fatalf("scheduled preparations = %d, want exactly the detail run's one", got)
	}
}

// TestVirtualCandidatesPersistSerializedPerSource pins that a listing that
// starts first cannot commit its candidates while a detail run is persisting,
// and the detail run therefore commits and schedules last.
func TestVirtualCandidatesPersistSerializedPerSource(t *testing.T) {
	source := refreshTestSource(7, "movie:x", "virtual://movie/x")
	streams := []VirtualPlaybackStream{{ID: "candidate", URI: "virtual://movie/x?result=candidate"}}
	detail := refreshTestDetail()
	detail.Type = "movie"
	firstPersist := make(chan struct{})
	secondPersist := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	var scheduled atomic.Int32
	service := &VirtualCandidatesRefreshService{
		Detail: &fakeRefreshDetail{detail: detail},
		ListCached: VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
			return streams, nil
		}),
		ContentFiles: func(context.Context, string) ([]*models.MediaFile, error) {
			return []*models.MediaFile{source}, nil
		},
		Persist: func(context.Context, *models.MediaFile, []VirtualPlaybackStream) error {
			if calls.Add(1) == 1 {
				close(firstPersist)
				<-releaseFirst
			} else {
				close(secondPersist)
			}
			return nil
		},
	}
	service.ScheduleDefaultFileProbe = func(string, *models.MediaFile, []VirtualPlaybackStream, catalog.AccessFilter) {
		scheduled.Add(1)
	}

	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryListingOnly)
	}()
	select {
	case <-firstPersist:
	case <-time.After(2 * time.Second):
		t.Fatal("listing-only run never reached persistence")
	}
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = service.DiscoverVirtualCandidates(context.Background(), 1, "profile", "movie:x", catalog.AccessFilter{}, VirtualDiscoveryDetail)
	}()
	select {
	case <-secondPersist:
		t.Fatal("detail run overlapped the listing's persistence")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseFirst)
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("discovery run did not finish")
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("persist calls = %d, want the listing and detail writes", got)
	}
	if got := scheduled.Load(); got != 1 {
		t.Fatalf("scheduled preparations = %d, want the detail run's one", got)
	}
}

func TestCompletedIndexerReleaseCandidateIsPlayableAndStable(t *testing.T) {
	source := &models.MediaFile{ID: 1, ContentID: "movie-tmdb-44450", FilePath: "virtual://movie/tt0057846", MediaFolderID: 2, VirtualOwnerInstallationID: 5}
	release := virtuallibrary.IndexerRelease{
		ID: 228, GUID: "guid-angelique", Title: "Angelique.Marquise.Des.Anges.1964.1080p.BluRay.REMUX.AVC.DTS-HD-MA.2.0-UnKn0wn",
		SizeBytes: 20002148409, NormalizedName: "angeliquemarquisedesanges19641080pblurayremuxavcdtshdma20unkn0wn",
	}
	streamURL := "http://altmount:8085/api/files/stream?path=complete%2FMovies%2FAngelique.mkv&download_key=abc"
	first, ok := completedIndexerReleaseCandidate(release, source, streamURL)
	if !ok {
		t.Fatal("completedIndexerReleaseCandidate rejected a valid release")
	}
	second, ok := completedIndexerReleaseCandidate(release, source, streamURL)
	if !ok || first.ID != second.ID || first.URI != second.URI {
		t.Fatalf("candidate is not deterministic: %+v vs %+v", first, second)
	}
	if !strings.HasPrefix(first.URI, "virtual://movie/tt0057846?result=") {
		t.Fatalf("candidate URI = %q, want a result= candidate under the source group", first.URI)
	}
	if first.ProviderURL != streamURL || first.ProviderReleaseName == "" || first.ProviderGUID != "indexer:guid-angelique" {
		t.Fatalf("candidate provider identity incomplete: %+v", first)
	}
	if first.Resolution != "1080p" || first.FileSize != release.SizeBytes {
		t.Fatalf("candidate metadata = resolution %q size %d, want 1080p and %d", first.Resolution, first.FileSize, release.SizeBytes)
	}
	if first.OwnerInstallationID != 5 {
		t.Fatalf("owner = %d, want 5", first.OwnerInstallationID)
	}
}
