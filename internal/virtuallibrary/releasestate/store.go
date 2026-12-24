// Package releasestate keeps Vio's provider-agnostic release state.
//
// A media_files row is a version: one provider listing position bound to one
// result id. A release is the canonical content behind it (identity version +
// normalized name + size bucket). Vio accepts any Stremio manifest, so release
// state may not live only in an AltMount snapshot: a release that Vio has
// observed as completed/streamable through any provider is retained
// indefinitely and never downgraded by a later failed or downloading report.
package releasestate

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/virtuallibrary/releaseidentity"
)

const (
	StateUnknown     = "unknown"
	StateDownloading = "downloading"
	StateFailed      = "failed"
	StateCompleted   = "completed"
)

// Observation is one provider or Vio observation about a release. ProviderKey
// is the raw provider release key/title/filename; ReleaseName is the release
// name used to derive its canonical identity. Size is the declared byte size
// (0 when unknown). Variant is the provider version/result identifier, kept
// only for evidence/log context: the release record is version-independent.
type Observation struct {
	ProviderKey  string
	ProviderKeys []string
	ReleaseName  string
	Size         int64
	State        string
	Source       string
	Variant      string
	At           time.Time
}

// Record is the aggregated state of one canonical release. A release is
// uniquely identified by (CanonicalName, SizeBucket, IdentityVersion).
type Record struct {
	CanonicalName       string
	SizeBucket          int64
	IdentityVersion     int
	State               string
	Source              string
	ProviderReleaseName string
	ProviderReleaseSize int64
	CompletedAt         time.Time
	FailedAt            time.Time
	UpdatedAt           time.Time
}

type aliasTarget struct {
	canonicalName string
	sizeBucket    int64
}

// Store is a process cache backed by Postgres. A nil pool gives an in-memory
// store for tests and degraded operation.
type Store struct {
	mu        sync.RWMutex
	persistMu sync.Mutex
	pool      *pgxpool.Pool
	logger    *slog.Logger
	records   map[string]map[int64]*Record
	aliases   map[string]aliasTarget
	evidence  map[string]evidenceRecord
}

type evidenceRecord struct {
	Payload   []byte
	UpdatedAt time.Time
}

// New builds a store. The pool may be nil.
func New(pool *pgxpool.Pool, logger *slog.Logger) *Store {
	if logger == nil {
		logger = slog.Default()
	}
	return &Store{
		pool:     pool,
		logger:   logger,
		records:  make(map[string]map[int64]*Record),
		aliases:  make(map[string]aliasTarget),
		evidence: make(map[string]evidenceRecord),
	}
}

func stateRank(state string) int {
	switch state {
	case StateCompleted:
		return 3
	case StateFailed:
		return 2
	case StateDownloading:
		return 1
	default:
		return 0
	}
}

func normalizeState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case StateCompleted, "streamable", "cached", "healthy":
		return StateCompleted
	case StateFailed, "unstreamable", "dead":
		return StateFailed
	case StateDownloading, "pending", "processing", "not_ready":
		return StateDownloading
	default:
		return StateUnknown
	}
}

func normalizeProviderKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	return releaseidentity.ReleaseKey(key)
}

// RecordObservation merges an observation into memory and, when a database is
// wired, persists it. Completed is terminal: a later failed/downloading
// observation never downgrades it.
func (s *Store) RecordObservation(ctx context.Context, obs Observation) {
	if s == nil {
		return
	}
	name := observationName(obs)
	state := normalizeState(obs.State)
	if name == "" || state == StateUnknown {
		return
	}
	if obs.At.IsZero() {
		obs.At = time.Now()
	}
	bucket := releaseidentity.SizeBucket(obs.Size)
	providerKeys := append([]string{obs.ProviderKey, obs.ReleaseName}, obs.ProviderKeys...)

	s.mu.Lock()
	record := s.ensureRecordLocked(name, obs, bucket)
	applyObservationState(record, state, obs)
	aliasRows := s.registerObservationAliasesLocked(record, obs, name, bucket, providerKeys)
	snapshot := *record
	s.mu.Unlock()

	if s.pool != nil {
		persistCtx := ctx
		if persistCtx == nil {
			persistCtx = context.Background()
		}
		go s.persist(persistCtx, snapshot, aliasRows)
	}
}

func observationName(obs Observation) string {
	name := releaseidentity.CanonicalName(obs.ReleaseName)
	if name == "" {
		name = releaseidentity.ReleaseKey(obs.ProviderKey)
	}
	if name == "" {
		for _, key := range obs.ProviderKeys {
			if candidate := releaseidentity.ReleaseKey(key); candidate != "" {
				return candidate
			}
		}
	}
	return name
}

func (s *Store) ensureRecordLocked(name string, obs Observation, bucket int64) *Record {
	if s.records == nil {
		s.records = make(map[string]map[int64]*Record)
	}
	byBucket := s.records[name]
	if byBucket == nil {
		byBucket = make(map[int64]*Record)
		s.records[name] = byBucket
	}
	record := byBucket[bucket]
	if record == nil && bucket != 0 {
		// A known-size observation can match an existing unknown-size record
		// for the same release; adopt one canonical bucket rather than
		// maintaining duplicate unknown/known rows for one release.
		if unknown := byBucket[0]; unknown != nil && unknown.State == StateCompleted {
			delete(byBucket, 0)
			record = unknown
			record.SizeBucket = bucket
			record.ProviderReleaseSize = obs.Size
			byBucket[bucket] = record
			s.repointAliasesLocked(name, 0, bucket)
		}
	}
	if record == nil {
		record = &Record{
			CanonicalName:   name,
			SizeBucket:      bucket,
			IdentityVersion: releaseidentity.IdentityVersion,
			State:           StateUnknown,
		}
		byBucket[bucket] = record
	}
	if record.IdentityVersion == 0 {
		record.IdentityVersion = releaseidentity.IdentityVersion
	}
	return record
}

// applyObservationState merges one state transition. Completed is sticky and
// always wins over failed/downloading, regardless of timestamps: the provider
// keeps a streamable copy, and Vio must never re-probe, re-list, or re-queue it.
func applyObservationState(record *Record, state string, obs Observation) {
	switch state {
	case StateCompleted:
		if record.State != StateCompleted || record.CompletedAt.IsZero() {
			record.CompletedAt = obs.At
		}
		record.State = StateCompleted
		record.Source = obs.Source
		record.FailedAt = time.Time{}
	case StateFailed:
		if record.State != StateCompleted && stateRank(state) >= stateRank(record.State) {
			record.State = StateFailed
			record.Source = obs.Source
			record.FailedAt = obs.At
		}
	case StateDownloading:
		if record.State != StateCompleted && stateRank(state) > stateRank(record.State) {
			record.State = StateDownloading
			record.Source = obs.Source
		}
	}
	if obs.Size > 0 {
		record.ProviderReleaseSize = obs.Size
	}
	if obs.ReleaseName != "" {
		record.ProviderReleaseName = obs.ReleaseName
	} else if record.ProviderReleaseName == "" && obs.ProviderKey != "" {
		record.ProviderReleaseName = obs.ProviderKey
	}
	record.UpdatedAt = obs.At
}

func (s *Store) registerObservationAliasesLocked(record *Record, obs Observation, name string, bucket int64, providerKeys []string) []aliasRow {
	if s.aliases == nil {
		s.aliases = make(map[string]aliasTarget)
	}
	target := aliasTarget{canonicalName: record.CanonicalName, sizeBucket: record.SizeBucket}
	aliasRows := make([]aliasRow, 0, len(providerKeys))
	for _, key := range providerKeys {
		if strings.Contains(key, "virtual://") {
			continue
		}
		alias := normalizeProviderKey(key)
		if alias == "" {
			continue
		}
		aliasBucket := bucket
		if alias == name {
			aliasBucket = record.SizeBucket
		}
		s.aliases[aliasMapKey(alias, aliasBucket)] = target
		s.aliases[aliasMapKey(alias, 0)] = target
		aliasRows = append(aliasRows, aliasRow{
			AliasKey: alias, SizeBucket: aliasBucket, CanonicalName: record.CanonicalName,
			CanonicalBucket: record.SizeBucket, ProviderReleaseName: key, ObservedSize: obs.Size,
		})
	}
	return aliasRows
}

type aliasRow struct {
	AliasKey            string
	SizeBucket          int64
	CanonicalName       string
	CanonicalBucket     int64
	ProviderReleaseName string
	ObservedSize        int64
}

func aliasMapKey(alias string, bucket int64) string {
	return alias + "\x00" + strconv.FormatInt(bucket, 10)
}

func (s *Store) repointAliasesLocked(name string, fromBucket, toBucket int64) {
	for key, target := range s.aliases {
		if target.canonicalName == name && target.sizeBucket == fromBucket {
			target.sizeBucket = toBucket
			s.aliases[key] = target
		}
	}
}

func (s *Store) persist(ctx context.Context, snapshot Record, aliases []aliasRow) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	completedAt := nullableTime(snapshot.CompletedAt)
	failedAt := nullableTime(snapshot.FailedAt)
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO virtual_releases (
			canonical_name, size_bucket, identity_version, state, source,
			provider_release_name, provider_release_size, completed_at, failed_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NOW())
		ON CONFLICT (canonical_name, size_bucket) DO UPDATE SET
			identity_version = EXCLUDED.identity_version,
			state = CASE
				WHEN virtual_releases.state = 'completed' THEN 'completed'
				ELSE EXCLUDED.state
			END,
			source = CASE
				WHEN virtual_releases.state = 'completed' AND EXCLUDED.state <> 'completed'
					THEN virtual_releases.source
				ELSE EXCLUDED.source
			END,
			provider_release_name = COALESCE(NULLIF(EXCLUDED.provider_release_name, ''), virtual_releases.provider_release_name),
			provider_release_size = CASE WHEN EXCLUDED.provider_release_size > 0 THEN EXCLUDED.provider_release_size ELSE virtual_releases.provider_release_size END,
			completed_at = COALESCE(virtual_releases.completed_at, EXCLUDED.completed_at),
			failed_at = CASE WHEN virtual_releases.state = 'completed' THEN virtual_releases.failed_at ELSE EXCLUDED.failed_at END,
			updated_at = NOW()
	`, snapshot.CanonicalName, snapshot.SizeBucket, snapshot.IdentityVersion, snapshot.State,
		snapshot.Source, snapshot.ProviderReleaseName, snapshot.ProviderReleaseSize,
		completedAt, failedAt); err != nil {
		s.logger.WarnContext(ctx, "persist virtual release state failed", "component", "virtuallibrary", "error", err)
		return
	}
	for _, alias := range aliases {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO virtual_release_aliases (
				alias_key, size_bucket, canonical_name, canonical_bucket,
				provider_release_name, observed_size, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,NOW())
			ON CONFLICT (alias_key, size_bucket) DO UPDATE SET
				canonical_name = EXCLUDED.canonical_name,
				canonical_bucket = EXCLUDED.canonical_bucket,
				provider_release_name = COALESCE(NULLIF(EXCLUDED.provider_release_name, ''), virtual_release_aliases.provider_release_name),
				observed_size = CASE WHEN EXCLUDED.observed_size > 0 THEN EXCLUDED.observed_size ELSE virtual_release_aliases.observed_size END,
				updated_at = NOW()
		`, alias.AliasKey, alias.SizeBucket, alias.CanonicalName, alias.CanonicalBucket, alias.ProviderReleaseName, alias.ObservedSize); err != nil {
			s.logger.WarnContext(ctx, "persist virtual release alias failed", "component", "virtuallibrary", "error", err)
			break
		}
	}
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// Load hydrates memory from Postgres. A missing table or database error is
// returned for the caller to log; the in-memory store stays usable.
func (s *Store) Load(ctx context.Context) error {
	if s == nil || s.pool == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT canonical_name, size_bucket, identity_version, state, source,
		       provider_release_name, provider_release_size, completed_at, failed_at, updated_at
		FROM virtual_releases`)
	if err != nil {
		return err
	}
	defer rows.Close()
	records := make(map[string]map[int64]*Record)
	for rows.Next() {
		var rec Record
		var completedAt, failedAt *time.Time
		if err := rows.Scan(&rec.CanonicalName, &rec.SizeBucket, &rec.IdentityVersion, &rec.State,
			&rec.Source, &rec.ProviderReleaseName, &rec.ProviderReleaseSize, &completedAt, &failedAt, &rec.UpdatedAt); err != nil {
			return err
		}
		if completedAt != nil {
			rec.CompletedAt = *completedAt
		}
		if failedAt != nil {
			rec.FailedAt = *failedAt
		}
		if records[rec.CanonicalName] == nil {
			records[rec.CanonicalName] = make(map[int64]*Record)
		}
		copyRec := rec
		records[rec.CanonicalName][rec.SizeBucket] = &copyRec
	}
	if err := rows.Err(); err != nil {
		return err
	}
	aliasRows, err := s.pool.Query(ctx, `
		SELECT alias_key, size_bucket, canonical_name, canonical_bucket
		FROM virtual_release_aliases`)
	if err != nil {
		return err
	}
	defer aliasRows.Close()
	aliases := make(map[string]aliasTarget)
	for aliasRows.Next() {
		var aliasKey string
		var bucket int64
		var target aliasTarget
		if err := aliasRows.Scan(&aliasKey, &bucket, &target.canonicalName, &target.sizeBucket); err != nil {
			return err
		}
		aliases[aliasMapKey(aliasKey, bucket)] = target
		// Size-agnostic alias lookup lets a known request size match the
		// canonical record through the one size comparison below.
		aliases[aliasMapKey(aliasKey, 0)] = target
	}
	if err := aliasRows.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	for name, byBucket := range records {
		if s.records[name] == nil {
			s.records[name] = make(map[int64]*Record)
		}
		for bucket, rec := range byBucket {
			existing := s.records[name][bucket]
			if existing == nil || stateRank(rec.State) > stateRank(existing.State) {
				s.records[name][bucket] = rec
			}
		}
	}
	// Alias map from DB: only add when the canonical target exists; memory
	// observations always win over an older persisted alias.
	for key, target := range aliases {
		if _, ok := s.aliases[key]; !ok {
			s.aliases[key] = target
		}
	}
	s.mu.Unlock()
	return s.loadStoredEvidence(ctx)
}

func (s *Store) loadStoredEvidence(ctx context.Context) error {
	evidenceRows, err := s.pool.Query(ctx, `
		SELECT canonical_name, size_bucket, variant, payload
		FROM virtual_release_evidence`)
	if err != nil {
		return err
	}
	defer evidenceRows.Close()
	type loadedEvidence struct {
		key     string
		payload []byte
	}
	var loaded []loadedEvidence
	for evidenceRows.Next() {
		var name, variant string
		var bucket int64
		var payload []byte
		if err := evidenceRows.Scan(&name, &bucket, &variant, &payload); err != nil {
			return err
		}
		loaded = append(loaded, loadedEvidence{key: evidenceMapKey(name, bucket, variant), payload: payload})
	}
	if err := evidenceRows.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	for _, item := range loaded {
		if _, exists := s.evidence[item.key]; !exists {
			s.evidence[item.key] = evidenceRecord{Payload: item.payload, UpdatedAt: time.Now()}
		}
	}
	s.mu.Unlock()
	return nil
}

// BackfillFromCatalog seeds release state from existing virtual catalog rows.
// A row that delivered bytes or carries durable probe evidence describes a
// release Vio already proved streamable, so it becomes completed; a failed
// row becomes failed unless completed evidence exists. This is idempotent and
// safe to run on every boot.
func (s *Store) BackfillFromCatalog(ctx context.Context) error {
	if s == nil || s.pool == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT file_path, COALESCE(provider_release_name, ''), COALESCE(provider_release_size, 0),
		       last_delivered_at, probe_updated_at, failed_at
		FROM media_files
		WHERE COALESCE(provider_release_name, '') <> ''
		  AND (container = 'virtual' OR file_path LIKE 'virtual://%')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var filePath, releaseName string
		var releaseSize int64
		var deliveredAt, probeUpdatedAt, failedAt *time.Time
		if err := rows.Scan(&filePath, &releaseName, &releaseSize, &deliveredAt, &probeUpdatedAt, &failedAt); err != nil {
			return err
		}
		state := StateUnknown
		observedAt := time.Time{}
		switch {
		case deliveredAt != nil && (failedAt == nil || !failedAt.After(*deliveredAt)):
			state, observedAt = StateCompleted, *deliveredAt
		case probeUpdatedAt != nil && (failedAt == nil || !failedAt.After(*probeUpdatedAt)):
			state, observedAt = StateCompleted, *probeUpdatedAt
		case failedAt != nil:
			state, observedAt = StateFailed, *failedAt
		}
		if state == StateUnknown {
			continue
		}
		s.RecordObservation(ctx, Observation{
			ProviderKey:  releaseName,
			ProviderKeys: []string{releaseName},
			ReleaseName:  releaseName,
			Size:         releaseSize,
			State:        state,
			Source:       "catalog_backfill",
			Variant:      filePath,
			At:           observedAt,
		})
	}
	return rows.Err()
}

// Lookup returns the aggregated state for a provider release key and declared
// size. known is false only when no observation exists for the release; a
// known release with unknown state returns StateUnknown.
func (s *Store) Lookup(providerKey string, size int64) (state string, known bool) {
	if s == nil {
		return StateUnknown, false
	}
	key := normalizeProviderKey(providerKey)
	if key == "" {
		return StateUnknown, false
	}
	bucket := releaseidentity.SizeBucket(size)
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := []string{key}
	for _, aliasKey := range []string{aliasMapKey(key, bucket), aliasMapKey(key, 0)} {
		if target, ok := s.aliases[aliasKey]; ok && target.canonicalName != "" {
			names = append(names, target.canonicalName)
		}
	}
	bestState := StateUnknown
	found := false
	for _, name := range names {
		byBucket := s.records[name]
		if byBucket == nil {
			continue
		}
		for b, rec := range byBucket {
			// Unknown observation size matches any bucket; a known request size
			// only matches an unknown-size record or a size that agrees under
			// the one canonical size comparison.
			if bucket != 0 && b != 0 && !releaseidentity.SizesAgree(b, bucket) {
				continue
			}
			if !found || stateRank(rec.State) > stateRank(bestState) {
				found = true
				bestState = rec.State
			}
		}
	}
	if !found {
		return StateUnknown, false
	}
	return bestState, true
}

func evidenceMapKey(name string, bucket int64, variant string) string {
	return name + "\x00" + strconv.FormatInt(bucket, 10) + "\x00" + variant
}

// RecordEvidence persists one variant's probed inventory under its canonical
// release identity + variant. Evidence is immutable inventory for that variant;
// the latest writer wins and completed/release state remains separate.
func (s *Store) RecordEvidence(ctx context.Context, providerKey string, size int64, variant string, payload []byte) {
	if s == nil || len(payload) == 0 {
		return
	}
	name := releaseidentity.CanonicalName(providerKey)
	if name == "" {
		return
	}
	variant = strings.TrimSpace(variant)
	if variant == "" {
		variant = "default"
	}
	bucket := releaseidentity.SizeBucket(size)
	record := evidenceRecord{Payload: append([]byte(nil), payload...), UpdatedAt: time.Now()}
	s.mu.Lock()
	if s.evidence == nil {
		s.evidence = make(map[string]evidenceRecord)
	}
	s.evidence[evidenceMapKey(name, bucket, variant)] = record
	s.mu.Unlock()
	if s.pool == nil {
		return
	}
	persistCtx := ctx
	if persistCtx == nil {
		persistCtx = context.Background()
	}
	go s.persistEvidence(persistCtx, name, bucket, variant, record)
}

func (s *Store) persistEvidence(ctx context.Context, name string, bucket int64, variant string, record evidenceRecord) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO virtual_release_evidence (
			canonical_name, size_bucket, variant, identity_version, payload, updated_at
		) VALUES ($1,$2,$3,$4,$5,NOW())
		ON CONFLICT (canonical_name, size_bucket, variant) DO UPDATE SET
			identity_version = EXCLUDED.identity_version,
			payload = EXCLUDED.payload,
			updated_at = NOW()
	`, name, bucket, variant, releaseidentity.IdentityVersion, record.Payload); err != nil {
		s.logger.WarnContext(ctx, "persist virtual release evidence failed", "component", "virtuallibrary", "error", err)
	}
}

// LookupEvidence returns the persisted probed inventory for a canonical release
// variant. Variant falls back to the canonical release key when the caller has
// no concrete pin; size buckets agree under the one canonical size comparison.
func (s *Store) LookupEvidence(providerKey string, size int64, variant string) ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	name := releaseidentity.CanonicalName(providerKey)
	if name == "" {
		return nil, false
	}
	variant = strings.TrimSpace(variant)
	if variant == "" {
		variant = "default"
	}
	bucket := releaseidentity.SizeBucket(size)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rec, ok := s.evidence[evidenceMapKey(name, bucket, variant)]; ok {
		return append([]byte(nil), rec.Payload...), true
	}
	for key, rec := range s.evidence {
		parts := strings.SplitN(key, "\x00", 3)
		if len(parts) != 3 || parts[0] != name || parts[2] != variant {
			continue
		}
		otherBucket, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			continue
		}
		if bucket == 0 || otherBucket == 0 || releaseidentity.SizesAgree(otherBucket, bucket) {
			return append([]byte(nil), rec.Payload...), true
		}
	}
	return nil, false
}

// Completed reports whether the release is known streamable.
func (s *Store) Completed(providerKey string, size int64) bool {
	state, known := s.Lookup(providerKey, size)
	return known && state == StateCompleted
}

// ReleaseSnapshot returns a copy of all in-memory release records for tests
// and diagnostics.
func (s *Store) ReleaseSnapshot() []Record {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Record, 0)
	for _, byBucket := range s.records {
		for _, rec := range byBucket {
			out = append(out, *rec)
		}
	}
	return out
}
