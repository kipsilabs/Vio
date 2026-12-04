package altmount

import (
	"context"
	"net/http"
	"net/http/httptest"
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
