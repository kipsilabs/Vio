package virtuallibrary_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/virtuallibrary"
)

// identityRematchProvider serves two distinct releases so a re-list can be
// matched by the durable identity of one of them. Result ids are stable within
// a test run; the "absent pin" is a fabricated id, which is what the provider
// produces when it renumbers results between listings.
func identityRematchProvider(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/manifest.json" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"org.stremio.test","resources":["stream"],"types":["movie","series"]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"streams": [
				{"name": "1080p", "title": "Alpha.Movie.2024.1080p.WEB-DL.x264", "fileSize": 8000000000, "url": "http://192.168.1.100:8080/alpha.mkv"},
				{"name": "720p", "title": "Beta.Movie.2024.720p.WEB-DL.x264", "fileSize": 4000000000, "url": "http://192.168.1.100:8080/beta.mkv"}
			]
		}`))
	}))
	t.Cleanup(server.Close)
	return server
}

const absentResultID = "ffffffffffffffffffffffff"

// TestResolveDetailedRematchesSameReleaseByIdentity proves a pinned id absent
// from a fresh listing is treated as the same release re-identified when a
// listed candidate carries the row's durable identity, and that the resolver
// reports the re-match rather than a substitution.
func TestResolveDetailedRematchesSameReleaseByIdentity(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)
	ctx := context.Background()
	streams, err := svc.ListStreams(ctx, "virtual://movie/tt100")
	if err != nil || len(streams) != 2 {
		t.Fatalf("ListStreams: count=%d err=%v, want 2", len(streams), err)
	}
	target := streams[0]
	identity := virtuallibrary.PersistedCandidateIdentity{
		ReleaseName: target.ProviderReleaseName,
		ReleaseSize: target.FileSize,
	}
	if identity.ReleaseName == "" || identity.ReleaseSize == 0 {
		t.Fatalf("fixture did not carry a name+size identity: %+v", identity)
	}

	res, err := svc.ResolveDetailed(
		virtuallibrary.WithPersistedCandidateIdentity(ctx, identity),
		"virtual://movie/tt100?result="+absentResultID,
		false, nil, "", true, false,
	)
	if err != nil {
		t.Fatalf("rematch resolve: %v", err)
	}
	if !res.IdentityRematched {
		t.Fatal("resolver did not report the same-release re-identification")
	}
	if res.CandidateID != target.ID {
		t.Fatalf("rematched candidate = %q, want %q", res.CandidateID, target.ID)
	}
	if res.URL != target.ProviderURL {
		t.Fatalf("rematched URL = %q, want the matched candidate's %q", res.URL, target.ProviderURL)
	}
	if !strings.Contains(res.URI, "result="+target.ID) {
		t.Fatalf("rematched URI = %q, want the new result id", res.URI)
	}
}

// TestResolveDetailedRematchesWhenStaleResultIDNamesAnotherRelease proves a
// listed result id that now maps to a different release is not trusted over
// the row's durable identity. Providers renumber result ids per listing, so a
// stale id can still be present and point at a sibling release; the resolve
// must re-identify the row's own release under its current id and report
// IdentityRematched.
func TestResolveDetailedRematchesWhenStaleResultIDNamesAnotherRelease(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)
	ctx := context.Background()
	streams, err := svc.ListStreams(ctx, "virtual://movie/tt100")
	if err != nil || len(streams) != 2 {
		t.Fatalf("ListStreams: count=%d err=%v, want 2", len(streams), err)
	}
	alpha, beta := streams[0], streams[1]
	if alpha.ProviderReleaseName == beta.ProviderReleaseName {
		t.Fatalf("fixture releases share a name: %+v", streams)
	}
	identity := virtuallibrary.PersistedCandidateIdentity{
		ReleaseName: alpha.ProviderReleaseName,
		ReleaseSize: alpha.FileSize,
	}

	// The row is an auto selection (unbound, substitution allowed), and the
	// stale id is present in the fresh listing under the other release.
	res, err := svc.ResolveDetailed(
		virtuallibrary.WithPersistedCandidateIdentity(ctx, identity),
		"virtual://movie/tt100?result="+beta.ID,
		false, nil, "", false, true,
	)
	if err != nil {
		t.Fatalf("stale-id rematch resolve: %v", err)
	}
	if !res.IdentityRematched {
		t.Fatal("resolver did not report the stale result id re-identification")
	}
	if res.CandidateID != alpha.ID {
		t.Fatalf("resolved candidate = %q, want the row's release %q (not the stale id's %q)", res.CandidateID, alpha.ID, beta.ID)
	}
	if !strings.Contains(res.URI, "result="+alpha.ID) {
		t.Fatalf("resolved URI = %q, want the current result id %q", res.URI, alpha.ID)
	}
}

// TestResolveDetailedRematchUpdatesSessionPreferredID is the regression for a
// session-bound rematch whose caller also passes the dead preferred id: both the
// requested result id and the session's preferred id name the old, now-absent
// result. The rematch must move the preferred id to the re-identified candidate
// so the dead-session guard below sees the session's own release and serves it
// instead of refusing a valid rematch. Substitution stays disabled.
func TestResolveDetailedRematchUpdatesSessionPreferredID(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)
	ctx := context.Background()
	streams, err := svc.ListStreams(ctx, "virtual://movie/tt100")
	if err != nil || len(streams) != 2 {
		t.Fatalf("ListStreams: count=%d err=%v, want 2", len(streams), err)
	}
	target := streams[0]
	identity := virtuallibrary.PersistedCandidateIdentity{
		ReleaseName: target.ProviderReleaseName,
		ReleaseSize: target.FileSize,
	}

	res, err := svc.ResolveDetailed(
		virtuallibrary.WithPersistedCandidateIdentity(ctx, identity),
		"virtual://movie/tt100?result="+absentResultID,
		false, nil, absentResultID, true, false,
	)
	if err != nil {
		t.Fatalf("a valid rematch was rejected when the caller passed the dead preferred id: %v", err)
	}
	if !res.IdentityRematched {
		t.Fatal("resolver did not report the same-release re-identification")
	}
	if res.CandidateID != target.ID {
		t.Fatalf("rematched candidate = %q, want %q", res.CandidateID, target.ID)
	}
	if !strings.Contains(res.URI, "result="+target.ID) {
		t.Fatalf("rematched URI = %q, want the new result id", res.URI)
	}
}

// TestResolveDetailedRematchStillRefusesDifferentRelease guards the other side
// of the regression: a session pin that no listed candidate matches by durable
// identity is still a dead release, even when the caller passes the preferred
// id. Moving the preferred id only applies to a proven same-release rematch.
func TestResolveDetailedRematchStillRefusesDifferentRelease(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)
	streams, err := svc.ListStreams(context.Background(), "virtual://movie/tt100")
	if err != nil || len(streams) != 2 {
		t.Fatalf("ListStreams: count=%d err=%v, want 2", len(streams), err)
	}
	identity := virtuallibrary.PersistedCandidateIdentity{
		VideoHash:   "a-hash-no-listed-candidate-carries",
		ReleaseName: streams[0].ProviderReleaseName,
		ReleaseSize: streams[0].FileSize,
	}

	_, err = svc.ResolveDetailed(
		virtuallibrary.WithPersistedCandidateIdentity(context.Background(), identity),
		"virtual://movie/tt100?result="+absentResultID,
		false, nil, absentResultID, true, false,
	)
	if err == nil {
		t.Fatal("a genuinely different release was served under the session binding")
	}
	if !strings.Contains(err.Error(), "no longer listed") {
		t.Fatalf("error = %v, want the session-bound dead-pin refusal", err)
	}
}

// TestResolveDetailedRematchRejectsSameNameDifferentSize proves a provider that
// reuses a release name cannot be treated as the same release when the size is
// materially different and there is no stronger identity tier. A small relative
// drift is tolerated (release sizes are rounded and a re-list can report a
// slightly different byte count); a different quality tier is not.
func TestResolveDetailedRematchRejectsSameNameDifferentSize(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)
	ctx := context.Background()
	streams, err := svc.ListStreams(ctx, "virtual://movie/tt100")
	if err != nil || len(streams) != 2 {
		t.Fatalf("ListStreams: count=%d err=%v, want 2", len(streams), err)
	}
	// The fixture's two releases are 8 GB and 4 GB: the stored name matches the
	// 8 GB release but the stored size is the 4 GB tier.
	identity := virtuallibrary.PersistedCandidateIdentity{
		ReleaseName: streams[0].ProviderReleaseName,
		ReleaseSize: streams[0].FileSize / 2,
	}

	_, err = svc.ResolveDetailed(
		virtuallibrary.WithPersistedCandidateIdentity(ctx, identity),
		"virtual://movie/tt100?result="+absentResultID,
		false, nil, "", true, false,
	)
	if err == nil {
		t.Fatal("expected the dead-pin refusal when the name matches but the size tier differs")
	}
	if !strings.Contains(err.Error(), "no longer listed") {
		t.Fatalf("error = %v, want the session-bound dead-pin refusal", err)
	}
}

// TestResolveDetailedRematchToleratesNameSizeDrift is the complement: a
// name-only row whose stored size drifted within tolerance still re-identifies
// the renumbered release. Sizes are rounded (and parsed as decimal GB), so a
// byte-exact comparison would spuriously report a live release dead.
func TestResolveDetailedRematchToleratesNameSizeDrift(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)
	ctx := context.Background()
	streams, err := svc.ListStreams(ctx, "virtual://movie/tt100")
	if err != nil || len(streams) != 2 {
		t.Fatalf("ListStreams: count=%d err=%v, want 2", len(streams), err)
	}
	identity := virtuallibrary.PersistedCandidateIdentity{
		ReleaseName: streams[0].ProviderReleaseName,
		ReleaseSize: streams[0].FileSize + streams[0].FileSize/100,
	}

	res, err := svc.ResolveDetailed(
		virtuallibrary.WithPersistedCandidateIdentity(ctx, identity),
		"virtual://movie/tt100?result="+absentResultID,
		false, nil, "", true, false,
	)
	if err != nil {
		t.Fatalf("a 1%% size drift must still re-identify the release: %v", err)
	}
	if !res.IdentityRematched {
		t.Fatal("resolver did not report the re-identification under size drift")
	}
}

// TestResolveDetailedRematchRejectsStrongerTierMismatch proves a stored hash that
// no listed candidate carries is a miss even when the name+size coincide: the
// stronger tier constrains the match so a re-used release name cannot be gamed.
func TestResolveDetailedRematchRejectsStrongerTierMismatch(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)
	ctx := context.Background()
	streams, err := svc.ListStreams(ctx, "virtual://movie/tt100")
	if err != nil || len(streams) != 2 {
		t.Fatalf("ListStreams: count=%d err=%v, want 2", len(streams), err)
	}
	identity := virtuallibrary.PersistedCandidateIdentity{
		VideoHash:   "a-hash-no-candidate-carries",
		ReleaseName: streams[0].ProviderReleaseName,
		ReleaseSize: streams[0].FileSize,
	}

	_, err = svc.ResolveDetailed(
		virtuallibrary.WithPersistedCandidateIdentity(ctx, identity),
		"virtual://movie/tt100?result="+absentResultID,
		false, nil, "", true, false,
	)
	if err == nil {
		t.Fatal("expected refusal when the stored hash matches no candidate")
	}
}

// TestResolveDetailedLegacyRowStaysRefused proves a row with no durable
// identity keeps today's behavior: the absent pin is refused.
func TestResolveDetailedLegacyRowStaysRefused(t *testing.T) {
	server := identityRematchProvider(t)
	svc := virtuallibrary.New(virtuallibrary.Config{
		Enabled:             true,
		ManifestURL:         server.URL + "/manifest.json",
		AllowInsecureHTTP:   true,
		AllowPrivateStreams: true,
	}, nil, nil)

	_, err := svc.ResolveDetailed(
		context.Background(),
		"virtual://movie/tt100?result="+absentResultID,
		false, nil, "", true, false,
	)
	if err == nil {
		t.Fatal("expected the dead-pin refusal for a legacy row with no identity")
	}
	if !strings.Contains(err.Error(), "no longer listed") {
		t.Fatalf("error = %v, want the session-bound dead-pin refusal", err)
	}
}
