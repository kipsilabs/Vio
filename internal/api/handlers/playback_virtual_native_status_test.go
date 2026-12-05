package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary"
)

// virtualNativeStatusRefreshVerdictFailed is the provider verdict the forced
// native refresh installs. The handler test's VirtualReleaseFailed reads it, so
// the durable-resume gate can only refuse once the refresh callback has run.
var virtualNativeStatusRefreshVerdictFailed bool

// TestResolveVirtualPlaybackSourceRefreshesNativeStatusBeforeStoredURLGate
// pins the start-time freshness fix: a row that names a provider release and
// still owns a usable stored URL must not reach the durable-resume gate before
// the native queue/health verdicts were refreshed. The fake detailed resolver
// succeeds, so only the refreshed failed verdict keeps the stored URL from
// being served.
func TestResolveVirtualPlaybackSourceRefreshesNativeStatusBeforeStoredURLGate(t *testing.T) { //nolint:funlen // one fixture proves both the gate refusal and the failed-verdict refusal; splitting duplicates the handler setup
	const (
		pinnedURI  = "virtual://movie/tt-native?result=cand-a"
		siblingURI = "virtual://movie/tt-native?result=cand-b"
		release    = "F1.The.Movie.2025.MULTi.TRUEFRENCH.WiTH.AD.1080p.WEB.Atmos.H264-SUPPLY"
	)
	const storedURL = "https://93.184.216.34/stream/token=stored"
	const freshURL = "https://93.184.216.34/stream/token=fresh"
	expiresAt := time.Now().Add(2 * time.Hour)

	newFile := func() *models.MediaFile {
		return &models.MediaFile{
			ID:                         41,
			ContentID:                  "movie-tt-native",
			FilePath:                   pinnedURI,
			VirtualOwnerInstallationID: 5,
			ProviderReleaseName:        release,
			Resolution:                 "1080p",
			ResolvedURL:                storedURL,
			ResolvedURLExpiresAt:       &expiresAt,
		}
	}
	newHandler := func(events *[]string, refreshCalls *int, resolve func(context.Context, string) (ResolvedVirtualMedia, error)) *PlaybackHandler {
		return &PlaybackHandler{
			PlaybackConfig: func() config.PlaybackConfig {
				return config.PlaybackConfig{MaxVirtualFailoverAttempts: 3}
			},
			VirtualNativeStatusRefresh: func(context.Context) error {
				*refreshCalls++
				*events = append(*events, "refresh")
				virtualNativeStatusRefreshVerdictFailed = true
				return nil
			},
			VirtualReleaseFailed: func(name string) (bool, bool) {
				if strings.TrimSpace(name) != release {
					return false, false
				}
				return virtualNativeStatusRefreshVerdictFailed, virtualNativeStatusRefreshVerdictFailed
			},
			VirtualPlaybackStreamLister: VirtualPlaybackStreamListerFunc(func(_ context.Context, _ string, _ int, _ string, _ int) ([]VirtualPlaybackStream, error) {
				return []VirtualPlaybackStream{{ID: "cand-b", URI: siblingURI, Resolution: "1080p"}}, nil
			}),
			VirtualMediaDetailedResolver: VirtualMediaDetailedResolverFunc(func(ctx context.Context, path string, _ int, _ int, _ string, _ bool, _ []string, _ string) (ResolvedVirtualMedia, error) {
				*events = append(*events, "resolve "+path)
				return resolve(ctx, path)
			}),
			// The start resolve requires a resolver at all; the detailed
			// resolver above owns every attempt this test drives.
			VirtualPlaybackResolver: VirtualPlaybackResolverFunc(func(_ context.Context, path string, _ int, _ string, _ int) (string, error) {
				return "", fmt.Errorf("unexpected un-detailed resolve of %q", path)
			}),
		}
	}
	call := func(t *testing.T, h *PlaybackHandler) error {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v2/playback/start", nil)
		_, err := h.resolveVirtualPlaybackSource(req, newFile(), "profile-1", false, nil, "", "", 0, false, virtualResolveOptionsV3{sessionBound: true})
		return err
	}

	t.Run("failed verdict refuses the stored URL before resolving", func(t *testing.T) {
		virtualNativeStatusRefreshVerdictFailed = false
		t.Cleanup(func() { virtualNativeStatusRefreshVerdictFailed = false })

		var events []string
		refreshCalls := 0
		h := newHandler(&events, &refreshCalls, func(_ context.Context, path string) (ResolvedVirtualMedia, error) {
			if path != pinnedURI {
				return ResolvedVirtualMedia{}, fmt.Errorf("resolved a sibling %q", path)
			}
			return ResolvedVirtualMedia{URL: freshURL, URI: pinnedURI, CandidateID: "cand-a"}, nil
		})

		// A successful resolve is expected here; the point is that it had to run
		// because the refreshed verdict refused the stored URL.
		if err := call(t, h); err != nil {
			t.Fatalf("resolve error: %v", err)
		}
		if refreshCalls != 1 {
			t.Fatalf("native status refresh calls = %d, want 1", refreshCalls)
		}
		if len(events) < 2 || events[0] != "refresh" {
			t.Fatalf("events = %v, want the refresh before any resolve", events)
		}
		if events[1] != "resolve "+pinnedURI {
			t.Fatalf("events = %v, want the pinned row resolved after the refresh", events)
		}
		for _, event := range events {
			if strings.Contains(event, siblingURI) {
				t.Fatalf("events = %v, resolved a sibling under the session binding", events)
			}
		}
	})

	t.Run("failed verdict makes the resolve fail without rotating", func(t *testing.T) {
		virtualNativeStatusRefreshVerdictFailed = false
		t.Cleanup(func() { virtualNativeStatusRefreshVerdictFailed = false })

		var events []string
		refreshCalls := 0
		h := newHandler(&events, &refreshCalls, func(_ context.Context, path string) (ResolvedVirtualMedia, error) {
			if path != pinnedURI {
				return ResolvedVirtualMedia{}, fmt.Errorf("resolved a sibling %q", path)
			}
			// The provider's current verdict is failed, so the pinned release is
			// unavailable and the session-bound resolver refuses to rotate.
			return ResolvedVirtualMedia{}, fmt.Errorf("pinned release unavailable: %w", virtuallibrary.ErrPinnedCandidateUnavailable)
		})

		err := call(t, h)
		if err == nil {
			t.Fatal("resolve returned no error for a provider-failed pinned release")
		}
		if !errors.Is(err, virtuallibrary.ErrPinnedCandidateUnavailable) {
			t.Fatalf("err = %v, want ErrPinnedCandidateUnavailable", err)
		}
		if refreshCalls != 1 {
			t.Fatalf("native status refresh calls = %d, want 1", refreshCalls)
		}
		if !virtualNativeStatusRefreshVerdictFailed {
			t.Fatal("the refreshed verdict was not installed before the gate")
		}
		if len(events) < 2 || events[0] != "refresh" {
			t.Fatalf("events = %v, want the refresh before any resolve", events)
		}
		if events[1] != "resolve "+pinnedURI {
			t.Fatalf("events = %v, want only the pinned row resolved", events)
		}
		for _, event := range events {
			if strings.Contains(event, siblingURI) {
				t.Fatalf("events = %v, resolved a sibling under the session binding", events)
			}
		}
	})
}
