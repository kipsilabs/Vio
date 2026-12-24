package abs

import (
	"net/http"
	"strings"
	"testing"
)

// A served byte response forbids shared caches and names the request headers
// that decide access, without dropping a Vary the handler already set.
func TestSetABSMediaNoStore(t *testing.T) {
	h := http.Header{}
	h.Set("Vary", "Accept-Encoding")
	setABSMediaNoStore(h, absMediaCacheControl, "Authorization", "Cookie")
	if got := h.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if h.Get("CDN-Cache-Control") != "no-store" || h.Get("Surrogate-Control") != "no-store" {
		t.Errorf("CDN/Surrogate = %q/%q", h.Get("CDN-Cache-Control"), h.Get("Surrogate-Control"))
	}
	vary := strings.Join(h.Values("Vary"), ",")
	for _, field := range []string{"Accept-Encoding", "Authorization", "Cookie"} {
		if !strings.Contains(vary, field) {
			t.Errorf("Vary = %q, want %s", vary, field)
		}
	}
	// Naming the same field twice does not repeat it.
	setABSMediaNoStore(h, absMediaCacheControl, "Authorization")
	if got := strings.Count(strings.Join(h.Values("Vary"), ","), "Authorization"); got != 1 {
		t.Errorf("Vary names Authorization %d times, want once", got)
	}
}
