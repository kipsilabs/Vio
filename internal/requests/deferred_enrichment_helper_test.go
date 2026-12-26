package requests

import (
	"sync"
)

// deferredEnrichment collects deferred work so tests can run it deterministically.
type deferredEnrichment struct {
	mu   sync.Mutex
	runs []func()
}

func (d *deferredEnrichment) schedule(run func()) {
	d.mu.Lock()
	d.runs = append(d.runs, run)
	d.mu.Unlock()
}

func (d *deferredEnrichment) drain() {
	d.mu.Lock()
	runs := d.runs
	d.runs = nil
	d.mu.Unlock()
	for _, run := range runs {
		run()
	}
}

func (d *deferredEnrichment) pending() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.runs)
}
