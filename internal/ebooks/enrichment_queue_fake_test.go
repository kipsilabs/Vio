package ebooks

import (
	"context"
	"sync"
	"testing"
	"time"
)

var _ = testing.Short

type fakeEnrichmentQueue struct {
	mu                        sync.Mutex
	jobs                      []EnrichmentJob
	claimCalls                int
	claimLimit                int
	leaseDuration             time.Duration
	claimScope                EnrichmentScope
	remaining                 int
	hasReady                  bool
	readyCountCalls           int
	hasReadyCalls             int
	completed                 map[string]EnrichmentOutcome
	failed                    map[string]EnrichmentErrorClass
	retryAfter                map[string]time.Duration
	released                  []string
	discarded                 []string
	transitionedJobs          map[string]EnrichmentJob
	claimCheckCalls           int
	claimCheckErr             error
	failErr                   error
	releaseSawCanceledContext bool
	completeCancel            context.CancelFunc
	completeErr               error
}

func (f *fakeEnrichmentQueue) ClaimBatch(_ context.Context, scope EnrichmentScope, limit int, leaseDuration time.Duration) ([]EnrichmentJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCalls++
	f.claimLimit = limit
	f.leaseDuration = leaseDuration
	f.claimScope = scope
	return append([]EnrichmentJob(nil), f.jobs...), nil
}

func (f *fakeEnrichmentQueue) ReadyCount(_ context.Context, _ EnrichmentScope) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readyCountCalls++
	return f.remaining, nil
}

func (f *fakeEnrichmentQueue) HasReady(_ context.Context, _ EnrichmentScope) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hasReadyCalls++
	return f.hasReady, nil
}

func (f *fakeEnrichmentQueue) Complete(_ context.Context, job EnrichmentJob, outcome EnrichmentOutcome, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.completed == nil {
		f.completed = make(map[string]EnrichmentOutcome)
	}
	f.completed[job.ContentID] = outcome
	f.recordTransition(job)
	if f.completeCancel != nil {
		f.completeCancel()
	}
	return f.completeErr
}

func (f *fakeEnrichmentQueue) Fail(_ context.Context, job EnrichmentJob, errorClass EnrichmentErrorClass, _ string, retryAfter time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed == nil {
		f.failed = make(map[string]EnrichmentErrorClass)
	}
	if f.retryAfter == nil {
		f.retryAfter = make(map[string]time.Duration)
	}
	f.failed[job.ContentID] = errorClass
	f.retryAfter[job.ContentID] = retryAfter
	f.recordTransition(job)
	return f.failErr
}

func (f *fakeEnrichmentQueue) Release(ctx context.Context, job EnrichmentJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseSawCanceledContext = f.releaseSawCanceledContext || ctx.Err() != nil
	f.released = append(f.released, job.ContentID)
	f.recordTransition(job)
	return nil
}

func (f *fakeEnrichmentQueue) Discard(_ context.Context, job EnrichmentJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discarded = append(f.discarded, job.ContentID)
	f.recordTransition(job)
	return nil
}

func (f *fakeEnrichmentQueue) CheckClaim(_ context.Context, job EnrichmentJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCheckCalls++
	f.recordTransition(job)
	return f.claimCheckErr
}

func (f *fakeEnrichmentQueue) recordTransition(job EnrichmentJob) {
	if f.transitionedJobs == nil {
		f.transitionedJobs = make(map[string]EnrichmentJob)
	}
	f.transitionedJobs[job.ContentID] = job
}

func newRunEnricher(queue *fakeEnrichmentQueue, workers int, items []enrichmentItemRow, enrich func(context.Context, enrichmentItemRow) (EnrichmentOutcome, error)) *Enricher {
	return &Enricher{
		queue:     queue,
		batchSize: len(queue.jobs),
		workers:   workers,
		loadClaimedItemsFn: func(context.Context, []EnrichmentJob) ([]enrichmentItemRow, error) {
			return items, nil
		},
		enrichClaimedItemFn: enrich,
	}
}
