package apiv2

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/librarymonitor"
	"github.com/Silo-Server/silo-server/internal/models"
)

type fakeLibraryMonitoring struct {
	snap librarymonitor.StatusSnapshot
	err  error
}

func (f *fakeLibraryMonitoring) RealtimeMonitoringStatus(context.Context) (librarymonitor.StatusSnapshot, error) {
	return f.snap, f.err
}

type monitoringEntry struct {
	LibraryID   string  `json:"library_id"`
	Enabled     bool    `json:"enabled"`
	State       string  `json:"state"`
	Backend     string  `json:"backend"`
	Detail      string  `json:"detail"`
	Directories int     `json:"directories"`
	NodeID      *string `json:"node_id"`
	UpdatedAt   *string `json:"updated_at"`
}

type monitoringBody struct {
	ServerEnabled bool              `json:"server_enabled"`
	Libraries     []monitoringEntry `json:"libraries"`
}

const monitoringPath = Prefix + "/libraries/realtime-monitoring"

func getMonitoring(t *testing.T, snap librarymonitor.StatusSnapshot) monitoringBody {
	t.Helper()
	deps := pilotDeps(nil, nil)
	deps.LibraryMonitoring = &fakeLibraryMonitoring{snap: snap}
	rec := do(t, newTestHandler(t, deps), http.MethodGet, monitoringPath, "", bearer(adminToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body monitoringBody
	decodeJSON(t, rec.Body, &body)
	return body
}

func monitoredFolder(id, sortOrder int) *models.MediaFolder {
	return &models.MediaFolder{ID: id, Name: "lib", Enabled: true, RealtimeMonitoring: true, SortOrder: sortOrder}
}

// folderCheckFixtureCases need no service: the folder does not exist.
func folderCheckFixtureCases() []fixtureCase {
	return []fixtureCase{
		{name: "check_realtime_monitoring_folder_missing", operationID: "checkRealtimeMonitoringFolder",
			scenario: "The folder is not on the answering server.",
			method:   http.MethodGet, path: monitoringPath + "/check?path=/silo-fixture-missing", headers: bearer(adminToken),
			status: http.StatusOK, assertHeaders: []string{"Content-Type", "Cache-Control"}, schema: "#/components/schemas/RealtimeMonitoringCheck"},
	}
}

// libraryMonitoringFixtureCases run against fixtureDeps' monitoring fake.
func libraryMonitoringFixtureCases() []fixtureCase {
	return []fixtureCase{
		{name: "get_library_realtime_monitoring_ok", operationID: "getLibraryRealtimeMonitoring",
			scenario: "One library monitored by a node, one with no fresh node report.",
			method:   http.MethodGet, path: monitoringPath, headers: bearer(adminToken),
			status: http.StatusOK, assertHeaders: []string{"Content-Type", "Cache-Control"}, schema: "#/components/schemas/LibraryRealtimeMonitoring"},
		{name: "get_library_capabilities_ok", operationID: "getLibraryCapabilities",
			scenario: "Administrator discovery of the library features this build supports.",
			method:   http.MethodGet, path: Prefix + "/libraries/capabilities", headers: bearer(adminToken),
			status: http.StatusOK, assertHeaders: []string{"Content-Type", "Cache-Control"}, schema: "#/components/schemas/LibraryCapabilities"},
	}
}
