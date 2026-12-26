package subsource

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Silo-Server/silo-server/internal/subtitles"
)

func TestDownloadRefusesRedirectOffTheAPIHost(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		otherHits.Add(1)
		_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\noff host\n"))
	}))
	defer other.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer api.Close()

	if _, _, err := New(Config{APIKey: "synthetic", BaseURL: api.URL}).Download(t.Context(), "42", subtitles.DownloadTarget{}); err == nil {
		t.Fatal("download followed an off-host redirect")
	}
	// The key travels in a header that Go keeps on a redirect to another
	// host, so the other host must never be asked.
	if n := otherHits.Load(); n != 0 {
		t.Fatalf("off-host server received %d requests", n)
	}
}

func TestSearchNamesBosnianAndMacedonianBothWays(t *testing.T) {
	for _, tc := range []struct{ code, name string }{{"bs", "bosnian"}, {"mk", "macedonian"}} {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/movies/search":
					_, _ = io.WriteString(w, `{"success":true,"data":[{"movieId":7}]}`)
				case "/subtitles":
					if got := r.URL.Query().Get("language"); got != tc.name {
						t.Errorf("language filter = %q, want %q", got, tc.name)
					}
					_, _ = io.WriteString(w, `{"success":true,"data":[{"subtitleId":1,"language":"`+strings.ToUpper(tc.name[:1])+tc.name[1:]+`"}]}`)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			provider := New(Config{APIKey: "synthetic", BaseURL: server.URL})
			results, err := provider.Search(t.Context(), subtitles.SearchRequest{Title: "Fixture", Languages: []string{tc.code}})
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 1 || results[0].Language != tc.code {
				t.Fatalf("results = %+v, want one %s result", results, tc.code)
			}
		})
	}
}
