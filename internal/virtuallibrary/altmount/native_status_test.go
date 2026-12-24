package altmount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/virtuallibrary/stream"
)

func nativeStatusTestServer(t *testing.T, queueBody, healthBody string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/queue", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(queueBody))
	})
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(healthBody))
	})
	return httptest.NewServer(mux)
}

const nativeQueueFixture = `{"data":[` +
	`{"status":"failed","nzb_display_name":"F1.The.Movie.2025.MULTi.TRUEFRENCH.WiTH.AD.1080p.WEB.Atmos.H264-SUPPLY.nzb"},` +
	`{"status":"waiting_repair","nzb_display_name":"Waiting.Movie.2024.1080p.WEB-DL.x264-GRP.nzb"},` +
	`{"status":"processing","nzb_display_name":"Processing.Movie.2024.1080p.WEB-DL.x264-GRP.nzb"},` +
	`{"status":"completed","nzb_display_name":"Done.Movie.2024.1080p.WEB-DL.x264-GRP.nzb"}` +
	`]}`

const nativeHealthFixture = `{"data":[` +
	`{"status":"corrupted","file_path":"complete/Movies/Corrupt.Movie.2024.1080p.WEB-DL.x264-GRP-0123456789abcdef/Corrupt.Movie.2024.1080p.WEB-DL.x264-GRP.mkv"},` +
	`{"status":"healthy","file_path":"complete/Movies/Good.Movie.2024.1080p.WEB-DL.x264-GRP-fedcba9876543210/Good.Movie.2024.1080p.WEB-DL.x264-GRP.mkv"},` +
	`{"status":"pending","file_path":"complete/Movies/Pending.Movie.2024.1080p.WEB-DL.x264-GRP-0011223344556677/Pending.Movie.2024.1080p.WEB-DL.x264-GRP.mkv"}` +
	`]}`

func TestNativeStatusRefreshMapsQueueAndHealth(t *testing.T) {
	srv := nativeStatusTestServer(t, nativeQueueFixture, nativeHealthFixture)
	defer srv.Close()
	n := &nativeStatusClient{client: srv.Client()}
	if err := n.refresh(context.Background(), srv.URL, ""); err != nil {
		t.Fatalf("native refresh: %v", err)
	}
	for _, tc := range []struct {
		name string
		want NativeReleaseState
	}{
		{"F1.The.Movie.2025.MULTi.TRUEFRENCH.WiTH.AD.1080p.WEB.Atmos.H264-SUPPLY", NativeUnstreamable},
		{"Waiting.Movie.2024.1080p.WEB-DL.x264-GRP", NativeUnstreamable},
		{"Processing.Movie.2024.1080p.WEB-DL.x264-GRP", NativeNotReady},
		{"Done.Movie.2024.1080p.WEB-DL.x264-GRP", NativeStreamable},
		{"Corrupt.Movie.2024.1080p.WEB-DL.x264-GRP", NativeUnstreamable},
		{"Good.Movie.2024.1080p.WEB-DL.x264-GRP", NativeStreamable},
		{"Pending.Movie.2024.1080p.WEB-DL.x264-GRP", NativeNotReady},
	} {
		got, known := n.verdict(tc.name)
		if !known || got != tc.want {
			t.Fatalf("verdict(%q) = %q, known=%t; want %q", tc.name, got, known, tc.want)
		}
	}
	if _, known := n.verdict("Unlisted.Movie.2024.1080p.WEB-DL.x264-GRP"); known {
		t.Fatal("an unlisted release has a verdict")
	}
}

func TestReleaseFailedAndDownloadingUseTheNativeVerdicts(t *testing.T) {
	srv := nativeStatusTestServer(t, nativeQueueFixture, nativeHealthFixture)
	defer srv.Close()
	c := &altmountStateClient{
		client: srv.Client(),
		native: &nativeStatusClient{client: srv.Client()},
		url:    srv.URL,
	}
	c.refreshNative(context.Background())
	if failed, known := c.ReleaseFailed("F1.The.Movie.2025.MULTi.TRUEFRENCH.WiTH.AD.1080p.WEB.Atmos.H264-SUPPLY"); !failed || !known {
		t.Fatalf("native failed release = failed:%t known:%t", failed, known)
	}
	if failed, known := c.ReleaseFailed("Good.Movie.2024.1080p.WEB-DL.x264-GRP"); failed || !known {
		t.Fatalf("healthy release = failed:%t known:%t", failed, known)
	}
	if downloading, known := c.ReleaseDownloading("Processing.Movie.2024.1080p.WEB-DL.x264-GRP"); !downloading || !known {
		t.Fatalf("processing release = downloading:%t known:%t", downloading, known)
	}
}

func TestClassifyCandidatesLetsTheNativeVerdictOutrankSABnzbd(t *testing.T) {
	srv := nativeStatusTestServer(t, nativeQueueFixture, nativeHealthFixture)
	defer srv.Close()
	c := &altmountStateClient{
		client: srv.Client(),
		native: &nativeStatusClient{client: srv.Client()},
		url:    srv.URL,
	}
	c.refreshNative(context.Background())
	candidates := []stream.StreamCandidate{
		{Name: "F1.The.Movie.2025.MULTi.TRUEFRENCH.WiTH.AD.1080p.WEB.Atmos.H264-SUPPLY"},
		{Name: "Corrupt.Movie.2024.1080p.WEB-DL.x264-GRP"},
		{Name: "Good.Movie.2024.1080p.WEB-DL.x264-GRP"},
	}
	c.ClassifyCandidates(candidates)
	if !candidates[0].SourceFailed {
		t.Fatal("native failed queue release was not marked SourceFailed")
	}
	if !candidates[1].SourceFailed {
		t.Fatal("native corrupted health release was not marked SourceFailed")
	}
	if candidates[2].SourceFailed || candidates[2].SourcePending {
		t.Fatal("healthy release was marked failed or pending")
	}
}

func TestReleaseStreamURLUsesNativeHealthPathAndHashedKey(t *testing.T) {
	srv := nativeStatusTestServer(t, nativeQueueFixture, nativeHealthFixture)
	defer srv.Close()
	const apiKey = "test-altmount-key"
	c := &altmountStateClient{
		client: srv.Client(),
		native: &nativeStatusClient{client: srv.Client()},
		url:    srv.URL,
		apiKey: apiKey,
	}
	c.refreshNative(context.Background())
	streamURL, ok := c.ReleaseStreamURL(context.Background(), "Good.Movie.2024.1080p.WEB-DL.x264-GRP")
	if !ok {
		t.Fatal("ReleaseStreamURL did not resolve the completed health item")
	}
	parsed, err := url.Parse(streamURL)
	if err != nil {
		t.Fatalf("parse stream URL: %v", err)
	}
	if parsed.Path != "/api/files/stream" {
		t.Fatalf("path = %q, want /api/files/stream", parsed.Path)
	}
	const wantPath = "complete/Movies/Good.Movie.2024.1080p.WEB-DL.x264-GRP-fedcba9876543210/Good.Movie.2024.1080p.WEB-DL.x264-GRP.mkv"
	if got := parsed.Query().Get("path"); got != wantPath {
		t.Fatalf("path query = %q, want %q", got, wantPath)
	}
	digest := sha256.Sum256([]byte(apiKey))
	if got := parsed.Query().Get("download_key"); got != hex.EncodeToString(digest[:]) {
		t.Fatalf("download_key = %q, want sha256(apiKey)", got)
	}
	for _, unknown := range []string{"Unlisted.Movie.2024.1080p.WEB-DL.x264-GRP", ""} {
		if got, ok := c.ReleaseStreamURL(context.Background(), unknown); ok || strings.TrimSpace(got) != "" {
			t.Fatalf("ReleaseStreamURL(%q) = %q, %t; want no URL", unknown, got, ok)
		}
	}
}

func TestReleaseStreamURLLocatesCompletedQueueFileInReleaseDirectory(t *testing.T) {
	const release = "Queue.Movie.2024.1080p.WEB-DL.x264-GRP"
	const vfsDir = "complete/" + release
	mux := http.NewServeMux()
	mux.HandleFunc("/api/queue", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"status":"completed","nzb_display_name":"` + release + `.nzb","target_path":"` + release + `","storage_path":"/complete/` + release + `"}]}`))
	})
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	mux.HandleFunc("/api/files/info", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") != vfsDir+"/"+release+".mkv" {
			_, _ = w.Write([]byte(`{"success":false,"error":{"code":"NOT_FOUND","message":"File metadata not found"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"data":{"file_size":12345,"status":"healthy"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	const apiKey = "test-altmount-key"
	c := &altmountStateClient{
		client: srv.Client(),
		native: &nativeStatusClient{client: srv.Client()},
		url:    srv.URL,
		apiKey: apiKey,
	}
	c.refreshNative(context.Background())
	streamURL, ok := c.ReleaseStreamURL(context.Background(), release)
	if !ok {
		t.Fatal("ReleaseStreamURL did not resolve the completed queue release")
	}
	parsed, err := url.Parse(streamURL)
	if err != nil {
		t.Fatalf("parse stream URL: %v", err)
	}
	if got := parsed.Query().Get("path"); got != vfsDir+"/"+release+".mkv" {
		t.Fatalf("path query = %q, want the probed media file inside the release directory", got)
	}
	if got := c.native.dirs[ReleaseKey(release)]; got != vfsDir {
		t.Fatalf("recorded directory = %q, want %q", got, vfsDir)
	}
}

func TestNativeStatusCompletedQueueStaysStreamableWhileHealthPending(t *testing.T) {
	queue := `{"data":[{"status":"completed","nzb_display_name":"Fresh.Movie.2024.1080p.WEB-DL.x264-GRP.nzb"}]}`
	health := `{"data":[{"status":"pending","file_path":"complete/Movies/Fresh.Movie.2024.1080p.WEB-DL.x264-GRP-0011223344556677/Fresh.Movie.2024.1080p.WEB-DL.x264-GRP.mkv"}]}`
	srv := nativeStatusTestServer(t, queue, health)
	defer srv.Close()
	n := &nativeStatusClient{client: srv.Client()}
	if err := n.refresh(context.Background(), srv.URL, ""); err != nil {
		t.Fatalf("native refresh: %v", err)
	}
	if got, known := n.verdict("Fresh.Movie.2024.1080p.WEB-DL.x264-GRP"); !known || got != NativeStreamable {
		t.Fatalf("completed queue + pending health = %q known=%t, want Streamable", got, known)
	}

	corruptQueue := `{"data":[{"status":"completed","nzb_display_name":"Corrupt.Movie.2024.1080p.WEB-DL.x264-GRP.nzb"}]}`
	srv2 := nativeStatusTestServer(t, corruptQueue, nativeHealthFixture)
	defer srv2.Close()
	n2 := &nativeStatusClient{client: srv2.Client()}
	if err := n2.refresh(context.Background(), srv2.URL, ""); err != nil {
		t.Fatalf("native refresh: %v", err)
	}
	if got, known := n2.verdict("Corrupt.Movie.2024.1080p.WEB-DL.x264-GRP"); !known || got != NativeUnstreamable {
		t.Fatalf("completed queue + corrupted health = %q known=%t, want Unstreamable", got, known)
	}
}

func TestClassifyCandidatesConfirmsCompletedNativeQueueWithoutHistory(t *testing.T) {
	srv := nativeStatusTestServer(t,
		`{"data":[{"status":"completed","nzb_display_name":"Fresh.Movie.2024.1080p.WEB-DL.x264-GRP.nzb"}]}`,
		`{"data":[{"status":"pending","file_path":"complete/Movies/Fresh.Movie.2024.1080p.WEB-DL.x264-GRP-0011223344556677/Fresh.Movie.2024.1080p.WEB-DL.x264-GRP.mkv"}]}`)
	defer srv.Close()
	c := &altmountStateClient{client: srv.Client(), native: &nativeStatusClient{client: srv.Client()}, url: srv.URL}
	c.refreshNative(context.Background())
	candidates := []stream.StreamCandidate{{Name: "Fresh.Movie.2024.1080p.WEB-DL.x264-GRP", FileSize: 1000}}
	c.ClassifyCandidates(candidates)
	if !candidates[0].SourceConfirmed || candidates[0].SourcePending || candidates[0].SourceFailed {
		t.Fatalf("completed queue candidate = confirmed:%t pending:%t failed:%t, want confirmed only",
			candidates[0].SourceConfirmed, candidates[0].SourcePending, candidates[0].SourceFailed)
	}
}

func TestAltmountSlotKeysMatchPlainReleaseNameAcrossStorageHash(t *testing.T) {
	const plain = "Veer.Zaara.2004.720p.Hindi.BluRay.5.1.ESub.x264-HDHub4u.Tv"
	keys := altmountSlotKeys("/complete/Movies/"+plain+"-bac120ea57088a28", plain+".nzb")
	found := false
	for _, key := range keys {
		if key == ReleaseKey(plain) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("slot keys %v do not contain plain release key %q", keys, ReleaseKey(plain))
	}
}
