package backup

// TV source tables' backup classifications, kept apart so credentials.go
// stays under the size ratchet (same pattern as credentials_app_keys.go).
func init() {
	secretTables = append(secretTables,
		// The built-in scheduled source has no address and is on every server,
		// so it is always taken from the live row.
		secretTable{name: "tv_sources", handling: secretScrubbed, why: "TV sources' addresses and request headers", scrub: &scrubSpec{
			key: "id", fromLive: []string{columnConfigCiphertext, "config_generation", "device_id"},
			cleared: map[string]string{columnConfigCiphertext: "''", "device_id": "''"}, off: columnEnabled,
			describe: `format('TV source %s %L', t.id, t.name)`,
		}},
		secretTable{name: "tv_epg_sources", handling: secretScrubbed, why: "TV guide sources' addresses and request headers", scrub: &scrubSpec{
			key: "id", fromLive: []string{columnConfigCiphertext, "config_generation"}, cleared: map[string]string{columnConfigCiphertext: "''"}, off: columnEnabled,
			describe: `format('TV guide source %s %L', t.id, t.name)`,
		}},
	)
}
