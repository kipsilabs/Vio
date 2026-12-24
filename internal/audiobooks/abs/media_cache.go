package abs

import (
	"net/http"

	"github.com/Silo-Server/silo-server/internal/httpstream"
)

// absMediaCacheControl forbids shared and private caches from storing bytes
// served under an item's access check.
const absMediaCacheControl = "private, no-store"

// setABSMediaNoStore marks an authorized ABS byte response non-cacheable by
// shared and private caches, adding any request headers that decide access to
// Vary without overwriting existing fields such as Accept-Encoding or Origin.
func setABSMediaNoStore(h http.Header, cacheControl string, varyHeaders ...string) {
	h.Set("Cache-Control", cacheControl)
	h.Set("CDN-Cache-Control", "no-store")
	h.Set("Surrogate-Control", "no-store")
	for _, field := range varyHeaders {
		httpstream.AddVary(h, field)
	}
}
