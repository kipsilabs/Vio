package handlers

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/remotestream"
)

// virtualRelayPinMaxEntries bounds the per-session relay registrations kept for
// virtual subtitle extraction. Live sessions are the only holders, and a very
// large deployment can run thousands; past the cap the oldest pin is dropped,
// which costs the next subtitle request one fresh resolve, never correctness.
const virtualRelayPinMaxEntries = 256

// sessionVirtualBindingReader is the session-manager surface a pin attach reads.
// A manager without it (a minimal test manager) falls back to the per-request
// resolve.
type sessionVirtualBindingReader interface {
	VirtualSourceBinding(sessionID string) (playback.VirtualSourceBindingSnapshot, error)
}

// virtualRelayPin holds one relay registration for a session's virtual
// candidate binding. Every request that reads the same binding through the
// relay reuses this URL, so the embedded-subtitle index cache ({path,size,mtime})
// hits by construction and the provider is opened once per binding generation
// instead of once per subtitle click.
//
// refs is atomic and covers the holder plus every in-flight attach. The relay
// cleanup runs only when the last reference goes, so session teardown cannot
// kill an extraction that is already reading the source.
type virtualRelayPin struct {
	url     string
	cleanup func()
	// binding is the candidate-binding identity the URL was resolved for. It is
	// compared against the live binding on every attach (see
	// virtualRelayPinUsable); a rotated plan must never read the old release's
	// bytes.
	binding playback.VirtualSourceBindingSnapshot
	refs    atomic.Int64
	added   time.Time
	// stopWatch releases the transport-stop watch and unblocks its goroutine.
	// It is set before the pin is published and is safe to call more than once.
	stopWatch func()
}

// virtualRelayPinLoad is the single-flight record for a session whose pin is
// being resolved. Concurrent attaches wait on done instead of opening the
// provider in parallel.
type virtualRelayPinLoad struct {
	done chan struct{}
	ok   bool
}

// virtualRelayPinRegistry mirrors the cacheWaiters registry style: a
// mutex-guarded map keyed by playback session.
type virtualRelayPinRegistry struct {
	mu      sync.Mutex
	pins    map[string]*virtualRelayPin
	loading map[string]*virtualRelayPinLoad
}

// attachSessionRelayPin returns a reusable relay URL for this session's live
// virtual binding and a release for this attach. It returns false when the
// session has no readable virtual binding, the relay is unavailable, the live
// binding moved away from the stored pin, or the stored registration is no
// longer live; the caller then takes today's per-request resolve.
func (h *StreamHandler) attachSessionRelayPin(ctx context.Context, session *playback.Session) (string, func(), bool) {
	if h == nil || session == nil || session.ID == "" || h.RemoteStreamRelay == nil || !hasVirtualMediaResolver(h) {
		return "", nil, false
	}
	reader, ok := h.sessionMgr.(sessionVirtualBindingReader)
	if !ok {
		return "", nil, false
	}
	live, err := reader.VirtualSourceBinding(session.ID)
	if err != nil || strings.TrimSpace(live.VirtualURI) == "" {
		return "", nil, false
	}

	for {
		h.virtualRelayPins.mu.Lock()
		if pin := h.virtualRelayPins.pins[session.ID]; pin != nil {
			if h.virtualRelayPinUsable(pin, live) {
				pin.refs.Add(1)
				h.virtualRelayPins.mu.Unlock()
				return pin.url, pin.releaser(), true
			}
			// A generation, candidate, owner, or effective-row move, an expired
			// or evicted registration, or an upstream auth rejection: drop the
			// pin and resolve the current binding. A dead token is never re-pinned.
			delete(h.virtualRelayPins.pins, session.ID)
			h.virtualRelayPins.mu.Unlock()
			pin.dropHolder()
			continue
		}
		if load := h.virtualRelayPins.loading[session.ID]; load != nil {
			h.virtualRelayPins.mu.Unlock()
			select {
			case <-load.done:
				if !load.ok {
					// The leader's resolve failed. Falling back here matches a
					// pin miss: the caller takes today's path and may answer 502.
					return "", nil, false
				}
			case <-ctx.Done():
				return "", nil, false
			}
			continue
		}
		load := &virtualRelayPinLoad{done: make(chan struct{})}
		if h.virtualRelayPins.loading == nil {
			h.virtualRelayPins.loading = make(map[string]*virtualRelayPinLoad)
		}
		h.virtualRelayPins.loading[session.ID] = load
		h.virtualRelayPins.mu.Unlock()

		url, cleanup, binding, resolved := h.resolveSessionRelayPin(ctx, session, reader, live)

		var pin *virtualRelayPin
		startWatch := func() {}
		var evicted []*virtualRelayPin
		if resolved {
			pin = &virtualRelayPin{
				url:       url,
				cleanup:   cleanup,
				binding:   binding,
				added:     time.Now(),
				stopWatch: func() {},
			}
			// The holder plus this attach.
			pin.refs.Store(2)
			startWatch = h.armSessionRelayPinWatch(session.ID, pin)
		}

		h.virtualRelayPins.mu.Lock()
		delete(h.virtualRelayPins.loading, session.ID)
		load.ok = resolved
		close(load.done)
		if resolved {
			evicted = h.virtualRelayPins.evictOverCapLocked()
			if prior := h.virtualRelayPins.pins[session.ID]; prior != nil {
				delete(h.virtualRelayPins.pins, session.ID)
				evicted = append(evicted, prior)
			}
			if h.virtualRelayPins.pins == nil {
				h.virtualRelayPins.pins = make(map[string]*virtualRelayPin)
			}
			h.virtualRelayPins.pins[session.ID] = pin
		}
		h.virtualRelayPins.mu.Unlock()

		for _, old := range evicted {
			old.dropHolder()
		}
		if !resolved {
			return "", nil, false
		}
		// Publish the pin before starting the watcher: a session that stops in
		// between finds the pin in the map and removes it.
		startWatch()
		return pin.url, pin.releaser(), true
	}
}

// resolveSessionRelayPin resolves the live binding through the existing
// per-request path and confirms the binding did not move while the provider
// call was in flight. A move means this URL describes a superseded release, so
// it is released and the caller falls back rather than pinning it.
func (h *StreamHandler) resolveSessionRelayPin(
	ctx context.Context,
	session *playback.Session,
	reader sessionVirtualBindingReader,
	live playback.VirtualSourceBindingSnapshot,
) (string, func(), playback.VirtualSourceBindingSnapshot, bool) {
	row := &models.MediaFile{
		ID:                         live.EffectiveMediaFileID,
		FilePath:                   live.VirtualURI,
		VirtualOwnerInstallationID: live.OwnerInstallationID,
	}
	resolved, cleanup, err := h.resolveVirtualInputURI(ctx, row, session.UserID, session.ProfileID, false)
	if err != nil || cleanup == nil || strings.TrimSpace(resolved.URL) == "" {
		if cleanup != nil {
			cleanup()
		}
		return "", nil, playback.VirtualSourceBindingSnapshot{}, false
	}
	after, err := reader.VirtualSourceBinding(session.ID)
	if err != nil ||
		!sessionRelayPinBindingEqual(live, after) ||
		h.RemoteStreamRelay.RegistrationStatus(resolved.URL) != remotestream.RegistrationLive {
		cleanup()
		return "", nil, playback.VirtualSourceBindingSnapshot{}, false
	}
	return resolved.URL, cleanup, after, true
}

// virtualRelayPinUsable is the read fence: the pin may serve only while the
// session's live binding is the one it was resolved for and the relay
// registration is still live. Expiry, LRU eviction, a closed relay, and an
// upstream 401/403 all report non-live and drop the pin.
func (h *StreamHandler) virtualRelayPinUsable(pin *virtualRelayPin, live playback.VirtualSourceBindingSnapshot) bool {
	if pin == nil || pin.cleanup == nil {
		return false
	}
	if pin.binding.Generation != live.Generation {
		return false
	}
	if strings.TrimSpace(pin.binding.VirtualURI) != strings.TrimSpace(live.VirtualURI) {
		return false
	}
	if pin.binding.OwnerInstallationID != live.OwnerInstallationID {
		return false
	}
	if pin.binding.EffectiveMediaFileID > 0 && pin.binding.EffectiveMediaFileID != live.EffectiveMediaFileID {
		return false
	}
	return h.RemoteStreamRelay.RegistrationStatus(pin.url) == remotestream.RegistrationLive
}

func sessionRelayPinBindingEqual(a, b playback.VirtualSourceBindingSnapshot) bool {
	return a.Generation == b.Generation &&
		strings.TrimSpace(a.VirtualURI) == strings.TrimSpace(b.VirtualURI) &&
		a.OwnerInstallationID == b.OwnerInstallationID &&
		a.EffectiveMediaFileID == b.EffectiveMediaFileID
}

// releaser returns an idempotent release for one in-flight attach.
func (p *virtualRelayPin) releaser() func() {
	var once sync.Once
	return func() {
		once.Do(func() { p.release() })
	}
}

func (p *virtualRelayPin) release() {
	if p == nil {
		return
	}
	if p.refs.Add(-1) == 0 && p.cleanup != nil {
		p.cleanup()
	}
}

// dropHolder drops the registry's own reference. An in-flight attach keeps the
// registration alive until it releases, so teardown does not cut a read short.
func (p *virtualRelayPin) dropHolder() {
	if p == nil {
		return
	}
	if p.stopWatch != nil {
		p.stopWatch()
	}
	p.release()
}

// dropSessionRelayPin removes a pin if it is still the one the caller owns.
func (h *StreamHandler) dropSessionRelayPin(sessionID string, pin *virtualRelayPin) {
	if h == nil || pin == nil {
		return
	}
	h.virtualRelayPins.mu.Lock()
	current := h.virtualRelayPins.pins[sessionID]
	if current != pin {
		h.virtualRelayPins.mu.Unlock()
		return
	}
	delete(h.virtualRelayPins.pins, sessionID)
	h.virtualRelayPins.mu.Unlock()
	pin.dropHolder()
}

// armSessionRelayPinWatch registers the pin's holder release against the
// session's terminal transport stop. It must run before the pin is published;
// the returned start function launches the watcher once the pin is in the map.
func (h *StreamHandler) armSessionRelayPinWatch(sessionID string, pin *virtualRelayPin) func() {
	watcher, ok := h.sessionMgr.(transportStopWatcher)
	if !ok {
		return func() {}
	}
	stop, release := watcher.WatchTransportStop(sessionID)
	if stop == nil {
		release()
		return func() {}
	}
	quit := make(chan struct{})
	var once sync.Once
	pin.stopWatch = func() {
		once.Do(func() {
			close(quit)
			release()
		})
	}
	return func() {
		go func() {
			defer pin.stopWatch()
			select {
			case <-stop:
				h.dropSessionRelayPin(sessionID, pin)
			case <-quit:
			}
		}()
	}
}

// evictOverCapLocked drops the oldest pins until the new entry fits. Caller
// holds the registry mutex; the returned pins lose their holder reference
// outside the lock.
func (r *virtualRelayPinRegistry) evictOverCapLocked() []*virtualRelayPin {
	var evicted []*virtualRelayPin
	for len(r.pins) >= virtualRelayPinMaxEntries {
		oldestID := ""
		var oldest time.Time
		for sessionID, pin := range r.pins {
			if oldestID == "" || pin.added.Before(oldest) {
				oldestID, oldest = sessionID, pin.added
			}
		}
		if oldestID == "" {
			break
		}
		evicted = append(evicted, r.pins[oldestID])
		delete(r.pins, oldestID)
	}
	return evicted
}
