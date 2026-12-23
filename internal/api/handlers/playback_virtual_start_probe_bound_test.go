package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

type virtualProbeBoundFixture struct {
	requested  *models.MediaFile
	alternates []*models.MediaFile
	handler    *PlaybackHandler
	probeCalls *atomic.Int32
}

// A start must probe the release the viewer selected, not every sibling the
// planner might fall back to. The probe opens the provider's play endpoint,
// which mints a release and can fetch its NZB; walking six versions with one
// probe each turned one Play into a burst of provider side effects. The
// selected row is still probed, while sibling planning stays on the provider
// listing's declared metadata.
func TestVirtualStartProbesOnlyTheSelectedCandidate(t *testing.T) {
	fixture := newVirtualProbeBoundFixture(t)
	started := startV3PlaybackForHandlerTest(t, fixture.handler, virtualProbeBoundStartRequest(t, fixture.requested))

	if started.PlaybackPlan == nil {
		t.Fatalf("start returned no plan: terminal=%#v", started.Terminal)
	}
	if started.PlaybackPlan.EffectiveMediaFileID != fixture.requested.ID {
		t.Fatalf("start served file %d, want the playable selected row %d",
			started.PlaybackPlan.EffectiveMediaFileID, fixture.requested.ID)
	}
	if started.PlaybackPlan.SubstitutedFromFileID != 0 {
		t.Fatalf("canonical start reported a substitution from %d", started.PlaybackPlan.SubstitutedFromFileID)
	}
	if got := fixture.probeCalls.Load(); got != 1 {
		t.Fatalf("provider play calls = %d, want 1 (only the selected candidate); alternates must be planned from the listing", got)
	}
}

// A substitute is proved playable before commit unless the provider already
// holds a completed copy of that release, and the selected release is always
// probed. This is what keeps a canonical start to one provider play call while
// still refusing to commit unverified substitute bytes.
func TestVirtualSubstituteProbePolicy(t *testing.T) {
	cached := "virtual://movie/tt-policy?result=cached"
	uncached := "virtual://movie/tt-policy?result=uncached"
	unknown := "virtual://movie/tt-policy?result=unknown"
	selected := "virtual://movie/tt-policy?result=selected"
	h := &PlaybackHandler{VirtualReleaseCacheStatus: func(_ context.Context, uri string, _ int) (bool, bool) {
		switch uri {
		case cached:
			return true, true
		case uncached:
			return false, true
		}
		return false, false
	}}
	ctx := context.Background()

	if !h.virtualCandidateProbeAffordable(ctx, selected, 5, true) {
		t.Fatal("the selected release must always be probe-affordable")
	}
	if h.virtualCandidateProbeAffordable(ctx, cached, 5, false) {
		t.Fatal("a completed substitute must not be probe-affordable")
	}
	if h.virtualSubstituteVerificationRequired(ctx, cached, 5) {
		t.Fatal("a completed substitute needs no verification probe")
	}
	if !h.virtualSubstituteVerificationRequired(ctx, uncached, 5) {
		t.Fatal("an uncached substitute must be verified before commit")
	}
	if !h.virtualSubstituteVerificationRequired(ctx, unknown, 5) {
		t.Fatal("an unknown release state must fail closed and require verification")
	}
}

// A start-path walk with the provider's completion signal wired must not open
// the provider's play endpoint for an alternate. Opening an AltMount Stremio
// link queues an NZB, so probing each alternate turned one plain Play into a
// stream of completed imports. The walk plans that alternate from the
// listing's declared metadata; only the committed candidate opens the URL.
func TestVirtualAlternateWalkSkipsMutatingProbeWithCompletionSignal(t *testing.T) {
	uri := "virtual://movie/tt-walk-no-mutating-probe?result=cand-1"
	key := virtualProbeFailureKey(uri, 5)
	virtualProbeFailures.clear(key)
	t.Cleanup(func() { virtualProbeFailures.clear(key) })

	stored := &models.MediaFile{
		ID: 434, ContentID: "movie-walk-no-mutating-probe", FilePath: uri,
		Container: "virtual", VirtualOwnerInstallationID: 5,
	}
	lister := VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
		return []VirtualPlaybackStream{{
			ID: "cand-1", URI: uri, OwnerInstallationID: 5,
			Resolution: "1080p", CodecVideo: "h264", CodecAudio: "aac", Container: "mkv",
		}}, nil
	})
	var probes atomic.Int32
	h := virtualProbeGateCandidateHandler(stored, lister,
		func(_ context.Context, _ string, f *models.MediaFile) (*models.MediaFile, error) {
			probes.Add(1)
			return f, nil
		},
		func(context.Context, models.VirtualFilePersistArgs) (int64, error) { return 1, nil })
	h.VirtualReleaseCacheStatus = func(context.Context, string, int) (bool, bool) { return false, true }

	req := httptest.NewRequest(http.MethodPost, "/api/v1/playback/start", nil)
	ctx, cancel := context.WithTimeout(req.Context(), virtualStartVersionFallbackCandidateBudget)
	defer cancel()
	req = req.WithContext(ctx)
	resolved, err := h.resolveVirtualPlaybackSource(req, stored, "profile-1", true, nil, "", "", 0, false,
		virtualResolveOptionsV3{
			startPathProbe:      true,
			bypassProviderFloor: true,
			listingBudget:       virtualStartVersionFallbackListingBudget,
		})
	if err != nil {
		t.Fatalf("alternate resolve: %v", err)
	}
	if got := probes.Load(); got != 0 {
		t.Fatalf("provider play probes = %d, want 0 for a speculative alternate with a completion signal", got)
	}
	if resolved.ProbeSucceeded {
		t.Fatalf("resolved.ProbeSucceeded = true, want declared metadata with no probe")
	}
	if resolved.Provenance != ProbeProvenanceDeclared {
		t.Fatalf("provenance = %q, want %q", resolved.Provenance, ProbeProvenanceDeclared)
	}
}

func newVirtualProbeBoundFixture(t *testing.T) virtualProbeBoundFixture {
	t.Helper()
	// Each test needs its own content key: probe failures and sticky pins live in
	// package-level tables, and a damper armed by one case would make the next
	// answer from declared metadata instead of exercising its probe.
	content := "movie-probe-bound-" + strings.ToLower(t.Name())
	neutral := "virtual://movie/" + content

	requested := virtualProbeBoundSelectedRow(t, content, neutral)
	alternates, streams := virtualProbeBoundAlternates(requested, neutral)
	probeCalls := &atomic.Int32{}
	return virtualProbeBoundFixture{
		requested:  requested,
		alternates: alternates,
		handler:    virtualProbeBoundHandler(t, requested, alternates, streams, probeCalls),
		probeCalls: probeCalls,
	}
}

func virtualProbeBoundSelectedRow(t *testing.T, content, neutral string) *models.MediaFile {
	t.Helper()
	requested := v3HandlerFixtureFile(t)
	requested.ID = 700
	requested.ContentID = content
	requested.FilePath = neutral + "?result=selected"
	requested.VirtualOwnerInstallationID = 5
	requested.ProviderVideoHash = "hash-selected"
	requested.ProviderReleaseName = "Movie.Selected.1080p"
	requested.FileSize = 2_000_000_000
	// A newly listed version the catalog has not probed yet. With no stored
	// track inventory the merged plan cannot be route-validated from declared
	// metadata, so the start must probe the selected release synchronously
	// before it plans. Probe age cannot force that any more: a kept inventory is
	// trusted for the life of the row.
	requested.ProbeUpdatedAt = nil
	requested.Resolution = ""
	requested.CodecVideo = ""
	requested.CodecAudio = ""
	requested.Container = ""
	requested.Bitrate = 0
	requested.VideoTracks = nil
	requested.AudioTracks = nil
	return requested
}

func virtualProbeBoundAlternates(requested *models.MediaFile, neutral string) ([]*models.MediaFile, []VirtualPlaybackStream) {
	alternates := make([]*models.MediaFile, 0, 6)
	streams := []VirtualPlaybackStream{{
		ID: "selected", URI: requested.FilePath, OwnerInstallationID: 5,
		PreserveProviderOrder: true,
	}}
	for i := 1; i <= 6; i++ {
		alternateValue := *requested
		alternate := &alternateValue
		alternate.ID = requested.ID + i
		alternate.FilePath = neutral + "?result=alt-" + strconv.Itoa(i)
		alternate.ProviderVideoHash = "hash-alt-" + strconv.Itoa(i)
		alternate.ProviderReleaseName = "Movie.Alt" + strconv.Itoa(i) + ".1080p"
		// The alternates can be planned from what the listing declares.
		alternate.Container = "mp4"
		alternate.Resolution = "1080p"
		alternate.CodecVideo = "h264"
		alternate.CodecAudio = "aac"
		alternate.VideoTracks = []models.VideoTrack{{Codec: "h264", Profile: "high", Level: 41, Width: 1920, Height: 1080, FrameRate: "24000/1001", Bitrate: 8_000, BitDepth: 8, VideoRange: "SDR", VideoRangeType: "SDR"}}
		alternate.AudioTracks = []models.AudioTrack{{Codec: "aac", Channels: 2, Layout: "stereo", Default: true}}
		alternates = append(alternates, alternate)
		streams = append(streams, VirtualPlaybackStream{
			ID: "alt-" + strconv.Itoa(i), URI: alternate.FilePath, OwnerInstallationID: 5,
			Resolution: "1080p", CodecVideo: "h264", CodecAudio: "aac", Container: "mp4",
			FileSize: alternate.FileSize, PreserveProviderOrder: true,
		})
	}
	return alternates, streams
}

func virtualProbeBoundHandler(t *testing.T, requested *models.MediaFile, alternates []*models.MediaFile, streams []VirtualPlaybackStream, probeCalls *atomic.Int32) *PlaybackHandler {
	t.Helper()
	byPath := map[string]*models.MediaFile{requested.FilePath: requested}
	for _, alternate := range alternates {
		byPath[alternate.FilePath] = alternate
	}
	handler := NewPlaybackHandler(playback.NewSessionManager(0, 0), byPathPlaybackFileResolver{
		testPlaybackFileResolver: testPlaybackFileResolver{file: requested},
		byPath:                   byPath,
	})
	handler.FileVersionFetcher = testPlaybackFileVersionFetcher{byContent: map[string][]*models.MediaFile{
		requested.ContentID: append([]*models.MediaFile{requested}, alternates...),
	}}
	handler.VirtualFileLookup = func(_ context.Context, path string) (*models.MediaFile, error) {
		return byPath[path], nil
	}
	handler.VirtualPlaybackStreamLister = VirtualPlaybackStreamListerFunc(func(context.Context, string, int, string, int) ([]VirtualPlaybackStream, error) {
		return streams, nil
	})
	handler.VirtualPlaybackResolver = VirtualPlaybackResolverFunc(func(_ context.Context, path string, _ int, _ string, _ int) (string, error) {
		return "http://127.0.0.1:8080/stream?path=" + path, nil
	})
	handler.VirtualMediaDetailedResolver = VirtualMediaDetailedResolverFunc(func(_ context.Context, uri string, _ int, _ int, _ string, _ bool, _ []string, _ string) (ResolvedVirtualMedia, error) {
		return ResolvedVirtualMedia{
			URL: "http://127.0.0.1:8080/stream?path=" + uri, URI: uri,
			CandidateID: virtualResultCandidateID(uri), OwnerID: 5,
		}, nil
	})
	handler.VirtualPlaybackSourceProber = virtualProbeBoundProber(probeCalls)
	handler.VirtualFileSaver = func(context.Context, models.VirtualFilePersistArgs) (int64, error) { return 1, nil }
	handler.ItemLookup = staticRuntimeItemLookup{runtime: 10}
	handler.SettingsRepo = &mutablePlaybackSettingsV3{values: map[string]string{"allow_4k_transcode": "true"}}
	handler.PlaybackConfig = playbackTestConfig("", "")
	handler.ItemAccess = allowAllPlaybackItemAccess{}
	return handler
}

// virtualProbeBoundProber reports the selected release's probed bytes as a
// healthy 1080p stream matching the item runtime. The row carries no stored
// inventory, so the enumeration is the only source of its track list.
func virtualProbeBoundProber(probeCalls *atomic.Int32) func(context.Context, string, *models.MediaFile) (*models.MediaFile, error) {
	return func(_ context.Context, _ string, file *models.MediaFile) (*models.MediaFile, error) {
		probeCalls.Add(1)
		probed := *file
		probed.ProbedFormatSize = file.FileSize
		probed.Duration = 600 // matches the fixture item's 10-minute runtime
		probed.Resolution = "1080p"
		probed.CodecVideo = "h264"
		probed.CodecAudio = "aac"
		probed.Container = "mp4"
		probed.Bitrate = 8_000
		probed.VideoTracks = []models.VideoTrack{{Codec: "h264", Profile: "high", Level: 41, Width: 1920, Height: 1080, FrameRate: "24000/1001", Bitrate: 8_000, BitDepth: 8, VideoRange: "SDR", VideoRangeType: "SDR"}}
		probed.AudioTracks = []models.AudioTrack{{Codec: "aac", Channels: 2, Layout: "stereo", Default: true}}
		return &probed, nil
	}
}

func virtualProbeBoundStartRequest(t *testing.T, requested *models.MediaFile) playback.StartRequestV3 {
	t.Helper()
	start := v3HandlerStartRequest()
	start.FileID = requested.ID
	start.QualityPreference = "auto"
	start.ClientPlaybackContext.Deliveries[playback.DeliveryClassHLSV3] = playback.DeliveryCapabilityV3{
		Enabled: true, SupportedOnDevice: true, Containers: []string{"hls"},
		VideoCodecs: []string{"h264"}, AudioDecodeCodecs: []string{"aac"},
	}
	return start
}

// A detail read may pre-probe exactly one virtual version: the row the page
// will play. That is the selected row when the read names one, otherwise the
// first playable virtual row. Every other listed version is only being
// evaluated, so it stays on the listing's declared metadata and the play path
// probes it if it is chosen later.
func TestVirtualDetailProbeFileID(t *testing.T) {
	unavailable := false
	local := catalog.FileVersion{FileID: 1, FilePath: "/media/movie/heat.mkv", Container: "mkv"}
	virtualA := catalog.FileVersion{FileID: 2, FilePath: "virtual://movie/heat?result=a", Container: "virtual"}
	virtualB := catalog.FileVersion{FileID: 3, FilePath: "virtual://movie/heat?result=b", Container: "virtual"}
	failed := catalog.FileVersion{FileID: 4, FilePath: "virtual://movie/heat?result=dead", Container: "virtual", Failed: true}
	down := catalog.FileVersion{FileID: 5, FilePath: "virtual://movie/heat?result=down", Container: "mkv", Available: &unavailable}

	cases := []struct {
		name     string
		versions []catalog.FileVersion
		selected int
		want     int
	}{
		{name: "default skips local and failed", versions: []catalog.FileVersion{local, failed, virtualA, virtualB}, want: virtualA.FileID},
		{name: "default skips unavailable", versions: []catalog.FileVersion{down, virtualB}, want: virtualB.FileID},
		{name: "selected row wins", versions: []catalog.FileVersion{local, virtualA, virtualB}, selected: virtualB.FileID, want: virtualB.FileID},
		{name: "selected local has no virtual probe", versions: []catalog.FileVersion{local, virtualA}, selected: local.FileID, want: 0},
		{name: "selected failed has no probe", versions: []catalog.FileVersion{virtualA, failed}, selected: failed.FileID, want: 0},
		{name: "selection the list dropped has no probe", versions: []catalog.FileVersion{virtualA}, selected: 99, want: 0},
		{name: "no playable virtual row", versions: []catalog.FileVersion{local, failed, down}, want: 0},
		{name: "no versions", selected: 1, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := VirtualDetailProbeFileID(tc.versions, tc.selected); got != tc.want {
				t.Fatalf("VirtualDetailProbeFileID = %d, want %d", got, tc.want)
			}
		})
	}
}

// versionCheckBoundStore serves the rows a versions liveness check reads and
// models the fenced recovery clear for one of them.
type versionCheckBoundStore struct {
	mu   sync.Mutex
	rows map[int]*models.MediaFile
}

func (s *versionCheckBoundStore) GetByID(_ context.Context, id int) (*models.MediaFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok {
		return nil, errors.New("file not found")
	}
	clone := *row
	return &clone, nil
}

func (s *versionCheckBoundStore) clearFailed(_ context.Context, id int, _ string, _ *time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok {
		return nil
	}
	clone := *row
	clone.FailedAt = nil
	s.rows[id] = &clone
	return nil
}

func versionCheckBoundVirtualRow(id int) *models.MediaFile {
	return &models.MediaFile{
		ID:                         id,
		ContentID:                  "movie:seek-probe-bound",
		FilePath:                   "virtual://movie/tt0113277?result=cand-" + strconv.Itoa(id),
		Container:                  "virtual",
		VirtualOwnerInstallationID: 7,
	}
}

func versionCheckBoundResultByID(results []VersionCheckResult) map[int]VersionCheckResult {
	byID := make(map[int]VersionCheckResult, len(results))
	for _, result := range results {
		byID[result.FileID] = result
	}
	return byID
}

// A batched page liveness pass is not a probe trigger. The web client checks
// every virtual version of an item (73 ids in two batches on ds-seek), and
// resolving each unprobed row opened the provider's mutating play endpoint once
// per version. The batch answers from the durable state the listing already
// recorded and resolves nothing; the play path verifies the row that starts.
func TestVersionCheckBatchDoesNotProbeUnprobedVirtualRows(t *testing.T) {
	probedAt := time.Now().Add(-time.Minute)
	store := &versionCheckBoundStore{rows: make(map[int]*models.MediaFile)}
	ids := make([]int, 0, 11)
	for i := 1; i <= 8; i++ {
		row := versionCheckBoundVirtualRow(i)
		store.rows[i] = row
		ids = append(ids, i)
	}
	probed := versionCheckBoundVirtualRow(9)
	probed.ProbeUpdatedAt = &probedAt
	store.rows[9] = probed
	ids = append(ids, 9)
	localPresent := &models.MediaFile{ID: 10, ContentID: "movie:seek-probe-bound", FilePath: "/media/present.mkv"}
	localMissing := &models.MediaFile{ID: 11, ContentID: "movie:seek-probe-bound", FilePath: "/media/missing.mkv", MissingSince: &probedAt}
	store.rows[10] = localPresent
	store.rows[11] = localMissing
	ids = append(ids, 10, 11, 999)

	var calls atomic.Int32
	h := &CatalogResourceHandler{
		FileResolver: store,
		ItemAccess:   permissiveItemAccess{},
		VirtualResolver: VirtualMediaDetailedResolverFunc(func(context.Context, string, int, int, string, bool, []string, string) (ResolvedVirtualMedia, error) {
			calls.Add(1)
			return ResolvedVirtualMedia{URL: "http://provider.test/live.mp4"}, nil
		}),
	}

	results := h.CheckVersions(t.Context(), ids)
	if got := calls.Load(); got != 0 {
		t.Fatalf("provider play calls = %d, want 0 for a batch of unprobed rows", got)
	}
	byID := versionCheckBoundResultByID(results)
	for i := 1; i <= 9; i++ {
		if result, ok := byID[i]; !ok || !result.Available || result.Failed {
			t.Fatalf("virtual row %d verdict = %+v, want available and not failed", i, result)
		}
	}
	if result := byID[10]; !result.Available || result.Failed {
		t.Fatalf("present local verdict = %+v, want available", result)
	}
	if result := byID[11]; result.Available || result.Failed {
		t.Fatalf("missing local verdict = %+v, want unavailable without a failed verdict", result)
	}
	if result := byID[999]; result.Available || result.Failed {
		t.Fatalf("unknown row verdict = %+v, want unavailable without a failed verdict", result)
	}
}

// A batch still resolves one row it can act on: a durably failed pin, so a
// recovered release can clear its verdict. It must not resolve every failed
// row, and it never resolves the unprobed rows beside it.
func TestVersionCheckBatchResolvesAtMostOneFailedRow(t *testing.T) {
	store := &versionCheckBoundStore{rows: make(map[int]*models.MediaFile)}
	ids := make([]int, 0, 10)
	for i := 1; i <= 8; i++ {
		store.rows[i] = versionCheckBoundVirtualRow(i)
		ids = append(ids, i)
	}
	past := time.Now().Add(-time.Hour)
	for i := 9; i <= 10; i++ {
		row := versionCheckBoundVirtualRow(i)
		row.FailedAt = &past
		store.rows[i] = row
		ids = append(ids, i)
	}

	var calls atomic.Int32
	h := &CatalogResourceHandler{
		FileResolver: store,
		ItemAccess:   permissiveItemAccess{},
		VirtualResolver: VirtualMediaDetailedResolverFunc(func(_ context.Context, uri string, _ int, _ int, _ string, _ bool, _ []string, requested string) (ResolvedVirtualMedia, error) {
			calls.Add(1)
			return ResolvedVirtualMedia{URL: "http://provider.test/live.mp4", URI: uri, CandidateID: requested}, nil
		}),
		ClearVirtualFailed: store.clearFailed,
	}

	results := h.CheckVersions(t.Context(), ids)
	if got := calls.Load(); got != 1 {
		t.Fatalf("provider play calls = %d, want 1 (one failed row, none of the unprobed rows)", got)
	}
	byID := versionCheckBoundResultByID(results)
	for i := 1; i <= 8; i++ {
		if result := byID[i]; !result.Available || result.Failed {
			t.Fatalf("unprobed row %d was resolved or changed: %+v", i, result)
		}
	}
	recovered, failed := 0, 0
	for i := 9; i <= 10; i++ {
		result := byID[i]
		switch {
		case result.Failed:
			failed++
		case result.Available:
			recovered++
		}
	}
	if recovered != 1 || failed != 1 {
		t.Fatalf("failed-row verdicts recovered=%d failed=%d, want exactly one of each", recovered, failed)
	}
}

// A single-file check names the one row the caller asked about, so it is the
// one row the check may resolve. The batched page pass is the bounded one.
func TestVersionCheckSingleFileStillResolvesItsRow(t *testing.T) {
	row := versionCheckBoundVirtualRow(1)
	store := &versionCheckBoundStore{rows: map[int]*models.MediaFile{row.ID: row}}
	var calls atomic.Int32
	h := &CatalogResourceHandler{
		FileResolver: store,
		ItemAccess:   permissiveItemAccess{},
		VirtualResolver: VirtualMediaDetailedResolverFunc(func(_ context.Context, uri string, _ int, _ int, _ string, _ bool, _ []string, requested string) (ResolvedVirtualMedia, error) {
			calls.Add(1)
			return ResolvedVirtualMedia{URL: "http://provider.test/live.mp4", URI: uri, CandidateID: requested}, nil
		}),
	}

	results := h.CheckVersions(t.Context(), []int{row.ID})
	if got := calls.Load(); got != 1 {
		t.Fatalf("provider play calls = %d, want 1 for a single-file check", got)
	}
	if len(results) != 1 || !results[0].Available || results[0].Failed {
		t.Fatalf("single-file verdict = %+v, want available", results)
	}
}

func TestCompletedReleaseProbeSkipRequiresPlannerEvidence(t *testing.T) {
	unprobed := &models.MediaFile{ID: 1, FilePath: "virtual://movie/tt-dv?result=new", Container: "virtual"}
	if completedReleaseProbeSkipSafe(unprobed) {
		t.Fatal("unprobed completed variant must not skip the evidence probe")
	}
	pendingDV := &models.MediaFile{
		ID: 2, FilePath: "virtual://movie/tt-dv?result=dv", Container: "virtual",
		Resolution: "2160p", CodecVideo: "hevc", CodecAudio: "eac3",
		HDR: true, Bitrate: 12000, Duration: 6000,
		VideoTracks: []models.VideoTrack{{Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10, FrameRate: "23.976", VideoRangeType: "DOVI"}},
		AudioTracks: []models.AudioTrack{{Codec: "eac3", Channels: 6}},
	}
	if completedReleaseProbeSkipSafe(pendingDV) {
		t.Fatal("unprobed DV row without profile/provenance must still probe")
	}
	probedDV := *pendingDV
	probedDV.Container = "mkv"
	probedDV.ProbeUpdatedAt = timePtr(time.Now())
	probedDV.VideoTracks = []models.VideoTrack{{Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10, FrameRate: "23.976", VideoRangeType: "DOVI", DVProfile: 8, DVConfigPresent: true, DVBLCompatIDPresent: true, DVBLPresent: true, DVRPUPresent: true, DVBLCompatID: 1}}
	if !completedReleaseProbeSkipSafe(&probedDV) {
		t.Fatal("probed DV row with profile and provenance must skip the probe")
	}
}

func TestStartProbeBudgetAllowsOneMutatingProbe(t *testing.T) {
	ctx := withVirtualPlayProbeBudget(context.Background())
	h := &PlaybackHandler{}
	if !h.virtualCandidateProbeAffordable(ctx, "virtual://movie/tt?result=selected", 1, true) {
		t.Fatal("selected release must spend the one-probe budget")
	}
	if h.virtualCandidateProbeAffordable(ctx, "virtual://movie/tt?result=selected", 1, true) {
		t.Fatal("a second probe in the same Play must be refused")
	}
	if h.virtualCandidateProbeAffordable(ctx, "virtual://movie/tt?result=sibling", 1, false) {
		t.Fatal("substitute probe must be refused after the one-probe budget is spent")
	}
	if h.virtualSubstituteVerificationRequired(ctx, "virtual://movie/tt?result=sibling", 1) {
		t.Fatal("substitutes inside a start must stay metadata-only")
	}
}

func TestApplyVirtualReleaseEvidencePreservesAudioAndSubtitleTracks(t *testing.T) {
	row := &models.MediaFile{
		ID: 7, FilePath: "virtual://movie/tt?result=rotated",
		ProviderReleaseName: "Movie.2024.1080p.WEB-DL", ProviderReleaseSize: 8_000_000_000,
	}
	cand := VirtualPlaybackStream{
		URI: "virtual://movie/tt?result=rotated", ProviderReleaseName: "Movie.2024.1080p.WEB-DL",
		FileSize: 8_000_000_000, Resolution: "1080p", CodecVideo: "h264",
	}
	payload, err := json.Marshal(virtualVariantEvidence{
		VideoTracks:    []models.VideoTrack{{Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8, FrameRate: "23.976", Bitrate: 8000, VideoRangeType: "SDR"}},
		AudioTracks:    []models.AudioTrack{{Index: 1, Codec: "eac3", Channels: 6, Language: "eng"}},
		SubtitleTracks: []models.SubtitleTrack{{Index: 2, Codec: "subrip", Language: "eng"}},
		Resolution:     "1080p", CodecVideo: "h264", CodecAudio: "eac3", Container: "mkv",
		Bitrate: 8000, Duration: 6000, ProbedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotVariant string
	h := &PlaybackHandler{VirtualReleaseEvidenceLookup: func(_ string, _ int64, variant string) []byte {
		gotVariant = variant
		return payload
	}}
	if !h.applyVirtualReleaseEvidence(context.Background(), row, cand) {
		t.Fatal("persisted variant evidence was not applied")
	}
	if gotVariant != "rotated" {
		t.Fatalf("lookup variant = %q, want rotated", gotVariant)
	}
	if len(row.AudioTracks) != 1 || row.AudioTracks[0].Codec != "eac3" || row.AudioTracks[0].Channels != 6 {
		t.Fatalf("audio tracks lost: %+v", row.AudioTracks)
	}
	if len(row.SubtitleTracks) != 1 || row.SubtitleTracks[0].Codec != "subrip" || row.SubtitleTracks[0].Language != "eng" {
		t.Fatalf("subtitle tracks lost: %+v", row.SubtitleTracks)
	}
	if len(row.VideoTracks) != 1 || row.ProbeUpdatedAt == nil {
		t.Fatalf("video evidence not applied: tracks=%d probed=%v", len(row.VideoTracks), row.ProbeUpdatedAt)
	}
}
