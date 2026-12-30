package auth

import (
	"context"
	"testing"
)

// switchToProviderB turns provider A (the env's installation) off with its
// release started but delayed, and adds provider B, an enabled sign-in
// provider without rules. It returns B and a func that links an account at B
// with gold in the given source.
func (e *groupAccessEnv) switchToProviderB(t *testing.T) (int, func(label string, userID int, source string)) {
	t.Helper()
	ctx := t.Context()
	if _, err := e.pool.Exec(ctx, `UPDATE plugin_auth_bindings SET enabled = false WHERE plugin_installation_id = $1`, e.installationID); err != nil {
		t.Fatal(err)
	}
	if started, err := e.resolver.startRelease(ctx, e.installationID); err != nil || !started {
		t.Fatalf("start release = %v, %v", started, err)
	}
	var b int
	if err := e.pool.QueryRow(ctx, `INSERT INTO plugin_installations (plugin_id, version, install_path, enabled, update_policy, kind)
		VALUES ($1, '0', '/nonexistent/external-sign-in-test', true, 'manual', 'plugin') RETURNING id`,
		"external-sign-in-b-"+e.suffix).Scan(&b); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup := context.WithoutCancel(ctx)
		_, _ = e.pool.Exec(cleanup, `DELETE FROM plugin_auth_group_mappings WHERE plugin_installation_id = $1`, b)
		_, _ = e.pool.Exec(cleanup, `DELETE FROM plugin_installations WHERE id = $1`, b)
	})
	if _, err := e.pool.Exec(ctx, `INSERT INTO plugin_auth_bindings (plugin_installation_id, capability_id, enabled) VALUES ($1, 'oidc', true)`, b); err != nil {
		t.Fatal(err)
	}
	return b, func(label string, userID int, source string) {
		t.Helper()
		identity := e.identity(label + "-b")
		identity.GroupMembership = membershipOf("gold")
		identity.GroupMembership.Source = source
		if _, _, err := e.resolver.Resolve(ctx, ResolveInput{InstallationID: b, Identity: identity, LinkingUserID: userID}); err != nil {
			t.Fatalf("link %s at B: %v", label, err)
		}
	}
}
