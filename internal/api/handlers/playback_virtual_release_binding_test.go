package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/models"
)

// TestResolveVirtualPlaybackSourceRefusesMovedReleaseBinding pins the
// release-identity check on the accept path: when the provider renumbers a
// candidate and the resolver returns a different release's bytes under the
// viewer's pinned row, the start must refuse instead of planning those bytes
// under the selected release.
func TestResolveVirtualPlaybackSourceRefusesMovedReleaseBinding(t *testing.T) {
	const (
		pinnedURI       = "virtual://movie/tt-moved?result=cand-a"
		selectedRelease = "F1.The.Movie.2025.MULTi.TRUEFRENCH.WiTH.AD.1080p.WEB.Atmos.H264-SUPPLY"
		movedRelease    = "F1.The.Movie.2025.MULTi.VFF.VFQ.Hybrid.2160p.UHD.BluRay.REMUX.CUSTOM.DV.HDR10Plus.HEVC.TrueHD.7.1.Atmos-ONLY"
	)
	h := &PlaybackHandler{
		PlaybackConfig: func() config.PlaybackConfig {
			return config.PlaybackConfig{MaxVirtualFailoverAttempts: 3}
		},
		AllowPrivateStreams:        func(int) bool { return true },
		VirtualNativeStatusRefresh: func(context.Context) error { return nil },
		VirtualReleaseFailed:       func(string) (bool, bool) { return false, true },
		VirtualPlaybackStreamLister: VirtualPlaybackStreamListerFunc(func(_ context.Context, _ string, _ int, _ string, _ int) ([]VirtualPlaybackStream, error) {
			return []VirtualPlaybackStream{{ID: "cand-a", URI: pinnedURI, Resolution: "1080p"}}, nil
		}),
		VirtualMediaDetailedResolver: VirtualMediaDetailedResolverFunc(func(_ context.Context, _ string, _ int, _ int, _ string, _ bool, _ []string, _ string) (ResolvedVirtualMedia, error) {
			return ResolvedVirtualMedia{
				URL: "http://127.0.0.1:9/moved.mp4", URI: pinnedURI, CandidateID: "cand-a",
				ProviderReleaseName: movedRelease,
			}, nil
		}),
		VirtualPlaybackResolver: VirtualPlaybackResolverFunc(func(_ context.Context, path string, _ int, _ string, _ int) (string, error) {
			return "http://127.0.0.1:9/" + virtualResultCandidateID(path) + ".mp4", nil
		}),
	}
	file := &models.MediaFile{
		ID: 51, ContentID: "movie-tt-moved", FilePath: pinnedURI,
		VirtualOwnerInstallationID: 5, ProviderReleaseName: selectedRelease, Resolution: "1080p",
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v2/playback/start", nil)

	_, err := h.resolveVirtualPlaybackSource(req, file, "profile-1", false, nil, "", "", 0, false, virtualResolveOptionsV3{sessionBound: true})
	if err == nil {
		t.Fatal("resolve accepted a moved candidate binding under the selected release")
	}
	if !errors.Is(err, errVirtualCandidateVerdictUnknown) {
		t.Fatalf("err = %v, want errVirtualCandidateVerdictUnknown", err)
	}
}
