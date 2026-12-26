package handlers

import (
	"context"

	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
)

// fakeAPIKeyStore records what the handler asked to store.
type fakeAPIKeyStore struct {
	createdScopes []string
	created       bool
}

func (s *fakeAPIKeyStore) Create(_ context.Context, userID int, label string, scopes []string) (*models.APIKey, error) {
	s.created = true
	s.createdScopes = scopes
	return &models.APIKey{ID: 1, UserID: userID, Label: label, Key: "sa_generated", RateTier: "standard", Scopes: scopes}, nil
}

func (s *fakeAPIKeyStore) CreateAsActor(ctx context.Context, _, userID int, label string, scopes []string) (*models.APIKey, error) {
	return s.Create(ctx, userID, label, scopes)
}

func (s *fakeAPIKeyStore) ListByUser(context.Context, int) ([]*models.APIKeyMetadataWithUsage, error) {
	return nil, nil
}

func (s *fakeAPIKeyStore) ListByUserAdmin(context.Context, int) ([]*models.APIKeyMetadataWithUsage, error) {
	return nil, nil
}

func (s *fakeAPIKeyStore) ListAll(context.Context) ([]*models.APIKeyMetadataWithUser, error) {
	return nil, nil
}

func (s *fakeAPIKeyStore) Delete(context.Context, int64, int) error   { return nil }
func (s *fakeAPIKeyStore) DeleteByAdmin(context.Context, int64) error { return nil }
func (s *fakeAPIKeyStore) UpdateTier(context.Context, int64, string) error {
	return nil
}

func createAPIKey(t *testing.T, body string) (*httptest.ResponseRecorder, *fakeAPIKeyStore) {
	t.Helper()
	return createAPIKeyAs(t, models.RoleAdmin, body)
}

func createAPIKeyAs(t *testing.T, role, body string) (*httptest.ResponseRecorder, *fakeAPIKeyStore) {
	t.Helper()
	store := &fakeAPIKeyStore{}
	h := NewAPIKeyHandler(store)
	// A household with no limited profile: the profile-less admin request
	// below keeps creating keys.
	h.Stores = householdGateStores{store: householdGateStore{}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys", strings.NewReader(body))
	req = req.WithContext(apimw.SetClaims(req.Context(), &auth.Claims{
		UserID:    7,
		Role:      role,
		TokenType: auth.TokenTypeAccess,
		SessionID: "s1",
	}))
	rec := httptest.NewRecorder()
	h.HandleCreateAPIKey(rec, req)
	return rec, store
}

func TestHandleCreateAPIKeyHonorsRequestedScopes(t *testing.T) {
	rec, store := createAPIKey(t, `{"label":"ci","scopes":["admin:access-groups:read","admin:users","admin:users"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}

	want := []string{auth.ScopeAdminAccessGroupsRead, auth.ScopeAdminUsers}
	if !reflect.DeepEqual(store.createdScopes, want) {
		t.Fatalf("stored scopes = %v, want %v (normalized: deduplicated and sorted)", store.createdScopes, want)
	}

	var resp apiKeyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !reflect.DeepEqual(resp.Scopes, want) {
		t.Fatalf("response scopes = %v, want %v", resp.Scopes, want)
	}
}

func TestHandleCreateAPIKeyRejectsUnknownScope(t *testing.T) {
	rec, store := createAPIKey(t, `{"label":"ci","scopes":["admin:everything"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
	if store.created {
		t.Fatal("an unknown scope must not create a key")
	}
}

// Only server admins create API keys (#1189 AC2). The role check runs before
// the body is read, so a regular account is refused even with a bad body.
func TestHandleCreateAPIKeyRequiresAdmin(t *testing.T) {
	for _, body := range []string{`{"label":"ci"}`, `{"label":""}`, `x`} {
		rec, store := createAPIKeyAs(t, models.RoleUser, body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("body %q: status = %d, want 403 (body %s)", body, rec.Code, rec.Body.String())
		}
		if store.created {
			t.Fatalf("body %q: a regular account must not create a key", body)
		}
	}
}

func (s *fakeAPIKeyStore) GetMetadataByID(context.Context, int64) (*models.APIKeyMetadata, error) {
	return nil, auth.ErrAPIKeyNotFound
}
func (s *fakeAPIKeyStore) ListAllPage(context.Context, *auth.APIKeyPageKey, int) ([]*models.APIKeyMetadataWithUser, bool, error) {
	return nil, false, nil
}
func (s *fakeAPIKeyStore) UpdateTierConditional(context.Context, int64, string, auth.APIKeyPrecondition) (*models.APIKeyMetadata, error) {
	return nil, auth.ErrAPIKeyNotFound
}
func (s *fakeAPIKeyStore) DeleteByAdminConditional(context.Context, int64, auth.APIKeyPrecondition) error {
	return auth.ErrAPIKeyNotFound
}
