package handlers

import (
	"errors"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/blobstore"
)

func withURLParam(req *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

// Every setting the recorded identity is built from is locked, not only the
// backend selector: the local root, and for S3 the endpoint, bucket, and key
// prefix. An auto backend that resolved to local also may not gain a bucket,
// because that flips the resolution on restart.
func TestArtworkIdentityFieldsLockOnceStorageIsRecorded(t *testing.T) {
	putOne := func(h *AdminHandler, key, value string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/admin/settings/"+key, strings.NewReader(`{"value":"`+value+`"}`))
		h.HandleUpdateSetting(rec, withURLParam(req, "key", key))
		return rec
	}
	put := func(h *AdminHandler, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.HandleUpdateSettings(rec, httptest.NewRequest(http.MethodPut, "/admin/settings", strings.NewReader(body)))
		return rec
	}
	conflict := func(t *testing.T, name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "artwork_storage_locked") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	ok := func(t *testing.T, name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}

	local := func() *fakeServerSettingsStore {
		return &fakeServerSettingsStore{values: map[string]string{
			"artwork.storage_backend":    "local",
			blobstore.IdentitySettingKey: "local|/var/lib/silo/artwork",
		}}
	}
	conflict(t, "local path", putOne(&AdminHandler{SettingsRepo: local()}, "artwork.local_path", "/srv/artwork"))
	ok(t, "same local path", putOne(&AdminHandler{SettingsRepo: local()}, "artwork.local_path", "/var/lib/silo/artwork"))
	// An explicit local backend ignores the public bucket, so adding one is
	// allowed: the artwork location does not move.
	ok(t, "bucket under explicit local", put(&AdminHandler{SettingsRepo: local()},
		`{"values":{"s3.public_endpoint":"https://s3.example","s3.public_bucket":"media"}}`))

	// A private bucket owns avatars, diagnostics, and job artifacts on a local
	// backend too. Adding, changing, or removing one strands what the current
	// location holds, so it goes through a managed transition.
	conflict(t, "private bucket under local", put(&AdminHandler{SettingsRepo: local()},
		`{"values":{"s3.private_endpoint":"https://private-s3.example","s3.private_bucket":"private"}}`))
	localPrivate := func() *fakeServerSettingsStore {
		store := local()
		store.values["s3.private_endpoint"] = "https://private-s3.example"
		store.values["s3.private_bucket"] = "private"
		return store
	}
	conflict(t, "changed private bucket under local", putOne(&AdminHandler{SettingsRepo: localPrivate()}, "s3.private_bucket", "other-private"))
	conflict(t, "legacy operational bucket under local", putOne(&AdminHandler{SettingsRepo: local()}, "s3.operational_bucket", "legacy"))
	ok(t, "private credentials under local", putOne(&AdminHandler{SettingsRepo: localPrivate()}, "s3.private_region", "eu-central-1"))
	// A leftover endpoint or prefix with no bucket names no location, and a
	// prefix that normalizes to the same value names the same one.
	ok(t, "prefix without a bucket", putOne(&AdminHandler{SettingsRepo: local()}, "s3.private_key_prefix", "ops"))
	withPrefix := localPrivate()
	withPrefix.values["s3.private_key_prefix"] = "ops"
	ok(t, "equivalent prefix", putOne(&AdminHandler{SettingsRepo: withPrefix}, "s3.private_key_prefix", "ops/"))
	conflict(t, "changed prefix", putOne(&AdminHandler{SettingsRepo: localPrivate()}, "s3.private_key_prefix", "other"))
	// Restyling a value names the same store: host and bucket case do not
	// matter to S3, here or for the public keys below.
	ok(t, "private endpoint host case", putOne(&AdminHandler{SettingsRepo: localPrivate()}, "s3.private_endpoint", "https://PRIVATE-S3.example"))

	// A private bucket that holds data locks before any artwork is stored,
	// while the assets location stays free to choose.
	privateOnly := func() *fakeServerSettingsStore {
		return &fakeServerSettingsStore{values: map[string]string{
			"artwork.storage_backend":               "local",
			"s3.private_endpoint":                   "https://private-s3.example",
			"s3.private_bucket":                     "private",
			blobstore.OperationalIdentitySettingKey: "s3|https://private-s3.example|private|",
		}}
	}
	conflict(t, "recorded private bucket", putOne(&AdminHandler{SettingsRepo: privateOnly()}, "s3.private_bucket", "other-private"))
	ok(t, "unrecorded assets location", putOne(&AdminHandler{SettingsRepo: privateOnly()}, "artwork.local_path", "/srv/artwork"))

	autoLocal := &fakeServerSettingsStore{values: map[string]string{
		blobstore.IdentitySettingKey: "local|/var/lib/silo/artwork",
	}}
	conflict(t, "bucket under auto-local", put(&AdminHandler{SettingsRepo: autoLocal},
		`{"values":{"s3.public_endpoint":"https://s3.example","s3.public_bucket":"media"}}`))
	if autoLocal.values["s3.public_bucket"] != "" {
		t.Fatalf("rejected write persisted: %#v", autoLocal.values)
	}

	s3 := func() *fakeServerSettingsStore {
		return &fakeServerSettingsStore{values: map[string]string{
			"artwork.storage_backend":    "s3",
			"s3.public_endpoint":         "https://s3.example",
			"s3.public_bucket":           "artwork",
			"s3.public_key_prefix":       "cache",
			"s3.private_endpoint":        "https://private-s3.example",
			"s3.private_bucket":          "private",
			"s3.private_key_prefix":      "operations",
			blobstore.IdentitySettingKey: "s3|https://s3.example|artwork|cache",
		}}
	}
	for key, value := range map[string]string{
		"s3.public_endpoint":    "https://other.example",
		"s3.public_bucket":      "other",
		"s3.public_key_prefix":  "elsewhere",
		"s3.private_endpoint":   "https://other-private.example",
		"s3.private_bucket":     "other-private",
		"s3.private_key_prefix": "other-operations",
	} {
		conflict(t, key, putOne(&AdminHandler{SettingsRepo: s3()}, key, value))
	}
	// The identity does not include credentials or the read endpoint, so
	// rotating those stays allowed.
	ok(t, "read endpoint", putOne(&AdminHandler{SettingsRepo: s3()}, "s3.public_read_endpoint", "https://cdn.example"))
	ok(t, "public endpoint host case", putOne(&AdminHandler{SettingsRepo: s3()}, "s3.public_endpoint", "https://S3.example"))
	ok(t, "public bucket case", putOne(&AdminHandler{SettingsRepo: s3()}, "s3.public_bucket", "Artwork"))
	ok(t, "same bucket", put(&AdminHandler{SettingsRepo: s3()},
		`{"values":{"s3.public_endpoint":"https://s3.example","s3.public_bucket":"artwork","s3.public_key_prefix":"cache"}}`))
	// Clearing the bucket would resolve the s3 backend to nothing; that is an
	// identity change as well as an invalid configuration.
	if rec := putOne(&AdminHandler{SettingsRepo: s3()}, "s3.public_bucket", ""); rec.Code == http.StatusOK {
		t.Fatalf("clearing the recorded bucket: %d %s", rec.Code, rec.Body.String())
	}
	// Clearing the bucket would resolve the s3 backend to nothing.
	if err := single(s3(), "s3.public_bucket", ""); err == nil {
		t.Fatal("clearing the recorded bucket was accepted")
	}
}
