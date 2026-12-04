package altmount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NativeReleaseState is a release's streamability as AltMount's native
// queue/health API reports it. The SABnzbd-compatible history/queue Vio also
// reads maps only a subset of AltMount's statuses; the native API carries the
// rest (waiting_repair, fallback, corrupted, repair_triggered, degraded).
type NativeReleaseState string

const (
	NativeStreamable   NativeReleaseState = "streamable"
	NativeNotReady     NativeReleaseState = "not_ready"
	NativeUnstreamable NativeReleaseState = "unstreamable"
)

const (
	nativeStatusLimit  = 10000
	nativeStatusBudget = 10 * time.Second
)

// AltMount's native queue statuses, shared with the SABnzbd queue parser so a
// terminal status has one spelling in the package.
const (
	altmountStatusCompleted     = "completed"
	altmountStatusFailed        = "failed"
	altmountStatusPending       = "pending"
	altmountStatusProcessing    = "processing"
	altmountStatusWaitingRepair = "waiting_repair"
	altmountStatusFallback      = "fallback"
)

// nativeReleaseHashSuffix matches the trailing result hash AltMount appends to
// a release directory or NZB name.
var nativeReleaseHashSuffix = regexp.MustCompile(`-[0-9a-f]{8,}$`)

// nativeStatusClient caches the native queue/health verdicts. It is refreshed
// with the same cycle as the SABnzbd snapshot, never on the playback path, so
// a provider outage leaves the previous verdicts in place (fail open).
type nativeStatusClient struct {
	client    *http.Client
	mu        sync.Mutex
	verdicts  map[string]NativeReleaseState
	lastFetch time.Time
	lastErr   error
}

// hasVerdicts reports whether the native snapshot currently carries any
// verdict, so the classifier's empty-SABnzbd early return still consults it.
func (n *nativeStatusClient) hasVerdicts() bool {
	if n == nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.verdicts) > 0
}

func (n *nativeStatusClient) verdict(releaseName string) (NativeReleaseState, bool) {
	if n == nil {
		return "", false
	}
	key := releaseNameKey(releaseName)
	if key == "" {
		return "", false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	state, ok := n.verdicts[key]
	return state, ok
}

type nativeStatusItem struct {
	Status         string `json:"status"`
	NZBDisplayName string `json:"nzb_display_name"`
	NZBPath        string `json:"nzb_path"`
	TargetPath     string `json:"target_path"`
	FilePath       string `json:"file_path"`
	LibraryPath    string `json:"library_path"`
	SourceNZBPath  string `json:"source_nzb_path"`
}

type nativeStatusResponse struct {
	Data []nativeStatusItem `json:"data"`
}

// refresh fetches the native queue and health lists and replaces the verdict
// map. A failed fetch keeps the previous map and reports the error to the
// caller for logging; one list succeeding is enough to update.
func (n *nativeStatusClient) refresh(ctx context.Context, baseURL, apiKey string) error {
	if n == nil {
		return nil
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil
	}
	limit := strconv.Itoa(nativeStatusLimit)
	queue, queueErr := n.fetch(ctx, base+"/api/queue?limit="+limit, apiKey)
	health, healthErr := n.fetch(ctx, base+"/api/health?limit="+limit, apiKey)
	if queueErr != nil && healthErr != nil {
		err := fmt.Errorf("AltMount native status unavailable: %w", errors.Join(queueErr, healthErr))
		n.mu.Lock()
		n.lastErr = err
		n.mu.Unlock()
		return err
	}
	verdicts := make(map[string]NativeReleaseState)
	for _, item := range queue {
		state := nativeQueueState(item.Status)
		if state == "" {
			continue
		}
		for _, key := range nativeQueueKeys(item) {
			mergeNativeState(verdicts, key, state)
		}
	}
	for _, item := range health {
		state := nativeHealthState(item.Status)
		if state == "" {
			continue
		}
		for _, key := range nativeHealthKeys(item) {
			mergeNativeState(verdicts, key, state)
		}
	}
	n.mu.Lock()
	n.verdicts = verdicts
	n.lastFetch = time.Now()
	n.lastErr = nil
	n.mu.Unlock()
	return nil
}

// stale reports whether the native verdicts need a refresh. A client that has
// never fetched is always stale, even when the persisted SABnzbd snapshot is
// still inside its interval: the native statuses are not persisted, so a
// restart would otherwise serve the whole interval with an empty native map.
func (n *nativeStatusClient) stale(maxAge time.Duration) bool {
	if n == nil {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lastFetch.IsZero() || maxAge <= 0 || time.Since(n.lastFetch) >= maxAge
}

func (n *nativeStatusClient) fetch(ctx context.Context, endpoint, apiKey string) ([]nativeStatusItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return nil, errors.New("AltMount native status request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("AltMount native status returned HTTP %d", resp.StatusCode)
	}
	var payload nativeStatusResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAltmountBodyBytes+1)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode AltMount native status: %w", err)
	}
	return payload.Data, nil
}

// nativeQueueState maps AltMount's native queue statuses. Failed, waiting
// repair and fallback are not streamable; pending and processing are not ready
// yet; completed is the one terminal streamable queue state.
func nativeQueueState(status string) NativeReleaseState {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case altmountStatusFailed, altmountStatusWaitingRepair, altmountStatusFallback:
		return NativeUnstreamable
	case altmountStatusPending, altmountStatusProcessing:
		return NativeNotReady
	case altmountStatusCompleted:
		return NativeStreamable
	}
	return ""
}

// nativeHealthState maps the native health statuses. Corrupted, repair
// triggered and degraded releases are not streamable; pending and checking are
// not ready; healthy is streamable.
func nativeHealthState(status string) NativeReleaseState {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "corrupted", "repair_triggered", "degraded":
		return NativeUnstreamable
	case "pending", "checking":
		return NativeNotReady
	case "healthy":
		return NativeStreamable
	}
	return ""
}

func mergeNativeState(verdicts map[string]NativeReleaseState, key string, state NativeReleaseState) {
	if key == "" {
		return
	}
	if nativeStateRank(state) > nativeStateRank(verdicts[key]) {
		verdicts[key] = state
	}
}

func nativeStateRank(state NativeReleaseState) int {
	switch state {
	case NativeUnstreamable:
		return 3
	case NativeNotReady:
		return 2
	case NativeStreamable:
		return 1
	default:
		return 0
	}
}

func nativeQueueKeys(item nativeStatusItem) []string {
	return nativeReleaseKeys(item.NZBDisplayName, item.TargetPath, item.NZBPath)
}

func nativeHealthKeys(item nativeStatusItem) []string {
	return nativeReleaseKeys(
		item.FilePath,
		item.LibraryPath,
		item.SourceNZBPath,
		path.Base(path.Dir(item.FilePath)),
		path.Base(path.Dir(item.LibraryPath)),
	)
}

// nativeReleaseKeys returns every normalized release identity an item exposes.
// Paths are reduced to their base name and their parent directory so a file
// inside a release directory still matches the release, and AltMount's trailing
// result hash is stripped from both so the release name remains.
func nativeReleaseKeys(values ...string) []string {
	seen := make(map[string]struct{}, len(values)*3)
	keys := make([]string, 0, len(values)*3)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		candidates := []string{value, path.Base(value), path.Base(path.Dir(value))}
		for _, candidate := range candidates {
			candidate = strings.TrimSuffix(candidate, ".nzbz")
			candidate = nativeReleaseHashSuffix.ReplaceAllString(candidate, "")
			key := releaseNameKey(candidate)
			if key == "" {
				continue
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			keys = append(keys, key)
		}
	}
	for _, value := range values {
		add(value)
	}
	return keys
}
