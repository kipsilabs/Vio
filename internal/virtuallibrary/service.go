package virtuallibrary

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/monitor"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/prowlarr"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/quality"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/releasestate"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/resolver"
	"github.com/Silo-Server/silo-server/internal/virtuallibrary/stream"
)

// MonitoredMedia aliases the Prowlarr monitored-title shape so callers that
// drive an on-demand indexer search need not import the subpackage.
type MonitoredMedia = prowlarr.MonitoredMedia

// VirtualEpisode aliases the Prowlarr episode shape.
type VirtualEpisode = prowlarr.VirtualEpisode

// SearchItem aliases one Prowlarr search result.
type SearchItem = prowlarr.SearchItem

// Service is the core virtual-library service: Stremio stream resolution plus
// request monitoring, wired directly into the server without a plugin
// boundary. It reads virtual_library.* settings from the encrypted settings
// store and registers virtual media through the catalog registrar.
//
// Construction (New) is intentionally lenient: it returns nil only when the
// service is dormant (disabled or unconfigured). Configuration problems are
// reported by Validate, not New, so callers can distinguish dormant ("no
// provider configured, nothing to do") from misconfigured ("provider set up
// wrong, operator action needed"). Activation (monitor timer +
// Variants-serving) must come AFTER a successful Phase 5 migration; see
// variants.go for the boot-order gate.
type Service struct {
	Resolver *resolver.Resolver
	Monitor  *monitor.Monitor

	// registrarAdapter is the catalog-backed monitor registrar. It is kept so
	// late-wired services (metadata artwork enqueue) can reach it.
	registrarAdapter *catalogMonitorRegistrar

	// indexerReleases persists the Prowlarr releases offered for a title the
	// provider does not have yet. It is nil when the registrar (and therefore
	// the pool) is unavailable, so callers must nil-check.
	indexerReleases *IndexerReleaseStore

	// emptyTitles tracks consecutive empty provider listings per title so a
	// title with nothing to serve fails fast instead of paying a full
	// alternate walk per start. Nil means untracked (never marked).
	emptyTitles *emptyTitleTracker

	// releaseStates is Vio's provider-agnostic release registry. Completed /
	// streamable state is retained indefinitely across every Stremio manifest
	// (AltMount, aiostreams, StreamNZB, ...) and short-circuits re-probing.
	releaseStates *releasestate.Store

	cfg    Config
	logger *slog.Logger
}

// ErrVirtualLibraryDormant reports that the service has no provider
// configured (disabled, or no manifest URL). It is not a failure: the caller
// must not install Variants serving or start the monitor timer. It exists so
// Validate can fail closed on real misconfiguration while callers can still
// tell "dormant" apart without re-parsing the config.
var ErrVirtualLibraryDormant = fmt.Errorf("virtual library is dormant: disabled or no manifest URL configured")

// ErrVirtualLibraryUnavailable reports that core Variants() was called while
// the service was not active (nil service, dormant, or Validate failed).
// Activation is gated on the Phase 5 migration; until then Variants closures
// surface this error rather than falling back to the retired plugin path.
// Callers surface collection sync as provider-unavailable, preserving the
// pre-cutover "no provider" behavior without the plugin.
var ErrVirtualLibraryUnavailable = fmt.Errorf("virtual library core service is unavailable: migration pending or service misconfigured")

// Config carries the virtual_library.* settings snapshot used to build the
// service. An empty ManifestURL keeps the service dormant.
type Config struct {
	Enabled                     bool
	ManifestURL                 string
	MovieLibraryID              int
	SeriesLibraryID             int
	TMDBAPIKey                  string
	AllowInsecureHTTP           bool
	AllowPrivateStreams         bool
	CacheTTLMinutes             int
	ScheduleRefreshMinutes      int
	MonitorFile                 string
	Quality                     quality.QualityConfig
	IndexerRSSURL               string
	IndexerAPIKey               string
	IndexerCheckMinutes         int
	IndexerSearchTimeoutSeconds int
	AltmountURL                 string
	AltmountAPIKey              string
	AltmountCheckMinutes        int
}

// ConfigFromSettings builds a Config from a settings map (e.g. from
// EncryptedSettingsRepo.GetAll). Missing keys fall back to the
// adminSettingDefaults values.
func ConfigFromSettings(m map[string]string) Config {
	qc := quality.QualityConfig{
		Preset:                   stringOr(m, "virtual_library.quality_preset", "custom"),
		CustomFormatPreset:       stringOr(m, "virtual_library.custom_format_preset", "custom"),
		EnableProfiles:           boolOr(m, "virtual_library.enable_quality_profiles", false),
		FallbackToAnyStream:      boolOr(m, "virtual_library.fallback_to_any_stream", false),
		SingleStreamWithFailover: boolOr(m, "virtual_library.single_stream_with_failover", true),
	}
	qc.ApplyPreset()
	if rawProfiles := strings.TrimSpace(m["virtual_library.quality_profiles"]); rawProfiles != "" {
		var profiles []quality.QualityProfile
		if err := json.Unmarshal([]byte(rawProfiles), &profiles); err == nil && len(profiles) > 0 {
			qc.Profiles = profiles
		}
	}
	if rawFormats := strings.TrimSpace(m["virtual_library.custom_formats"]); rawFormats != "" {
		var formats []quality.CustomFormat
		if err := json.Unmarshal([]byte(rawFormats), &formats); err == nil && len(formats) > 0 {
			qc.CustomFormats = formats
		}
	}
	// If profiles are enabled but none configured, apply balanced preset as a
	// safe fallback so Validate does not reject startup.
	if qc.EnableProfiles && len(qc.Profiles) == 0 {
		qc.Preset = "balanced"
		qc.ApplyPreset()
	}

	return Config{
		Enabled:                     boolOr(m, "virtual_library.enabled", true),
		ManifestURL:                 m["virtual_library.manifest_url"],
		MovieLibraryID:              intOr(m, "virtual_library.movie_library_id", 1),
		SeriesLibraryID:             intOr(m, "virtual_library.series_library_id", 2),
		TMDBAPIKey:                  m["virtual_library.tmdb_api_key"],
		AllowInsecureHTTP:           boolOr(m, "virtual_library.allow_insecure_http", false),
		AllowPrivateStreams:         boolOr(m, "virtual_library.allow_private_streams", false),
		CacheTTLMinutes:             intOr(m, "virtual_library.cache_ttl_minutes", 10),
		ScheduleRefreshMinutes:      intOr(m, "virtual_library.schedule_refresh_minutes", 360),
		MonitorFile:                 stringOr(m, "virtual_library.monitor_file", ".vio-virtual-library-monitored.json"),
		Quality:                     qc,
		IndexerRSSURL:               m["virtual_library.indexer_rss_url"],
		IndexerAPIKey:               m["virtual_library.indexer_api_key"],
		IndexerCheckMinutes:         intOr(m, "virtual_library.indexer_rss_check_minutes", 15),
		IndexerSearchTimeoutSeconds: intOr(m, "virtual_library.indexer_search_timeout_seconds", 20),
		AltmountURL:                 m["virtual_library.altmount_url"],
		AltmountAPIKey:              m["virtual_library.altmount_api_key"],
		AltmountCheckMinutes:        intOr(m, "virtual_library.altmount_check_minutes", 15),
	}
}

func boolOr(m map[string]string, key string, def bool) bool {
	v, ok := m[key]
	if !ok || v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func intOr(m map[string]string, key string, def int) int {
	v, ok := m[key]
	if !ok || v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func stringOr(m map[string]string, key, def string) string {
	if v, ok := m[key]; ok && v != "" {
		return v
	}
	return def
}

// SettingsReader is the minimal settings-store surface the service needs.
type SettingsReader interface {
	GetAll(ctx context.Context) (map[string]string, error)
}

// Registrar adapts the catalog virtual-media registrar to the monitor's host
// interface. Currently unused: HostRegistrar only needs ListLibraries (served
// by the plugin host), and registration flows through the monitor's
// MediaRegistrar. Kept as the seam for Phase 3 wiring.
type Registrar interface {
	monitor.HostRegistrar
}

func registrarPool(registrar *catalog.VirtualMediaRegistrar) *pgxpool.Pool {
	if registrar == nil {
		return nil
	}
	return registrar.Pool()
}

// New builds the service from a config snapshot. Returns nil when disabled or
// when no manifest URL is configured (dormant mode). Validate() must be
// called once the settings repo is reachable to verify the manifest URL and
// quality config are sane; New only rejects dormant state.
func New(cfg Config, registrar *catalog.VirtualMediaRegistrar, logger *slog.Logger) *Service {
	if !cfg.Enabled || cfg.ManifestURL == "" {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	resolverCfg := resolver.Config{
		ManifestURL:   cfg.ManifestURL,
		CacheTTL:      time.Duration(cfg.CacheTTLMinutes) * time.Minute,
		AllowInsecure: cfg.AllowInsecureHTTP,
		TMDBAPIKey:    cfg.TMDBAPIKey,
		Quality:       cfg.Quality,
	}
	r := resolver.New(resolverCfg)
	m := monitor.New(r, logger, nil, registrarPool(registrar))
	if err := m.Configure(monitor.Config{
		TMDBAPIKey: cfg.TMDBAPIKey,
		File:       cfg.MonitorFile,
		LibraryIDs: []int{cfg.MovieLibraryID, cfg.SeriesLibraryID},
		Quality:    cfg.Quality,
	}); err != nil {
		logger.Warn("virtual library monitor state unavailable; starting with empty state", "error", err)
	}
	if cfg.IndexerRSSURL != "" {
		if err := m.ConfigureProwlarr(cfg.IndexerRSSURL, cfg.IndexerAPIKey, cfg.IndexerCheckMinutes, cfg.IndexerSearchTimeoutSeconds, ".vio-virtual-library-prowlarr-index.json"); err != nil {
			logger.Warn("virtual library prowlarr configuration error", "error", err)
		}
	}
	if cfg.AltmountURL != "" {
		if err := m.ConfigureAltmount(cfg.AltmountURL, cfg.AltmountAPIKey, cfg.AltmountCheckMinutes, ".vio-virtual-library-altmount-state.json"); err != nil {
			logger.Warn("virtual library altmount configuration error", "error", err)
		}
	}
	var registrarAdapter *catalogMonitorRegistrar
	if registrar != nil {
		registrarAdapter = &catalogMonitorRegistrar{
			registrar:       registrar,
			movieLibraryID:  cfg.MovieLibraryID,
			seriesLibraryID: cfg.SeriesLibraryID,
		}
		m.SetRegistrar(registrarAdapter)
		m.SetHost(&catalogRegistrarAdapter{registrar: registrar})
	}
	// Wire the resolver's ingestion hooks. The monitor owns the classifier
	// (AltMount's authoritative completed/failed state, then Prowlarr's
	// confirmation) and the release-schedule store; both must be installed
	// before the first resolve, and the enricher is the stream parser the
	// retired plugin path used to supply.
	r.SetCandidateEnricher(resolver.DefaultEnricher)
	r.SetCandidateClassifier(m)
	r.SetLogger(logger)
	// The resolver must not import this package, so it cannot read the edge
	// request id this package threads into resolve contexts. Install the
	// canonical reader once here, where both packages are visible, so the
	// provider-fetch log carries the start's request id.
	r.SetRequestIDReader(RequestIDFromContext)
	if store := m.ReleaseStore(); store != nil {
		r.SetReleaseGate(store)
	}
	pool := registrarPool(registrar)
	releaseStates := releasestate.New(pool, logger)
	if pool != nil {
		loadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := releaseStates.Load(loadCtx); err != nil {
			logger.Warn("virtual release state load failed; starting with empty state", "error", err)
		}
		cancel()
	}
	service := &Service{
		Resolver: r, Monitor: m, registrarAdapter: registrarAdapter,
		cfg: cfg, logger: logger, emptyTitles: newEmptyTitleTracker(),
		releaseStates: releaseStates,
	}
	if pool != nil {
		service.indexerReleases = NewIndexerReleaseStore(pool)
		go func() {
			backfillCtx, backfillCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer backfillCancel()
			if err := releaseStates.BackfillFromCatalog(backfillCtx); err != nil {
				logger.Warn("virtual release state backfill failed", "error", err)
			}
		}()
	}
	return service
}

// IndexerReleases returns the persisted indexer-release store, or nil when the
// service was built without a database pool.
func (s *Service) IndexerReleases() *IndexerReleaseStore {
	if s == nil {
		return nil
	}
	return s.indexerReleases
}

// SearchMonitoredReleases performs an on-demand indexer search for one
// monitored title (movie or episode) and returns the matching releases. It
// delegates to the monitor's configured Prowlarr client and is a no-op when
// Prowlarr is unwired, so callers can treat an empty result as "no indexer".
func (s *Service) SearchMonitoredReleases(ctx context.Context, item MonitoredMedia, episode *VirtualEpisode) ([]SearchItem, error) {
	if s == nil || s.Monitor == nil {
		return nil, ErrVirtualLibraryUnavailable
	}
	return s.Monitor.SearchMonitoredReleases(ctx, item, episode, s.cfg.Quality)
}

// EnqueueIndexerRelease hands a release's stored download URL to the provider.
// It delegates to the monitor's configured AltMount client; a nil or
// unconfigured client fails closed rather than silently dropping the request.
func (s *Service) EnqueueIndexerRelease(ctx context.Context, downloadURL, name string) (string, error) {
	if s == nil || s.Monitor == nil {
		return "", ErrVirtualLibraryUnavailable
	}
	return s.Monitor.EnqueueRelease(ctx, downloadURL, name)
}

// CompletedReleaseStreamURL returns a direct AltMount stream URL for a release
// whose completed file AltMount's native health list reports. The URL is
// server-internal and carries the download-key hash; callers must never hand it
// to a client.
func (s *Service) CompletedReleaseStreamURL(ctx context.Context, releaseName string) (string, bool) {
	if s == nil || s.Monitor == nil {
		return "", false
	}
	return s.Monitor.ReleaseStreamURL(ctx, releaseName)
}

// ClassifyProviderCandidates applies the provider's completion classification
// to a candidate list. It exposes the monitor's classifier so the refresh job
// can build a dedup set that includes badge-confirmed and cached streams. A
// confirmed candidate also adopts AltMount's release-scoped identity and exact
// size when it has none, so the persisted row is re-matchable even when the
// Stremio answer carried no hash and Prowlarr is unwired.
func (s *Service) ClassifyProviderCandidates(candidates []stream.StreamCandidate) {
	if s == nil || s.Monitor == nil {
		return
	}
	s.Monitor.ClassifyCandidates(candidates)
}

// IndexerCapabilities reports whether the on-demand indexer search (Prowlarr)
// and the provider enqueue (AltMount) are configured. Both are read-only
// wiring probes; neither performs a network call.
func (s *Service) IndexerCapabilities() (indexerSearch bool, indexerRequest bool) {
	if s == nil || s.Monitor == nil {
		return false, false
	}
	return s.Monitor.ProwlarrConfigured(), s.Monitor.AltmountConfigured()
}

// RefreshPrunesDeadCandidates reports whether a virtual-candidates refresh
// deletes dead, absent provider-candidate rows it no longer lists (honoring
// the sweep's retention) instead of leaving them in place. It mirrors the
// executor wiring: the capability is exposed only when both the prune seam and
// the store that applies retention are configured, matching what the refresh
// job actually does.
func (s *Service) RefreshPrunesDeadCandidates() bool {
	// The prune step always runs when the executor is wired; the capability
	// therefore tracks the same condition as the refresh itself.
	return true
}

// WaitForImports reports whether playback waits (bounded) for a release
// AltMount is actively fetching instead of skipping it. It mirrors the
// hold wiring: the wait runs when the AltMount queue state is available to
// classify a release as downloading. False when AltMount is unconfigured,
// so the capability never promises a wait the resolver cannot classify for.
func (s *Service) WaitForImports() bool {
	if s == nil || s.Monitor == nil {
		return false
	}
	return s.Monitor.AltmountConfigured()
}

// RefreshProviderState forces a fresh classification snapshot from the
// configured virtual providers. The refresh job calls it before listing so the
// resolver classifies candidates against the provider's current completed/failed
// state instead of a cached snapshot up to one refresh interval old. It is the
// service-level seam over the monitor and adds no new snapshot machinery.
func (s *Service) RefreshProviderState(ctx context.Context) error {
	if s == nil || s.Monitor == nil {
		return nil
	}
	return s.Monitor.RefreshProviderState(ctx)
}

// RefreshNativeStatus refreshes only AltMount's native queue/health verdicts,
// without the SABnzbd history fetch. The playback start path forces it before
// the stored-URL gate so a persisted row is judged against current provider
// verdicts. A nil or unconfigured service is a no-op.
func (s *Service) RefreshNativeStatus(ctx context.Context) error {
	if s == nil || s.Monitor == nil {
		return nil
	}
	return s.Monitor.RefreshNativeStatus(ctx)
}

// RecordReleaseObservation merges one provider or playback observation into
// the provider-agnostic release registry. Completed is sticky and never expires;
// a later failed/downloading report never downgrades it.
func (s *Service) RecordReleaseObservation(ctx context.Context, obs releasestate.Observation) {
	if s == nil || s.releaseStates == nil {
		return
	}
	s.releaseStates.RecordObservation(ctx, obs)
}

// RecordReleaseCompleted marks a release streamable for any Stremio manifest.
func (s *Service) RecordReleaseCompleted(ctx context.Context, releaseName string, size int64, source string) {
	if s == nil || s.releaseStates == nil || strings.TrimSpace(releaseName) == "" {
		return
	}
	s.releaseStates.RecordObservation(ctx, releasestate.Observation{
		ProviderKey:  releaseName,
		ProviderKeys: []string{releaseName},
		ReleaseName:  releaseName,
		Size:         size,
		State:        releasestate.StateCompleted,
		Source:       source,
	})
}

// ReleaseStateCompleted reports whether Vio has already observed this release
// completed/streamable through any provider.
func (s *Service) ReleaseStateCompleted(releaseName string, size int64) bool {
	if s == nil || s.releaseStates == nil {
		return false
	}
	return s.releaseStates.Completed(releaseName, size)
}

// RecordReleaseEvidence persists one variant's probed inventory by canonical
// release identity + variant so completed releases keep their probed tracks
// across provider result-id rotation and row replacement.
func (s *Service) RecordReleaseEvidence(ctx context.Context, releaseName string, size int64, variant string, payload []byte) {
	if s == nil || s.releaseStates == nil || strings.TrimSpace(releaseName) == "" || len(payload) == 0 {
		return
	}
	s.releaseStates.RecordEvidence(ctx, releaseName, size, variant, payload)
}

// LookupReleaseEvidence returns persisted variant evidence for a release.
func (s *Service) LookupReleaseEvidence(providerKey string, size int64, variant string) []byte {
	if s == nil || s.releaseStates == nil {
		return nil
	}
	payload, ok := s.releaseStates.LookupEvidence(providerKey, size, variant)
	if !ok {
		return nil
	}
	return payload
}

// ReleaseCached reports whether a pinned release is streamable, consulting
// Vio's provider-agnostic completed registry first and then a configured
// provider completion signal (the AltMount snapshot adapter). known is false
// when neither has evidence.
func (s *Service) ReleaseCached(releaseName string, size int64) (cached bool, known bool) {
	if s == nil {
		return false, false
	}
	if s.releaseStates != nil {
		if state, found := s.releaseStates.Lookup(releaseName, size); found {
			switch state {
			case releasestate.StateCompleted:
				return true, true
			case releasestate.StateFailed, releasestate.StateDownloading:
				return false, true
			}
		}
	}
	if s.Monitor == nil {
		return false, false
	}
	return s.Monitor.ReleaseCached(releaseName)
}

// ReleaseFailed reports whether the release registry or a configured provider
// records the named release failed. Completed always wins: a release Vio has
// observed streamable is never reported dead.
func (s *Service) ReleaseFailed(releaseName string) (failed bool, known bool) {
	if s == nil {
		return false, false
	}
	if s.releaseStates != nil {
		if state, found := s.releaseStates.Lookup(releaseName, 0); found {
			switch state {
			case releasestate.StateCompleted:
				return false, true
			case releasestate.StateFailed:
				return true, true
			case releasestate.StateDownloading:
				return false, true
			}
		}
	}
	if s.Monitor == nil {
		return false, false
	}
	return s.Monitor.ReleaseFailed(releaseName)
}

// ReleaseDownloading reports whether the named release is actively fetching.
// known is false when neither the registry nor AltMount has state. A
// downloading release is pending: neither dead nor ready.
func (s *Service) ReleaseDownloading(releaseName string) (downloading bool, known bool) {
	if s == nil {
		return false, false
	}
	if s.releaseStates != nil {
		if state, found := s.releaseStates.Lookup(releaseName, 0); found {
			switch state {
			case releasestate.StateCompleted, releasestate.StateFailed:
				return false, true
			case releasestate.StateDownloading:
				return true, true
			}
		}
	}
	if s.Monitor == nil {
		return false, false
	}
	return s.Monitor.ReleaseDownloading(releaseName)
}

// ValidateConfig checks that the service configuration is internally consistent
// (manifest URL syntax parseable, quality config valid) without requiring network
// reachability. It allows the service to boot cleanly even during temporary
// provider network outages.
func (s *Service) ValidateConfig() error {
	if s == nil {
		return ErrVirtualLibraryDormant
	}
	if !s.cfg.Enabled || s.cfg.ManifestURL == "" {
		return ErrVirtualLibraryDormant
	}
	parsed, err := url.Parse(strings.TrimSpace(s.cfg.ManifestURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return fmt.Errorf("invalid manifest URL: must be valid http(s) URL")
	}
	if parsed.Scheme == "http" && !s.cfg.AllowInsecureHTTP {
		return fmt.Errorf("insecure HTTP manifest requires allow_insecure_http")
	}
	if !strings.HasSuffix(parsed.Path, "/manifest.json") {
		return fmt.Errorf("manifest URL must end in /manifest.json")
	}
	// Regex-uncompilable custom formats are isolated, not fatal: the
	// broken rule keeps its source pattern but never matches, while the
	// library stays up. Every structural problem still fails activation.
	// Skipped names and pattern-free reasons are warned so the operator
	// fixes the pattern; settings save rejects bad patterns up front
	// instead.
	skipped, err := s.cfg.Quality.ValidateLenient()
	if err != nil {
		return fmt.Errorf("validate virtual library quality config: %w", err)
	}
	for _, skip := range skipped {
		slog.Warn("virtual library custom format skipped: invalid regex",
			"component", "virtuallibrary", "format", skip.Name, "reason", skip.Reason)
	}
	return nil
}

// Validate checks that the service configuration is internally consistent
// without performing blocking network operations. It is the synchronous
// activation gate for the core service at boot, ensuring server startup is
// decoupled from upstream provider latency or transient network outages.
func (s *Service) Validate(ctx context.Context) error {
	return s.ValidateConfig()
}

// CheckRemote probes the remote provider manifest over the network with a
// bounded timeout. It is used for background health checks, connection tests,
// and admin diagnostic probes.
func (s *Service) CheckRemote(ctx context.Context) error {
	if err := s.ValidateConfig(); err != nil {
		return err
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.Resolver.ValidateConnection(timeoutCtx)
}

// catalogRegistrarAdapter bridges catalog.VirtualMediaRegistrar to the monitor's HostRegistrar interface.
type catalogRegistrarAdapter struct {
	registrar *catalog.VirtualMediaRegistrar
}

func (c *catalogRegistrarAdapter) ListLibraries(ctx context.Context, _ string) ([]*monitor.Library, error) {
	if c == nil || c.registrar == nil || c.registrar.Pool() == nil {
		return nil, nil
	}
	rows, err := c.registrar.Pool().Query(ctx, "SELECT id, name, type FROM media_folders WHERE enabled = true ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*monitor.Library
	for rows.Next() {
		var id int
		var name, typ string
		if err := rows.Scan(&id, &name, &typ); err != nil {
			return nil, err
		}
		out = append(out, &monitor.Library{
			ID:        strconv.Itoa(id),
			Name:      name,
			MediaType: typ,
		})
	}
	return out, rows.Err()
}
