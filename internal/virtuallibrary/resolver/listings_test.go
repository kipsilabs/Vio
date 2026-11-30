package resolver

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// trackMax records a concurrent value and its high-water mark.
type trackMax struct {
	current atomic.Int32
	peak    atomic.Int32
}

func (t *trackMax) enter() int32 {
	n := t.current.Add(1)
	for {
		peak := t.peak.Load()
		if n <= peak || t.peak.CompareAndSwap(peak, n) {
			return n
		}
	}
}

func (t *trackMax) leave() { t.current.Add(-1) }

// TestQueuedListingWaiterCancellationGrantsNoSlot pins the cancel-before-grant
// branch of acquire: a waiter canceled while queued is removed, receives its
// bare cancellation, and leaves no slot behind.
func TestQueuedListingWaiterCancellationGrantsNoSlot(t *testing.T) {
	l := newProviderListingLimiter(1)
	held, ok := l.tryAcquire(false)
	if !ok {
		t.Fatal("could not occupy the only listing slot")
	}

	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		permit *listingPermit
		err    error
	}
	done := make(chan result, 1)
	go func() {
		permit, err := l.acquire(ctx, false)
		done <- result{permit: permit, err: err}
	}()
	waitFor(t, 2*time.Second, "the waiter to queue", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.waiters) == 1
	})

	cancel()

	select {
	case got := <-done:
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("acquire error = %v, want the bare context cancellation", got.err)
		}
		if got.permit != nil {
			t.Fatalf("acquire = %+v, want no permit for a canceled waiter", got.permit)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled waiter did not return")
	}

	l.mu.Lock()
	waiters, active, activeSweep := len(l.waiters), l.active, l.activeSweep
	l.mu.Unlock()
	if waiters != 0 {
		t.Fatalf("queued waiters = %d, want the canceled waiter removed", waiters)
	}
	if active != 1 || activeSweep != 1 {
		t.Fatalf("active=%d activeSweep=%d, want only the held slot", active, activeSweep)
	}

	held.release()
	l.mu.Lock()
	active, activeSweep = l.active, l.activeSweep
	l.mu.Unlock()
	if active != 0 || activeSweep != 0 {
		t.Fatalf("after release active=%d activeSweep=%d, want no leaked slot", active, activeSweep)
	}
}

// TestCancelledWaiterLeavesNoSlotAcrossGrantRace exercises the other side of
// the cancel/grant race: the dispatcher may grant the waiter between the select
// observing ctx.Done and acquire re-taking the lock. The cancel happens before
// the release, so whichever branch wins the acquire must return the bare
// cancellation and return the slot exactly once, leaving nothing active or
// queued.
func TestCancelledWaiterLeavesNoSlotAcrossGrantRace(t *testing.T) {
	for i := 0; i < 200; i++ {
		l := newProviderListingLimiter(1)
		held, ok := l.tryAcquire(false)
		if !ok {
			t.Fatalf("iteration %d: could not occupy the only listing slot", i)
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			permit, err := l.acquire(ctx, false)
			if err == nil {
				permit.release()
			}
			done <- err
		}()
		waitFor(t, 2*time.Second, "the waiter to queue", func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return len(l.waiters) == 1
		})

		// Cancel first, then free the slot. If the dispatcher grants the
		// already-canceled waiter, acquire's ready branch must hand the slot
		// back; otherwise the ctx.Done branch removes it.
		cancel()
		held.release()

		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("iteration %d: acquire error = %v, want context.Canceled", i, err)
		}

		l.mu.Lock()
		waiters, active, activeSweep := len(l.waiters), l.active, l.activeSweep
		l.mu.Unlock()
		if waiters != 0 || active != 0 || activeSweep != 0 {
			t.Fatalf("iteration %d: waiters=%d active=%d activeSweep=%d, want no grant or leak", i, waiters, active, activeSweep)
		}
	}
}

// TestConcurrentSweepListingsStayWithinBound pins the measured incident's
// fix: a burst of discovery listings is capped below the global bound, so the
// provider never sees the ~20-request fan-out that turned 0.5-3.2 s answers
// into 10.4 s timeouts. The default bound is 4, so sweeps get 2.
func TestConcurrentSweepListingsStayWithinBound(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var inFlight trackMax

	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		inFlight.enter()
		defer inFlight.leave()
		select {
		case <-release:
		case <-r.Context().Done():
		}
		writeStreams(w, []StreamCandidate{{URL: "https://cdn.example/one.mkv", Name: "One.Release.1080p"}})
	})
	cfg := testConfig(p)
	cfg.MaxConcurrentListings = 4
	r := New(cfg)

	const callers = 10
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, _, err := r.GetCandidates(context.Background(), "virtual://movie/tt"+string(rune('A'+i)))
			errs <- err
		}(i)
	}

	waitFor(t, 2*time.Second, "the sweep budget to fill", func() bool { return p.requests() == 2 })
	releaseOnce.Do(func() { close(release) })
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("listings after release failed: %v", err)
		}
	}
	if peak := inFlight.peak.Load(); peak > 2 {
		t.Fatalf("peak concurrent sweep listings = %d, want <= 2", peak)
	}
}

// TestStartPathListingIsNotQueuedBehindSaturatedSweeps is the priority
// guarantee: with every sweep slot held by blocked background listings, a
// start-path listing still gets a provider slot and answers, because the
// remaining part of the global bound is reserved for it.
func TestStartPathListingIsNotQueuedBehindSaturatedSweeps(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var inFlight trackMax
	var backgroundBlocked atomic.Int32

	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "ttstart") {
			inFlight.enter()
			defer inFlight.leave()
			writeStreams(w, []StreamCandidate{{URL: "https://cdn.example/start.mkv", Name: "Start.Release.1080p"}})
			return
		}
		backgroundBlocked.Add(1)
		inFlight.enter()
		defer inFlight.leave()
		select {
		case <-release:
		case <-r.Context().Done():
		}
		writeStreams(w, []StreamCandidate{{URL: "https://cdn.example/sweep.mkv", Name: "Sweep.Release.1080p"}})
	})
	cfg := testConfig(p)
	cfg.MaxConcurrentListings = 4
	r := New(cfg)

	// Saturate the sweep budget with listings that never answer.
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, _, _ = r.GetCandidates(context.Background(), "virtual://movie/ttsweep"+string(rune('A'+i)))
		}(i)
	}
	waitFor(t, 2*time.Second, "the sweep budget to saturate", func() bool { return backgroundBlocked.Load() == 2 })

	startCtx := WithStartPathListing(context.Background())
	started := make(chan error, 1)
	go func() {
		_, _, _, err := r.GetCandidates(startCtx, "virtual://movie/ttstart")
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("start-path listing failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("start-path listing was queued behind saturated background sweeps")
	}
	if got := backgroundBlocked.Load(); got != 2 {
		t.Fatalf("background listings still blocked = %d, want 2", got)
	}
	releaseOnce.Do(func() { close(release) })
	wg.Wait()
}

// TestStaleRefreshShedsAtTheListingBound pins the background behavior: when
// discovery already holds the sweep budget, a stale-grace refresh is dropped
// instead of queued, and the caller keeps the stale candidates it was served.
func TestStaleRefreshShedsAtTheListingBound(t *testing.T) {
	p := newCountingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		writeStreams(w, []StreamCandidate{{URL: "https://cdn.example/one.mkv", Name: "One.Release.1080p"}})
	})
	cfg := testConfig(p)
	cfg.MaxConcurrentListings = 4
	r := New(cfg)

	held := make([]*listingPermit, 0, 2)
	for i := 0; i < 2; i++ {
		permit, ok := r.listings.tryAcquire(false)
		if !ok {
			t.Fatalf("could not occupy sweep slot %d", i)
		}
		held = append(held, permit)
	}
	defer func() {
		for _, permit := range held {
			permit.release()
		}
	}()

	const path = "virtual://movie/ttstale"
	now := time.Now()
	r.cacheMu.Lock()
	if r.cache == nil {
		r.cache = make(map[string]candidateCacheEntry)
	}
	r.cache["movie|ttstale"] = candidateCacheEntry{
		candidates: []StreamCandidate{{URL: "https://cdn.example/stale.mkv", Name: "Stale.Release.1080p"}},
		expiresAt:  now.Add(-time.Minute),
		fetchedAt:  now.Add(-11 * time.Minute),
		lastAccess: now,
	}
	r.cacheMu.Unlock()

	candidates, _, _, err := r.GetCandidates(context.Background(), path)
	if err != nil {
		t.Fatalf("stale serve failed: %v", err)
	}
	if len(candidates) != 1 {
		t.Fatalf("stale candidates = %d, want the cached answer", len(candidates))
	}
	// The shed is synchronous: startRefreshLocked declines the permit before it
	// registers a flight, so no refresh can be in flight and no provider
	// request can be on the wire.
	r.cacheMu.Lock()
	inflight := len(r.refreshes)
	r.cacheMu.Unlock()
	if inflight != 0 {
		t.Fatalf("background refreshes in flight = %d, want the saturated refresh shed", inflight)
	}
	if got := p.requests(); got != 0 {
		t.Fatalf("provider requests = %d, want the saturated refresh shed", got)
	}
}
