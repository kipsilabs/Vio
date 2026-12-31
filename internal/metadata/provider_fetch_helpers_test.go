package metadata

import (
	"sync"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

// fetchGate holds each call until need calls wait at once, for synctest tests.
type fetchGate struct {
	need int

	mu       sync.Mutex
	arrived  int
	open     chan struct{}
	timedOut bool
}

func newFetchGate(need int) *fetchGate {
	return &fetchGate{need: need, open: make(chan struct{})}
}

func (g *fetchGate) wait() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.arrived++
	if g.arrived == g.need {
		close(g.open)
	}
	g.mu.Unlock()
	select {
	case <-g.open:
	case <-time.After(time.Minute):
		g.mu.Lock()
		g.timedOut = true
		g.mu.Unlock()
	}
}

func (g *fetchGate) check(t *testing.T, name string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.timedOut || g.arrived != g.need {
		t.Errorf("%s calls: %d arrived, want %d in flight at once (timed out %v)", name, g.arrived, g.need, g.timedOut)
	}
}

func bubbleAfterIDEpoch() {
	time.Sleep(time.Until(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))) //nolint:forbidigo // fake time in a synctest bubble
}

const fanoutSeriesID = "series-fanout"

// fanoutIDs are the series' ids at each remote provider.
var fanoutIDs = map[string]string{"tmdb": "100", "tvdb": "200"}

func seedFanoutSeries(t *testing.T) *testHarness {
	t.Helper()
	h := newTestHarness()
	h.service.seasonRepo = newFakeSeasonRepo()
	h.service.episodeRepo = newFakeEpisodeRepo()
	h.itemRepo.items[fanoutSeriesID] = &models.MediaItem{
		ContentID:               fanoutSeriesID,
		Type:                    "series",
		Title:                   "Heat",
		TmdbID:                  "100",
		TvdbID:                  "200",
		Status:                  "matched",
		DefaultMetadataLanguage: "en",
	}
	return h
}
