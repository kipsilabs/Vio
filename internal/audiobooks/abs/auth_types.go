package abs

import (
	"context"
	"net/http"
)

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

// RequestCredential names the sign-in a request on this listener
// authenticated with: the JTI of its ABS access token, or the id of its Silo
// API key. ok is false outside an authenticated request. Stores that must
// re-check the caller's sign-in where they write (key minting) read it.
func RequestCredential(ctx context.Context) (jti string, apiKeyID int64, ok bool) {
	a, ok := ctx.Value(ctxKey{}).(ctxAuth)
	if !ok || (a.JTI == "" && a.APIKeyID == 0) {
		return "", 0, false
	}
	return a.JTI, a.APIKeyID, true
}

// absAuthFrom extracts ABS auth from the request context. Returns (zero, false)
// when bearerAuth middleware hasn't run (unauthenticated routes).
func absAuthFrom(r *http.Request) (ctxAuth, bool) {
	a, ok := r.Context().Value(ctxKey{}).(ctxAuth)
	return a, ok
}
