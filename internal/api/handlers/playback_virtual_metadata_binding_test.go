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

// TestResolveVirtualPlaybackSourceRefusesMovedCandidateMetadata pins the
// metadata half of the selected-release check: when the resolver cannot name
// the release but returns a candidate whose declared resolution differs from
// the pinned row's, the start refuses instead of planning different bytes
// under the row's identity.
func TestResolveVirtualPlaybackSourceRefusesMovedCandidateMetadata(t *testing.T) {
	const pinnedURI = "virtual://movie/tt-meta?result=cand-a"
	h := &PlaybackHandler{
		PlaybackConfig: func() config.PlaybackConfig {
			return config.PlaybackConfig{MaxVirtualFailoverAttempts: 3}
		},
		AllowPrivateStreams:        func(int) bool { return true },
		VirtualNativeStatusRefresh: func(context.Context) error { return nil },
		VirtualReleaseFailed:       func(string) (bool, bool) { return false, true },
		VirtualPlaybackStreamLister: VirtualPlaybackStreamListerFunc(func(_ context.Context, _ string, _ int, _ string, _ int) ([]VirtualPlaybackStream, error) {
			return []VirtualPlaybackStream{{ID: "cand-a", URI: pinnedURI, Resolution: "2160p", HDR: "DV"}}, nil
		}),
		VirtualMediaDetailedResolver: VirtualMediaDetailedResolverFunc(func(_ context.Context, _ string, _ int, _ int, _ string, _ bool, _ []string, _ string) (ResolvedVirtualMedia, error) {
			return ResolvedVirtualMedia{URL: "http://127.0.0.1:9/moved.mp4", URI: pinnedURI, CandidateID: "cand-a"}, nil
		}),
		VirtualPlaybackResolver: VirtualPlaybackResolverFunc(func(_ context.Context, path string, _ int, _ string, _ int) (string, error) {
			return "http://127.0.0.1:9/" + virtualResultCandidateID(path) + ".mp4", nil
		}),
	}
	file := &models.MediaFile{
		ID: 52, ContentID: "movie-tt-meta", FilePath: pinnedURI,
		VirtualOwnerInstallationID: 5, ProviderReleaseName: "Movie.2024.1080p.SUPPLY", Resolution: "1080p",
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v2/playback/start", nil)

	_, err := h.resolveVirtualPlaybackSource(req, file, "profile-1", false, nil, "", "", 0, false, virtualResolveOptionsV3{sessionBound: true})
	if err == nil {
		t.Fatal("resolve accepted a 2160p candidate under a 1080p selected row")
	}
	if !errors.Is(err, errVirtualCandidateVerdictUnknown) {
		t.Fatalf("err = %v, want errVirtualCandidateVerdictUnknown", err)
	}
}
