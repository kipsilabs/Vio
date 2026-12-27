package jellycompat

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCompatMediaCacheControl: an authorized media response forbids shared
// storage and varies on the Jellyfin auth headers, and neither an existing
// Vary nor a handler-set Cache-Control is clobbered.
func TestCompatMediaCacheControl(t *testing.T) {
	handler := compatMediaCacheControl(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Vary", "Accept-Encoding")
		w.Header().Set("Cache-Control", "private, no-store, no-transform")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("bytes"))
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/Videos/1/stream", nil))

	if got := rec.Header().Get("Cache-Control"); got != "private, no-store, no-transform" {
		t.Errorf("Cache-Control = %q, want the handler's no-transform value", got)
	}
	if got := rec.Header().Get("CDN-Cache-Control"); got != "no-store" {
		t.Errorf("CDN-Cache-Control = %q, want no-store", got)
	}
	vary := strings.Join(rec.Header().Values("Vary"), ",")
	for _, field := range append([]string{"Accept-Encoding"}, compatAuthVaryHeaders...) {
		if !strings.Contains(vary, field) {
			t.Errorf("Vary = %q, want it to name %s", vary, field)
		}
	}
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "bytes" {
		t.Fatalf("response = %d %q, want the handler's 206 bytes", rec.Code, rec.Body.String())
	}
}

// TestCompatMediaCacheControlWithoutHeader: a handler that writes no header
// still gets the media headers, committed with its body.
func TestCompatMediaCacheControlWithoutHeader(t *testing.T) {
	handler := compatMediaCacheControl(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("m3u8"))
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/Videos/1/main.m3u8", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "m3u8" {
		t.Fatalf("response = %d %q, want 200 m3u8", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); !strings.HasPrefix(got, "private, no-store") {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
}
