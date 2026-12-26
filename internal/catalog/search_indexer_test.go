package catalog

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
)

// The sync task rebuilds an index that is missing or has another schema,
// applies changed index settings in place to one that has the current schema,
// and otherwise leaves the index alone. The in-place update never sends the
// embedder, which only a rebuild may change, and fails when Meilisearch fails
// the settings task, so the recorded fingerprint stays and the next sync
// retries.
func TestCatalogSearchIndexMaintenanceChoosesRebuildSettingsOrNothing(t *testing.T) {
	settings := DefaultCatalogSearchSettings()
	settings.Provider = SearchProviderMeilisearch
	settings.SemanticEnabled = true
	schema := catalogSearchMeilisearchSchemaVersion(settings.Embedder, settings.IndexTypes, settings.SemanticEnabled, settings.BinaryQuantized)
	const (
		active  = "silo_media_items_rebuild_100"
		missing = "silo_media_items_rebuild_200"
	)
	var (
		mu         sync.Mutex
		patched    []map[string]any
		taskStatus = "succeeded"
	)
	client := newMeilisearchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/indexes/"+active+"/stats":
			_, _ = w.Write([]byte(`{"numberOfDocuments":42}`))
		case r.Method == http.MethodGet && r.URL.Path == "/indexes/"+missing+"/stats":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Index not found.","code":"index_not_found"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/indexes/"+active+"/settings":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode settings: %v", err)
			}
			patched = append(patched, body)
			_, _ = w.Write([]byte(`{"taskUid":7}`))
		case r.Method == http.MethodGet && r.URL.Path == "/tasks/7":
			_, _ = w.Write([]byte(`{"status":"` + taskStatus + `","error":{"message":"bad setting"}}`))
		default:
			t.Errorf("unexpected Meilisearch request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})

	tests := []struct {
		name  string
		state SearchIndexState
		want  catalogSearchIndexMaintenance
	}{
		{"apostrophe, article and short word", catalogSearchDocument{Type: "series", Title: "The Raven\u2019s Gate II"},
			[]string{"The Raven\u2019s Gate II", "the raven s gate ii", "The Ravens Gate II", "the ravens gate ii", "the ravensgate ii"}},
		{"alias", catalogSearchDocument{Type: "movie", Title: "2099", Aliases: []string{"Stone Bridge 2099"}},
			[]string{"2099", "Stone Bridge 2099", "stone bridge 2099", "stonebridge 2099"}},
		{"episode", catalogSearchDocument{Type: "episode", Title: "Stone Bridge's End"},
			[]string{"Stone Bridge's End", "stone bridge s end", "Stone Bridges End", "stone bridges end"}},
		{"number word", catalogSearchDocument{Type: "movie", Title: "Seven Stone Bridges"},
			[]string{"Seven Stone Bridges", "7 stone bridges", "sevenstone bridges", "seven stonebridges"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := catalogSearchTitleVariants(tc.doc); !slices.Equal(got, tc.want) {
				t.Fatalf("variants = %q, want %q", got, tc.want)
			}
		})
	}
}
