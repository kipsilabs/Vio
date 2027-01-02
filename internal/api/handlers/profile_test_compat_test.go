package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

func ptr[T any](value T) *T {
	return &value
}

func newAuthorizedProfileRequestWithRole(
	method, path, body, role, activeProfileID string,
) *http.Request {
	return newAuthorizedProfileRequestWithSession(method, path, body, role, activeProfileID, "")
}

func newAuthorizedProfileRequestWithSession(
	method, path, body, role, activeProfileID, sessionID string,
) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := apimw.SetClaims(context.Background(), &auth.Claims{
		UserID:    1,
		Role:      role,
		SessionID: sessionID,
		TokenType: auth.TokenTypeAccess,
	})
	if activeProfileID != "" {
		ctx = apimw.SetProfileID(ctx, activeProfileID)
	}
	return req.WithContext(ctx)
}

func withProfileRouteParam(req *http.Request, key, value string) *http.Request {
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add(key, value)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
}

func newEmptyProfileTestStore(t *testing.T) userstore.UserStore {
	return newProfileTestStoreWithSeed(t, false)
}
