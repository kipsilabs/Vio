package scanner

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	"github.com/Silo-Server/silo-server/internal/fspath"
)

// Directory listings dominate a walk on a network mount: each one is a round
// trip, and the sequential depth-first walk waits for every round trip before
// it starts the next one. walkPrefetch lists directories ahead of the walk in
// a small worker pool and hands the walk the listing it already has.
//
// The walk itself stays sequential: same directories, same entries, same
// order, so the collected paths do not depend on scheduling. A directory the
// prefetch has not reached is listed by the walk as before, and a listing that
// failed stays a walk failure when the walk asks for it.
type walkPrefetch struct {
	readDir func(string) ([]os.DirEntry, error)

	queue chan string
	wg    sync.WaitGroup

	mu      sync.Mutex
	entries map[string][]os.DirEntry
	errs    map[string]error
	closed  bool
}

// walkPrefetchWorkers bounds how many directory listings run at once, and
// walkPrefetchQueue how many directories may wait to be listed. Beyond that
// the walk lists directories itself, so a huge tree bounds neither memory nor
// open work.
const (
	walkPrefetchWorkers = 8
	walkPrefetchQueue   = 512
)

// walkPrefetchEnabled lets a test walk the same tree sequentially, so the
// prefetch can be held to producing exactly the sequential result.
var walkPrefetchEnabled = true

// newWalkPrefetch starts the pool on roots and any real directory it lists
// under them. A nil context lists nothing.
func newWalkPrefetch(ctx context.Context, roots []string, readDir func(string) ([]os.DirEntry, error)) *walkPrefetch {
	p := &walkPrefetch{
		readDir: readDir,
		queue:   make(chan string, walkPrefetchQueue),
		entries: make(map[string][]os.DirEntry),
		errs:    make(map[string]error),
	}
	for range walkPrefetchWorkers {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for dir := range p.queue {
				if ctx != nil {
					if err := ctx.Err(); err != nil {
						return
					}
				}
				p.load(dir)
			}
		}()
	}
	for _, root := range roots {
		p.enqueue(root)
	}
	return p
}

// Close stops the pool and waits for the listings in flight.
func (p *walkPrefetch) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.queue)
	p.mu.Unlock()
	p.wg.Wait()
}

// enqueue offers dir to the pool without blocking; a full queue means the walk
// will list it itself.
func (p *walkPrefetch) enqueue(dir string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	select {
	case p.queue <- dir:
	default:
	}
}

// read returns dir's listing from the pool, or lists it now and remembers it.
func (p *walkPrefetch) read(dir string) ([]os.DirEntry, error) {
	if p == nil {
		return fspath.ReadDir(dir)
	}
	p.mu.Lock()
	entries, ok := p.entries[dir]
	err, failed := p.errs[dir]
	p.mu.Unlock()
	if ok || failed {
		return entries, err
	}
	// The pool has not reached this directory yet; list it here so the walk
	// keeps its order and its failure semantics.
	entries, err = p.readDir(dir)
	p.mu.Lock()
	if _, ok := p.entries[dir]; !ok {
		if err != nil {
			p.errs[dir] = err
		} else {
			p.entries[dir] = entries
		}
	}
	p.mu.Unlock()
	if err == nil {
		p.enqueueChildren(dir, entries)
	}
	return entries, err
}

// load lists dir for the pool and queues the real child directories. Symlinks
// are left to the walk, which resolves them with the ignore rules in hand.
func (p *walkPrefetch) load(dir string) {
	entries, err := p.readDir(dir)
	p.mu.Lock()
	if _, ok := p.entries[dir]; !ok && err == nil {
		p.entries[dir] = entries
	}
	p.mu.Unlock()
	if err == nil {
		p.enqueueChildren(dir, entries)
	}
}

// enqueueChildren offers each real subdirectory of dir's listing.
func (p *walkPrefetch) enqueueChildren(dir string, entries []os.DirEntry) {
	for _, entry := range entries {
		if entry.IsDir() {
			p.enqueue(filepath.Join(dir, entry.Name()))
		}
	}
}
