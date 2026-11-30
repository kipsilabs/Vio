package resolver

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// defaultMaxConcurrentListings bounds how many provider stream listings one
// process runs at once. The provider is a single indexer-backed addon: a
// measured burst of ~20 concurrent listings saturated it and turned 0.5-3.2s
// sequential answers into 10.4s at 6 concurrent, which then timed out and
// answered empty. Four keeps a start plus its failover headroom below the
// observed knee; it is a Config field only so tests can shrink the bound, and
// deliberately not an admin setting until an operator needs to tune it.
const (
	defaultMaxConcurrentListings = 4
	maxConcurrentListingsLimit   = 16
)

// startPathListingContextKey marks a context whose listing is on a playback
// start or byte-serve critical path. Those listings may use the whole bound;
// discovery, page warm-up and recommendation sweeps are capped below it so
// they always leave slots for a start.
type startPathListingContextKey struct{}

// WithStartPathListing marks ctx as a playback critical-path listing. It is
// the seam the playback handlers use so the resolver does not need to know
// which caller is a start.
func WithStartPathListing(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, startPathListingContextKey{}, true)
}

// IsStartPathListing reports whether ctx was marked by WithStartPathListing.
func IsStartPathListing(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	start, _ := ctx.Value(startPathListingContextKey{}).(bool)
	return start
}

// listingWaiter is one blocked caller. ready is closed when the waiter is
// granted a slot; at most one close happens per waiter (the grant removes it
// from the queue first).
type listingWaiter struct {
	start bool
	ready chan struct{}
}

// providerListingLimiter is a priority-aware concurrency limiter with two
// budgets:
//
//   - maxTotal caps every listing, start or sweep, so provider load has one
//     global ceiling;
//   - maxSweep caps non-start listings below maxTotal, reserving the
//     difference for start-path listings. A start queues only when the global
//     bound is full (so maxTotal-maxSweep starts already hold slots); the
//     sweep budget cannot fill the bound on its own, and dispatchLocked grants
//     start waiters first, so a queued sweep cannot overtake a start.
//
// Waiters are granted start-first. A sweep caller queues when saturated (its
// provider work is still wanted, just later); the stale-grace background
// refresh uses the non-blocking tryAcquire and sheds instead.
type providerListingLimiter struct {
	mu sync.Mutex

	maxTotal int
	maxSweep int

	active      int
	activeSweep int
	waiters     []*listingWaiter
}

// listingPermit is one held slot. release is safe on a nil permit so a caller
// can defer it unconditionally.
type listingPermit struct {
	limiter *providerListingLimiter
	start   bool
}

func (p *listingPermit) release() {
	if p == nil || p.limiter == nil {
		return
	}
	p.limiter.release(p.start)
}

func newProviderListingLimiter(maxTotal int) *providerListingLimiter {
	if maxTotal <= 0 {
		maxTotal = defaultMaxConcurrentListings
	}
	if maxTotal > maxConcurrentListingsLimit {
		maxTotal = maxConcurrentListingsLimit
	}
	// Half the bound is reserved for starts. A one-slot bound has no room to
	// reserve, so the sweep budget collapses to the whole bound rather than
	// refusing all discovery.
	maxSweep := maxTotal / 2
	if maxSweep < 1 {
		maxSweep = 1
	}
	if maxSweep > maxTotal {
		maxSweep = maxTotal
	}
	return &providerListingLimiter{maxTotal: maxTotal, maxSweep: maxSweep}
}

// grantLocked hands out a slot when the class budget allows it. Callers hold
// the limiter mutex.
func (l *providerListingLimiter) grantLocked(start bool) bool {
	if l.active >= l.maxTotal {
		return false
	}
	if !start && l.activeSweep >= l.maxSweep {
		return false
	}
	l.active++
	if !start {
		l.activeSweep++
	}
	return true
}

// tryAcquire takes a slot when one is free right now and reports whether it
// did. It never blocks and never queues the caller.
func (l *providerListingLimiter) tryAcquire(start bool) (*listingPermit, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.grantLocked(start) {
		return nil, false
	}
	return &listingPermit{limiter: l, start: start}, true
}

// acquire waits for a slot, bounded by ctx, and takes it. A canceled wait
// returns ctx's error and leaves no slot held.
func (l *providerListingLimiter) acquire(ctx context.Context, start bool) (*listingPermit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.mu.Lock()
	if l.grantLocked(start) {
		l.mu.Unlock()
		return &listingPermit{limiter: l, start: start}, nil
	}
	waiter := &listingWaiter{start: start, ready: make(chan struct{})}
	l.waiters = append(l.waiters, waiter)
	l.mu.Unlock()

	select {
	case <-waiter.ready:
		// The grant can race the caller's deadline. A caller that is already
		// done never uses the slot, so hand it straight back.
		if err := ctx.Err(); err != nil {
			l.release(start)
			return nil, err
		}
		return &listingPermit{limiter: l, start: start}, nil
	case <-ctx.Done():
		l.mu.Lock()
		if l.removeWaiterLocked(waiter) {
			l.mu.Unlock()
			return nil, ctx.Err()
		}
		l.mu.Unlock()
		// The dispatcher granted the waiter between the select deciding and
		// this lock; give the unused slot back.
		l.release(start)
		return nil, ctx.Err()
	}
}

func (l *providerListingLimiter) removeWaiterLocked(target *listingWaiter) bool {
	for i, waiter := range l.waiters {
		if waiter == target {
			l.waiters = append(l.waiters[:i], l.waiters[i+1:]...)
			return true
		}
	}
	return false
}

func (l *providerListingLimiter) release(start bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active > 0 {
		l.active--
	}
	if !start && l.activeSweep > 0 {
		l.activeSweep--
	}
	l.dispatchLocked()
}

// dispatchLocked grants newly free slots start-first. Two passes keep start
// waiters ahead of sweep waiters while preserving arrival order inside each
// class.
func (l *providerListingLimiter) dispatchLocked() {
	if len(l.waiters) == 0 {
		return
	}
	granted := make([]*listingWaiter, 0, len(l.waiters))
	pending := make([]*listingWaiter, 0, len(l.waiters))
	for _, waiter := range l.waiters {
		if waiter.start && l.grantLocked(true) {
			granted = append(granted, waiter)
			continue
		}
		pending = append(pending, waiter)
	}
	remaining := make([]*listingWaiter, 0, len(pending))
	for _, waiter := range pending {
		if !waiter.start && l.grantLocked(false) {
			granted = append(granted, waiter)
			continue
		}
		remaining = append(remaining, waiter)
	}
	l.waiters = remaining
	for _, waiter := range granted {
		close(waiter.ready)
	}
}

// acquireListing takes a provider-listing slot for this resolver. A wait that
// ends without a slot (the caller's listing budget or context expired) is a
// listing the provider never answered, so it is reported as the retryable
// provider-unavailable condition rather than as an empty answer. A caller that
// was canceled is not the provider's state, so its bare cancellation passes
// through.
func (r *Resolver) acquireListing(ctx context.Context, start bool) (*listingPermit, error) {
	permit, err := r.listings.acquire(ctx, start)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: provider listing capacity wait did not finish: %w", ErrProviderUnavailable, err)
	}
	return permit, nil
}
