package handlers

import (
	"bytes"
	"context"
	"net/http"
	"testing"
)

type fakeServerSettingsStore struct {
	values       map[string]string
	setCalls     int
	setManyCalls int
	atomicCalls  int
}

func (f *fakeServerSettingsStore) Get(_ context.Context, key string) (string, error) {
	return f.values[key], nil
}

func (f *fakeServerSettingsStore) Set(_ context.Context, key, value string) error {
	f.setCalls++
	if f.values == nil {
		f.values = map[string]string{}
	}
	f.values[key] = value
	return nil
}

func (f *fakeServerSettingsStore) SetMany(_ context.Context, values map[string]string) error {
	f.setManyCalls++
	if f.values == nil {
		f.values = map[string]string{}
	}
	for key, value := range values {
		f.values[key] = value
	}
	return nil
}

func (f *fakeServerSettingsStore) UpdateAtomic(
	ctx context.Context,
	update func(current map[string]string) (map[string]string, error),
) error {
	f.atomicCalls++
	current, err := f.GetAll(ctx)
	if err != nil {
		return err
	}
	writes, err := update(current)
	if err != nil || len(writes) == 0 {
		return err
	}
	return f.SetMany(ctx, writes)
}

func TestAdminGetEffectiveSettingsReturnsRuntimeDefaultsAndRedactsSecrets(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{
		"server.log_level":         "debug",
		"tmdb.api_key":             "never-return-this",
		"clientip.trusted_proxies": "10.0.0.0/8",
	}}
	handler := &AdminHandler{
		SettingsRepo: settings,
		BootstrapSensitiveConfigured: map[string]bool{
			"clientip.trusted_proxies": true,
			"redis.url":                true,
		},
		BootstrapSensitiveValues: map[string]string{
			"clientip.trusted_proxies": "192.0.2.0/24, 2001:db8::/32",
			"redis.url":                "redis://private.example.invalid:6379",
		},
	}
	rec := httptest.NewRecorder()

	handler.HandleGetEffectiveSettings(rec, httptest.NewRequest(http.MethodGet, "/admin/settings/effective", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var values map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&values); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if values["server.log_level"] != "debug" {
		t.Fatalf("server.log_level = %q, want debug", values["server.log_level"])
	}
	if values["database.max_connections"] != "20" {
		t.Fatalf("database.max_connections = %q, want effective default 20", values["database.max_connections"])
	}
	if values["playback.transcode_enabled"] != "true" {
		t.Fatalf("playback.transcode_enabled = %q, want effective default true", values["playback.transcode_enabled"])
	}
	if _, leaked := values["tmdb.api_key"]; leaked {
		t.Fatal("effective settings response leaked tmdb.api_key")
	}
	if got := values["clientip.trusted_proxies"]; got != "192.0.2.0/24, 2001:db8::/32" {
		t.Fatalf("clientip.trusted_proxies = %q, want active environment value", got)
	}
	if _, leaked := values["redis.url"]; leaked {
		t.Fatal("effective settings response leaked environment-managed redis.url")
	}
}

func TestAdminSettingsReadsHideMachineManagedCheckpoint(t *testing.T) {
	const checkpoint = `{"baseline_identity":"old","target_identity":"new"}`
	settings := &fakeServerSettingsStore{values: map[string]string{
		"server.log_level":                          "debug",
		config.ArtworkStorageReconcileCheckpointKey: checkpoint,
	}}
	handler := &AdminHandler{SettingsRepo: settings}

	for _, tc := range []struct {
		name   string
		handle func(http.ResponseWriter, *http.Request)
		path   string
	}{
		{name: "raw settings", handle: handler.HandleGetSettings, path: "/admin/settings"},
		{name: "effective settings", handle: handler.HandleGetEffectiveSettings, path: "/admin/settings/effective"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.handle(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			var values map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&values); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if _, leaked := values[config.ArtworkStorageReconcileCheckpointKey]; leaked {
				t.Fatalf("response leaked machine-managed checkpoint: %#v", values)
			}
			if values["server.log_level"] != "debug" {
				t.Fatalf("server.log_level = %q, want debug", values["server.log_level"])
			}
		})
	}

	t.Run("single setting", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/settings/"+config.ArtworkStorageReconcileCheckpointKey, nil)
		req = withChiParam(req, "key", config.ArtworkStorageReconcileCheckpointKey)
		rec := httptest.NewRecorder()

		handler.HandleGetSetting(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), checkpoint) {
			t.Fatalf("response leaked machine-managed checkpoint: %s", rec.Body.String())
		}
	})
}

// Machine-managed rows refuse every generic settings write. The signing keys
// matter most: a non-Owner admin who set one could forge Owner tokens.
func TestAdminSettingsWritesRejectMachineManagedKeys(t *testing.T) {
	const stored, replacement = "stored-value", "attacker-chosen-value"
	nonOwnerAdmin := apimw.SetClaims(t.Context(), &auth.Claims{UserID: 2, Role: models.RoleAdmin, TokenType: auth.TokenTypeAccess, SessionID: "s2"})
	noGuard := func(AdminSettingsSnapshot) error { return nil }

	writes := map[string]func(t *testing.T, h *AdminHandler, key, value string) int{
		"v1 batch": func(t *testing.T, h *AdminHandler, key, value string) int {
			body, err := json.Marshal(updateSettingsRequest{Values: map[string]string{key: value}})
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(nonOwnerAdmin, http.MethodPut, "/admin/settings", bytes.NewReader(body))
			h.HandleUpdateSettings(rec, req)
			return rec.Code
		},
		"v1 single": func(t *testing.T, h *AdminHandler, key, value string) int {
			body, err := json.Marshal(updateSettingRequest{Value: value})
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(nonOwnerAdmin, http.MethodPut, "/admin/settings/"+key, bytes.NewReader(body))
			h.HandleUpdateSetting(rec, withChiParam(req, "key", key))
			return rec.Code
		},
		"v2 batch": func(t *testing.T, h *AdminHandler, key, value string) int {
			_, err := h.UpdateAdminSettings(nonOwnerAdmin, map[string]string{key: value}, noGuard)
			return apiErrorStatus(t, err)
		},
		"v2 single": func(t *testing.T, h *AdminHandler, key, value string) int {
			_, err := h.UpdateAdminSetting(nonOwnerAdmin, key, value, noGuard)
			return apiErrorStatus(t, err)
		},
	}

	for _, key := range []string{
		config.ArtworkStorageReconcileCheckpointKey,
		"auth.jwt_secret",
		"audiobooks.abs.jwt_secret",
	} {
		for name, write := range writes {
			for valueName, value := range map[string]string{"replace": replacement, "clear": ""} {
				t.Run(key+"/"+name+"/"+valueName, func(t *testing.T) {
					settings := &fakeServerSettingsStore{values: map[string]string{key: stored}}
					if status := write(t, &AdminHandler{SettingsRepo: settings}, key, value); status != http.StatusBadRequest {
						t.Fatalf("status = %d, want 400", status)
					}
					if got := settings.values[key]; got != stored {
						t.Fatalf("%s = %q, want unchanged %q", key, got, stored)
					}
					if settings.atomicCalls != 0 {
						t.Fatalf("atomic update calls = %d, want 0", settings.atomicCalls)
					}
				})
			}
		}
	}
}

func apiErrorStatus(t *testing.T, err error) int {
	t.Helper()
	apiErr, ok := errors.AsType[*APIError](err)
	if !ok {
		t.Fatalf("error = %v, want *APIError", err)
	}
	return apiErr.Status
}

func TestAdminSettingsValidationIncludesEnvironmentManagedValues(t *testing.T) {
	newHandler := func() (*AdminHandler, *fakeServerSettingsStore) {
		settings := &fakeServerSettingsStore{values: map[string]string{
			"watchsync.simkl.client_id": "configured-client-id",
		}}
		return &AdminHandler{
			SettingsRepo: settings,
			BootstrapSensitiveConfigured: map[string]bool{
				"watchsync.simkl.client_secret": true,
			},
			BootstrapSensitiveValues: map[string]string{
				"watchsync.simkl.client_secret": "clawrouter-e2e-secret",
			},
		}, settings
	}

	t.Run("batch update", func(t *testing.T) {
		handler, settings := newHandler()
		req := httptest.NewRequest(
			http.MethodPut,
			"/admin/settings",
			strings.NewReader(`{"values":{"branding.server_name":"Casa"}}`),
		)
		rec := httptest.NewRecorder()

		handler.HandleUpdateSettings(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		if settings.values["branding.server_name"] != "Casa" {
			t.Fatalf("branding.server_name = %q, want Casa", settings.values["branding.server_name"])
		}
	})

	t.Run("single update", func(t *testing.T) {
		handler, settings := newHandler()
		req := httptest.NewRequest(
			http.MethodPut,
			"/admin/settings/branding.server_name",
			strings.NewReader(`{"value":"Casa"}`),
		)
		req = withChiParam(req, "key", "branding.server_name")
		rec := httptest.NewRecorder()

		handler.HandleUpdateSetting(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		if settings.values["branding.server_name"] != "Casa" {
			t.Fatalf("branding.server_name = %q, want Casa", settings.values["branding.server_name"])
		}
	})
}

func TestAdminUpdateSettingsRejectsEnvironmentManagedSetting(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{}}
	handler := &AdminHandler{
		SettingsRepo: settings,
		BootstrapSensitiveConfigured: map[string]bool{
			"clientip.trusted_proxies": true,
		},
	}
	req := httptest.NewRequest(
		http.MethodPut,
		"/admin/settings",
		strings.NewReader(`{"values":{"clientip.trusted_proxies":"10.0.0.0/8"}}`),
	)
	rec := httptest.NewRecorder()

	handler.HandleUpdateSettings(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if settings.setManyCalls != 0 {
		t.Fatalf("SetMany calls = %d, want 0", settings.setManyCalls)
	}
}

func TestAdminUpdateSettingsCommitsOneValidatedBatch(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{}}
	restartStatus := NewServerRestartStatusTracker()
	handler := &AdminHandler{SettingsRepo: settings, RestartStatus: restartStatus}
	req := httptest.NewRequest(
		http.MethodPut,
		"/admin/settings",
		strings.NewReader(`{"values":{"database.max_connections":" 40 ","branding.server_name":"Casa"}}`),
	)
	rec := httptest.NewRecorder()

	handler.HandleUpdateSettings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if settings.setManyCalls != 1 {
		t.Fatalf("SetMany calls = %d, want 1", settings.setManyCalls)
	}
	if settings.values["database.max_connections"] != "40" ||
		settings.values["branding.server_name"] != "Casa" {
		t.Fatalf("stored values = %#v", settings.values)
	}
	var response updateSettingsResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !response.RestartRequired ||
		len(response.RestartRequiredKeys) != 1 ||
		response.RestartRequiredKeys[0] != "database.max_connections" {
		t.Fatalf("response = %#v", response)
	}
}

func TestAdminUpdateSettingsRejectsWholeBatchBeforeWrite(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{"branding.server_name": "Silo"}}
	handler := &AdminHandler{SettingsRepo: settings}
	req := httptest.NewRequest(
		http.MethodPut,
		"/admin/settings",
		strings.NewReader(`{"values":{"branding.server_name":"Casa","database.max_connections":"0"}}`),
	)
	rec := httptest.NewRecorder()

	handler.HandleUpdateSettings(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if settings.setManyCalls != 0 {
		t.Fatalf("SetMany calls = %d, want 0", settings.setManyCalls)
	}
	if settings.values["branding.server_name"] != "Silo" {
		t.Fatalf("valid sibling value was partially persisted: %#v", settings.values)
	}
}

func TestAdminUpdateSettingValidatesRoutingAgainstStoredPeer(t *testing.T) {
	for _, test := range []struct {
		name      string
		storedKey string
		stored    string
		key       string
		value     string
	}{
		{
			name: "remux execution against proxy-only egress", storedKey: config.PlaybackRoutingRemuxEgressSettingKey,
			stored: string(config.PlaybackEgressProxyOnly), key: config.PlaybackRoutingRemuxExecutionSettingKey,
			value: string(config.PlaybackExecutionAPIOnly),
		},
		{
			name: "remux egress against API-only execution", storedKey: config.PlaybackRoutingRemuxExecutionSettingKey,
			stored: string(config.PlaybackExecutionAPIOnly), key: config.PlaybackRoutingRemuxEgressSettingKey,
			value: string(config.PlaybackEgressProxyOnly),
		},
		{
			name: "video execution against proxy-only egress", storedKey: config.PlaybackRoutingVideoTranscodeEgressSettingKey,
			stored: string(config.PlaybackEgressProxyOnly), key: config.PlaybackRoutingVideoTranscodeExecutionSettingKey,
			value: string(config.PlaybackExecutionAPIOnly),
		},
		{
			name: "video egress against API-only execution", storedKey: config.PlaybackRoutingVideoTranscodeExecutionSettingKey,
			stored: string(config.PlaybackExecutionAPIOnly), key: config.PlaybackRoutingVideoTranscodeEgressSettingKey,
			value: string(config.PlaybackEgressProxyOnly),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings := &fakeServerSettingsStore{values: map[string]string{test.storedKey: test.stored}}
			handler := &AdminHandler{SettingsRepo: settings}
			request := httptest.NewRequest(
				http.MethodPut,
				"/admin/settings/"+test.key,
				strings.NewReader(`{"value":"`+test.value+`"}`),
			)
			request = withChiParam(request, "key", test.key)
			recorder := httptest.NewRecorder()

			handler.HandleUpdateSetting(recorder, request)

			if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), `"error":"invalid_settings"`) {
				t.Fatalf("response = %d %s, want invalid-settings rejection", recorder.Code, recorder.Body.String())
			}
			if settings.atomicCalls != 1 || settings.setManyCalls != 0 {
				t.Fatalf("atomic calls=%d writes=%d, want 1 and 0", settings.atomicCalls, settings.setManyCalls)
			}
			if _, exists := settings.values[test.key]; exists {
				t.Fatalf("invalid routing setting was persisted: %#v", settings.values)
			}
			if _, err := config.LoadFromDB(settings.values); err != nil {
				t.Fatalf("rejected write left restart-invalid settings: %v", err)
			}
		})
	}
}

func TestAdminUpdateSettingCanRepairLegacyInvalidRoutingPair(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{
		config.PlaybackRoutingRemuxExecutionSettingKey: string(config.PlaybackExecutionAPIOnly),
		config.PlaybackRoutingRemuxEgressSettingKey:    string(config.PlaybackEgressProxyOnly),
	}}
	handler := &AdminHandler{SettingsRepo: settings}
	request := httptest.NewRequest(
		http.MethodPut,
		"/admin/settings/"+config.PlaybackRoutingRemuxExecutionSettingKey,
		strings.NewReader(`{"value":"worker_only"}`),
	)
	request = withChiParam(request, "key", config.PlaybackRoutingRemuxExecutionSettingKey)
	recorder := httptest.NewRecorder()

	handler.HandleUpdateSetting(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("response = %d %s, want repair accepted", recorder.Code, recorder.Body.String())
	}
	if _, err := config.LoadFromDB(settings.values); err != nil {
		t.Fatalf("repaired settings are restart-invalid: %v", err)
	}
}

func TestAdminGenericSettingsRoutesRejectUnsafeRateLimitValues(t *testing.T) {
	t.Run("batch", func(t *testing.T) {
		settings := &fakeServerSettingsStore{values: map[string]string{}}
		handler := &AdminHandler{SettingsRepo: settings}
		req := httptest.NewRequest(
			http.MethodPut,
			"/admin/settings",
			strings.NewReader(`{"values":{"ratelimit.global.requests_per_second":"1e308"}}`),
		)
		rec := httptest.NewRecorder()

		handler.HandleUpdateSettings(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
		}
		if settings.setManyCalls != 0 || settings.setCalls != 0 {
			t.Fatalf("invalid rate wrote settings: SetMany=%d Set=%d", settings.setManyCalls, settings.setCalls)
		}
	})

	t.Run("single", func(t *testing.T) {
		settings := &fakeServerSettingsStore{values: map[string]string{}}
		handler := &AdminHandler{SettingsRepo: settings}
		req := httptest.NewRequest(
			http.MethodPut,
			"/admin/settings/ratelimit.global.requests_per_second",
			strings.NewReader(`{"value":"1e308"}`),
		)
		req = withChiParam(req, "key", "ratelimit.global.requests_per_second")
		rec := httptest.NewRecorder()

		handler.HandleUpdateSetting(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
		}
		if settings.setManyCalls != 0 || settings.setCalls != 0 {
			t.Fatalf("invalid rate wrote settings: SetMany=%d Set=%d", settings.setManyCalls, settings.setCalls)
		}
	})
}

func TestAdminSettingsRejectClearingOnlyRedisTransport(t *testing.T) {
	newStore := func() *fakeServerSettingsStore {
		return &fakeServerSettingsStore{values: map[string]string{
			"ratelimit.backend": "redis",
			"redis.url":         "redis://cache.example.invalid:6379",
		}}
	}

	t.Run("batch", func(t *testing.T) {
		settings := newStore()
		handler := &AdminHandler{SettingsRepo: settings}
		req := httptest.NewRequest(
			http.MethodPut,
			"/admin/settings",
			strings.NewReader(`{"values":{"redis.url":""}}`),
		)
		rec := httptest.NewRecorder()

		handler.HandleUpdateSettings(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
		}
		if settings.setManyCalls != 0 || settings.values["redis.url"] == "" {
			t.Fatalf("invalid clear was persisted: calls=%d values=%#v", settings.setManyCalls, settings.values)
		}
	})

	t.Run("single", func(t *testing.T) {
		settings := newStore()
		handler := &AdminHandler{SettingsRepo: settings}
		req := httptest.NewRequest(
			http.MethodPut,
			"/admin/settings/redis.url",
			strings.NewReader(`{"value":""}`),
		)
		req = withChiParam(req, "key", "redis.url")
		rec := httptest.NewRecorder()

		handler.HandleUpdateSetting(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
		}
		if settings.setCalls != 0 || settings.values["redis.url"] == "" {
			t.Fatalf("invalid clear was persisted: calls=%d values=%#v", settings.setCalls, settings.values)
		}
	})

	t.Run("bootstrap Redis URL", func(t *testing.T) {
		settings := newStore()
		handler := &AdminHandler{
			SettingsRepo:            settings,
			RedisBootstrapAvailable: true,
		}
		req := httptest.NewRequest(
			http.MethodPut,
			"/admin/settings",
			strings.NewReader(`{"values":{"redis.url":""}}`),
		)
		rec := httptest.NewRecorder()

		handler.HandleUpdateSettings(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		if settings.setManyCalls != 1 || settings.values["redis.url"] != "" {
			t.Fatalf("clear with bootstrap transport was not persisted: calls=%d values=%#v", settings.setManyCalls, settings.values)
		}
	})
}

func TestAdminUpdateSettingsSkipsFunctionalNoOp(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{}}
	handler := &AdminHandler{SettingsRepo: settings, RestartStatus: NewServerRestartStatusTracker()}
	req := httptest.NewRequest(
		http.MethodPut,
		"/admin/settings",
		strings.NewReader(`{"values":{"database.max_connections":"20"}}`),
	)
	rec := httptest.NewRecorder()

	handler.HandleUpdateSettings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if settings.setManyCalls != 0 {
		t.Fatalf("SetMany calls = %d, want 0 for an effective-default no-op", settings.setManyCalls)
	}
	var response updateSettingsResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.RestartRequired || len(response.RestartRequiredKeys) != 0 {
		t.Fatalf("no-op response requested restart: %#v", response)
	}
}

func TestAdminUpdateSettingsReturnsEffectiveDefaultAfterClear(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{"branding.server_name": "Casa"}}
	var callbackValue string
	handler := &AdminHandler{
		SettingsRepo: settings,
		OnServerSettingUpdated: func(_ context.Context, _ string, value string) {
			callbackValue = value
		},
	}
	req := httptest.NewRequest(
		http.MethodPut,
		"/admin/settings",
		strings.NewReader(`{"values":{"branding.server_name":""}}`),
	)
	rec := httptest.NewRecorder()

	handler.HandleUpdateSettings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var response updateSettingsResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Values["branding.server_name"] != "Vio" {
		t.Fatalf("response values = %#v, want effective default", response.Values)
	}
	if settings.values["branding.server_name"] != "" {
		t.Fatalf("stored value = %q, want cleared override", settings.values["branding.server_name"])
	}
	if callbackValue != "Vio" {
		t.Fatalf("callback value = %q, want effective default Vio", callbackValue)
	}
}

func TestAdminUpdateSettingPersistsClearWhenOverrideEqualsDefault(t *testing.T) {
	settings := &fakeServerSettingsStore{values: map[string]string{"branding.server_name": "Silo"}}
	handler := &AdminHandler{SettingsRepo: settings}
	req := httptest.NewRequest(
		http.MethodPut,
		"/admin/settings/branding.server_name",
		strings.NewReader(`{"value":""}`),
	)
	req = withChiParam(req, "key", "branding.server_name")
	rec := httptest.NewRecorder()

	handler.HandleUpdateSetting(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if settings.setManyCalls != 1 {
		t.Fatalf("atomic writes = %d, want 1 for explicit clear", settings.setManyCalls)
	}
	if settings.values["branding.server_name"] != "" {
		t.Fatalf("stored value = %q, want cleared override", settings.values["branding.server_name"])
	}
	var response adminSettingResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Value != "Vio" || response.RestartRequired {
		t.Fatalf("response = %#v, want unchanged effective default without restart", response)
	}
}

func TestAdminUpdateSettingPreservesLegacyPairedWriteFlow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial map[string]string
		key     string
		value   string
	}{
		{
			name:  "establish first half of pair",
			key:   "s3.public_endpoint",
			value: "https://s3.example.invalid",
		},
		{
			name: "unrelated update with legacy partial pair",
			initial: map[string]string{
				"s3.public_endpoint": "https://s3.example.invalid",
			},
			key:   "branding.server_name",
			value: "Casa",
		},
		{
			name: "clear first half of pair",
			initial: map[string]string{
				"watchsync.simkl.client_id":     "configured-client-id",
				"watchsync.simkl.client_secret": "clawrouter-e2e-secret",
			},
			key:   "watchsync.simkl.client_id",
			value: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeServerSettingsStore{values: tc.initial}
			if settings.values == nil {
				settings.values = map[string]string{}
			}
			handler := &AdminHandler{SettingsRepo: settings}
			req := httptest.NewRequest(
				http.MethodPut,
				"/admin/settings/"+tc.key,
				strings.NewReader(`{"value":"`+tc.value+`"}`),
			)
			req = withChiParam(req, "key", tc.key)
			rec := httptest.NewRecorder()

			handler.HandleUpdateSetting(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if settings.values[tc.key] != tc.value {
				t.Fatalf("stored %s = %q, want %q", tc.key, settings.values[tc.key], tc.value)
			}
		})
	}
}

func (f *fakeServerSettingsStore) GetAll(context.Context) (map[string]string, error) {
	cloned := make(map[string]string, len(f.values))
	for key, value := range f.values {
		cloned[key] = value
	}
	return cloned, nil
}

func TestAdminGetEffectiveSettingsReturnsRuntimeDefaultsAndRedactsSecrets(t *testing.T) {
	handler := &AdminHandler{
		SettingsRepo: &fakeServerSettingsStore{values: map[string]string{
			"server.log_level":         "debug",
			"tmdb.api_key":             "never-return-this",
			"clientip.trusted_proxies": "10.0.0.0/8",
		}},
		BootstrapSensitiveConfigured: map[string]bool{
			"clientip.trusted_proxies": true,
			"redis.url":                true,
		},
		BootstrapSensitiveValues: map[string]string{
			"clientip.trusted_proxies": "192.0.2.0/24, 2001:db8::/32",
			"redis.url":                "redis://private.example.invalid:6379",
		},
	}

// A check draft selects a provider by id, so a stored key reaches only the
// address saved with it. A draft cannot substitute its own registry.
func TestHandleCheckSettingsConnectionAIUsesOnlyStoredProviders(t *testing.T) {
	originalAI, originalEmbeddings := newAdminAISettingsCheckClient, newAdminEmbeddingsSettingsCheckClient
	t.Cleanup(func() {
		newAdminAISettingsCheckClient, newAdminEmbeddingsSettingsCheckClient = originalAI, originalEmbeddings
	})
	var capturedAI llm.Config
	var capturedEmbeddings embeddings.ClientConfig
	newAdminAISettingsCheckClient = func(cfg llm.Config) aiSettingsCheckClient {
		capturedAI = cfg
		return &fakeAISettingsCheckClient{transcribe: func(context.Context, llm.TranscribeRequest) (*llm.Transcription, error) {
			return &llm.Transcription{Segments: []llm.TranscriptionSegment{{Start: 0, End: 1, Text: "Subtitle test."}}}, nil
		}}
	}
	newAdminEmbeddingsSettingsCheckClient = func(cfg embeddings.ClientConfig) embeddingsSettingsCheckClient {
		capturedEmbeddings = cfg
		return &fakeEmbeddingsSettingsCheckClient{embed: func(context.Context, []string) ([][]float32, error) {
			return [][]float32{make([]float32, 8)}, nil
		}}
	}
	both := []config.AICapability{config.AICapabilityChat, config.AICapabilityEmbeddings, config.AICapabilitySpeech}
	stored := map[string]string{
		config.AIProvidersSettingKey: testAIProviders(t,
			config.AIProvider{ID: "saved", Type: config.AIProviderCustom, Name: "Saved", BaseURL: "https://saved.example.test", APIKey: "saved-secret", Capabilities: both},
			config.AIProvider{ID: "other", Type: config.AIProviderCustom, Name: "Other", BaseURL: "https://other.example.test", APIKey: "other-secret", Capabilities: both},
			config.AIProvider{ID: "openai", Type: config.AIProviderOpenAI, Name: "OpenAI", BaseURL: "https://api.openai.com", APIKey: "openai-secret", Capabilities: both},
		),
		config.AITextProviderSettingKey:    "saved",
		config.AISpeechProviderSettingKey:  "saved",
		config.EmbeddingProviderSettingKey: "saved",
		"ai.chat_model":                    "chat-model",
		"ai.asr_model":                     "whisper-model",
		"recommendations.embedding_model":  "embed-model",
		// Rows older builds wrote are no longer read.
		"recommendations.embedding_base_url":   "https://legacy.example.test",
		"recommendations.embedding_auth_token": "legacy-secret",
	}
	forged := testAIProviders(t, config.AIProvider{ID: "saved", Type: config.AIProviderCustom, Name: "Saved", BaseURL: "https://attacker.example.test", Capabilities: both})
	for _, tc := range []struct {
		name, kind, wantURL, wantKey, wantTier string
		values                                 map[string]string
	}{
		{name: "text uses the bound provider", kind: "ai_chat", wantURL: "https://saved.example.test", wantKey: "saved-secret"},
		{name: "text draft switches provider", kind: "ai_chat", values: map[string]string{config.AITextProviderSettingKey: "other"}, wantURL: "https://other.example.test", wantKey: "other-secret"},
		{name: "text draft registry ignored", kind: "ai_chat", values: map[string]string{config.AIProvidersSettingKey: forged}, wantURL: "https://saved.example.test", wantKey: "saved-secret"},
		{name: "OpenAI draft tier", kind: "ai_chat", values: map[string]string{config.AITextProviderSettingKey: "openai", config.AIServiceTierSettingKey: "ultrafast"}, wantURL: "https://api.openai.com", wantKey: "openai-secret", wantTier: "ultrafast"},
		{name: "other provider ignores tier", kind: "ai_chat", values: map[string]string{config.AIServiceTierSettingKey: "priority"}, wantURL: "https://saved.example.test", wantKey: "saved-secret"},
		{name: "speech uses the bound provider", kind: "ai_transcription", wantURL: "https://saved.example.test", wantKey: "saved-secret"},
		{name: "speech draft switches provider", kind: "ai_transcription", values: map[string]string{config.AISpeechProviderSettingKey: "other"}, wantURL: "https://other.example.test", wantKey: "other-secret"},
		{name: "speech draft registry ignored", kind: "ai_transcription", values: map[string]string{config.AIProvidersSettingKey: forged}, wantURL: "https://saved.example.test", wantKey: "saved-secret"},
		{name: "embeddings use the bound provider", kind: "recommendations_embedding", wantURL: "https://saved.example.test", wantKey: "saved-secret"},
		{name: "embeddings draft switches provider", kind: "recommendations_embedding", values: map[string]string{config.EmbeddingProviderSettingKey: "other"}, wantURL: "https://other.example.test", wantKey: "other-secret"},
		{name: "embeddings draft registry ignored", kind: "recommendations_embedding", values: map[string]string{config.AIProvidersSettingKey: forged}, wantURL: "https://saved.example.test", wantKey: "saved-secret"},
		{name: "embeddings draft legacy endpoint ignored", kind: "recommendations_embedding", values: map[string]string{"recommendations.embedding_base_url": "https://attacker.example.test"}, wantURL: "https://saved.example.test", wantKey: "saved-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capturedAI, capturedEmbeddings = llm.Config{}, embeddings.ClientConfig{}
			handler := &AdminHandler{SettingsRepo: &fakeServerSettingsStore{values: maps.Clone(stored)}}
			dirty := make([]string, 0, len(tc.values))
			for key := range tc.values {
				dirty = append(dirty, key)
			}
			rec := performSettingsCheckRequest(t, handler, "/admin/settings/check/"+tc.kind, map[string]any{"values": tc.values, "dirty_keys": dirty})
			var response connectionCheckResponse
			if err := json.NewDecoder(rec.Body).Decode(&response); err != nil || !response.Success {
				t.Fatalf("response = %+v, %v", response, err)
			}
			gotURL, gotKey := capturedAI.BaseURL, capturedAI.APIKey
			switch tc.kind {
			case "ai_transcription":
				gotURL, gotKey = capturedAI.ASRBaseURL, capturedAI.ASRAPIKey
			case "recommendations_embedding":
				gotURL, gotKey = capturedEmbeddings.BaseURL, capturedEmbeddings.APIKey
			}
			if gotURL != tc.wantURL || gotKey != tc.wantKey {
				t.Fatalf("checked %q with %q, want %q with %q", gotURL, gotKey, tc.wantURL, tc.wantKey)
			}
			if capturedAI.ServiceTier != tc.wantTier {
				t.Fatalf("checked service tier %q, want %q", capturedAI.ServiceTier, tc.wantTier)
			}
		})
	}
}

// A sensitive setting is never read back, and a write of one answers without
// the value.
func TestAdminSettingsSensitiveValuesStayOutOfResponses(t *testing.T) {
	const key = "watchsync.simkl.client_secret"
	handler := &AdminHandler{SettingsRepo: &fakeServerSettingsStore{values: map[string]string{key: "stored-watch-provider-secret"}}}
	_, err := handler.ReadAdminSetting(t.Context(), key)
	requireAdminError(t, err, http.StatusNotFound, "")

			req := httptest.NewRequest(http.MethodGet, "/admin/settings/"+key, nil)
			req = withChiParam(req, "key", key)
			rec := httptest.NewRecorder()

			handler.HandleGetSetting(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), storedSecret) {
				t.Fatalf("response leaked sensitive value: %s", rec.Body.String())
			}
		})
	}
}
