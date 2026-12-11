package handlers

import (
	"context"
	"errors"
	"reflect"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/Silo-Server/silo-server/internal/plugins"
)

// An administrator's plugin-settings read shows only public keys and reports
// secret keys that hold a value, never their values or undeclared keys.
func TestAdminPluginSettingsHideSecretValues(t *testing.T) {
	t.Parallel()

	stored := map[string]string{"api_token": "secret", "theme": "dark", "unlisted": "value"}
	visible := visibleUserConfig(stored, []string{"theme"})
	if _, ok := visible["api_token"]; ok {
		t.Errorf("secret value leaked: %v", visible)
	}
	if _, ok := visible["unlisted"]; ok {
		t.Errorf("undeclared value leaked: %v", visible)
	}
	if visible["theme"] != "dark" {
		t.Errorf("theme = %q, want dark", visible["theme"])
	}
	if got := configuredSecrets(stored, []string{"api_token", "blank"}); !reflect.DeepEqual(got, []string{"api_token"}) {
		t.Errorf("configuredSecrets = %v, want [api_token]", got)
	}
	if got := configuredSecrets(map[string]string{"api_token": "  "}, []string{"api_token"}); len(got) != 0 {
		t.Errorf("blank secret reported configured: %v", got)
	}
}

type pluginConfigTestStore struct {
	change plugins.UserConfigChange
	err    error
}

func (s *pluginConfigTestStore) Replace(_ context.Context, _, _ int, change plugins.UserConfigChange) error {
	s.change = change
	return s.err
}

func pluginSettingsTestManifest() *pluginv1.PluginManifest {
	return &pluginv1.PluginManifest{UserConfigSchema: []*pluginv1.ConfigSchema{
		{Key: "api_token", Required: true, JsonSchema: `{"type":"string","writeOnly":true}`},
		{Key: "optional_token", JsonSchema: `{"type":"string","format":"password"}`},
		{Key: "theme", JsonSchema: `{"type":"string"}`},
	}}
}

// A clear_secrets entry must name a declared optional secret, must not also
// be set in values, and every other secret is kept for the store to preserve.
func TestReplaceAdminUserConfigKeepsOtherSecrets(t *testing.T) {
	t.Parallel()

	store := &pluginConfigTestStore{}
	err := replaceAdminUserConfig(context.Background(), store, 7, 3, pluginSettingsTestManifest(), AdminPluginSettingsWrite{
		Values:       map[string]string{"theme": "dark"},
		ClearSecrets: []string{"optional_token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(store.change.Keep) != 1 || store.change.Keep[0] != "api_token" || !store.change.KeepUndeclared {
		t.Errorf("change = %+v, want api_token kept and undeclared keys preserved", store.change)
	}

	cases := []struct {
		name  string
		write AdminPluginSettingsWrite
	}{
		{"not a secret", AdminPluginSettingsWrite{ClearSecrets: []string{"theme"}}},
		{"also in values", AdminPluginSettingsWrite{Values: map[string]string{"optional_token": "x"}, ClearSecrets: []string{"optional_token"}}},
		{"required", AdminPluginSettingsWrite{ClearSecrets: []string{"api_token"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := replaceAdminUserConfig(context.Background(), &pluginConfigTestStore{}, 7, 3, pluginSettingsTestManifest(), tc.write)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Field == "" {
				t.Fatalf("err = %v, want a member refusal", err)
			}
		})
	}
}
