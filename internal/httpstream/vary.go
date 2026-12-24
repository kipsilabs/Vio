package httpstream

import (
	"net/http"
	"strings"
)

// AddVary adds token to h's Vary field unless a Vary line already lists it,
// compared case-insensitively, or lists "*" (RFC 9110 12.5.5), so layers that
// each vary on the same field name it once.
//
// The compressor adds Accept-Encoding to every response whose coding it
// negotiates. It cannot do so on a 304, which carries no Content-Type to say
// whether the route negotiates, so a route whose 200 is negotiated calls
// AddVary(h, "Accept-Encoding") on its own 304: RFC 9110 15.4.5 has a 304
// carry the Vary its 200 would.
func AddVary(h http.Header, token string) {
	for _, line := range h.Values("Vary") {
		for v := range strings.SplitSeq(line, ",") {
			if v = strings.TrimSpace(v); v == "*" || strings.EqualFold(v, token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}
