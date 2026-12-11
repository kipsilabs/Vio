package abs

import "net/http"

// Principal is who an ABS sign-in authenticated.
type Principal struct {
	UserID string
	// ProfileID is empty only for an account that has no profiles.
	ProfileID   string
	DisplayName string
	// PINRevision is the profile's PIN revision, read before its PIN was
	// checked. Tokens carry it so a later PIN change ends them (see
	// ProfileVerifier).
	PINRevision int64
	// LoginSessionID is the login session the credential check opened. A
	// sign-out everywhere revokes it, so the sign-in's tokens are stored
	// only while it is live.
	LoginSessionID string
	// APIKeyID is the Silo API key the request authenticated with; 0 for a
	// signed-in ABS token.
	APIKeyID int64
}

type ctxAuth struct {
	UserID    string
	ProfileID string
	// PINRevision is the token's pin_rev claim; nil when it has none.
	PINRevision *int64
	JTI         string
	Token       string // raw bearer token
	// APIKeyID is the Silo API key the request authenticated with; 0 for an
	// ABS token.
	APIKeyID int64
}

// absAuthFrom extracts ABS auth from the request context. Returns (zero, false)
// when bearerAuth middleware hasn't run (unauthenticated routes).
func absAuthFrom(r *http.Request) (ctxAuth, bool) {
	a, ok := r.Context().Value(ctxKey{}).(ctxAuth)
	return a, ok
}
