package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/models"
)

// scopedKeyUserRepo records the writes an admin-user handler attempts so a
// blocked request can be distinguished from one that merely failed later.
type scopedKeyUserRepo struct {
	user    *models.User
	getErr  error
	created *models.CreateUserInput
	updated *models.UpdateUserInput
	deleted bool
	// promoteBeforeMutate makes the account an admin between the handler's
	// pre-checks and the locked write, as a concurrent promotion would.
	promoteBeforeMutate bool
	// updateErr, when set, is what Update returns.
	updateErr error
	// revoked records whether the last mutation asked to sign the account out.
	revoked bool
}

func (r *scopedKeyUserRepo) List(context.Context) ([]*models.User, error) {
	return []*models.User{r.user}, nil
}

func (r *scopedKeyUserRepo) ListPage(context.Context, int, int, string) ([]*models.User, error) {
	return []*models.User{r.user}, nil
}

func (r *scopedKeyUserRepo) Create(_ context.Context, input models.CreateUserInput) (*models.User, error) {
	r.created = &input
	return r.user, nil
}

func (r *scopedKeyUserRepo) Update(_ context.Context, _ int, input models.UpdateUserInput) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	r.updated = &input
	return nil
}

func (r *scopedKeyUserRepo) Delete(context.Context, int) error { return nil }

// MutateAdminAccount runs the handler's checks against the stored account the
// way the transactional repository does, without a transaction.
func (r *scopedKeyUserRepo) MutateAdminAccount(ctx context.Context, id int, _ int64, input *models.UpdateUserInput, validate func(*models.User, pgx.Tx) (bool, error)) (auth.AdminUserSnapshot, error) {
	current, err := r.GetByID(ctx, id)
	if err != nil {
		return auth.AdminUserSnapshot{}, err
	}
	if r.promoteBeforeMutate {
		current.Role = models.RoleAdmin
	}
	revoke, err := validate(current, nil)
	if err != nil {
		return auth.AdminUserSnapshot{User: current}, err
	}
	r.revoked = revoke
	if input == nil {
		r.deleted = true
		return auth.AdminUserSnapshot{User: current}, nil
	}
	return auth.AdminUserSnapshot{User: current}, r.Update(ctx, id, *input)
}

func (r *scopedKeyUserRepo) GetAdminSnapshot(ctx context.Context, id int) (auth.AdminUserSnapshot, error) {
	current, err := r.GetByID(ctx, id)
	return auth.AdminUserSnapshot{User: current}, err
}

func (r *scopedKeyUserRepo) GetByID(_ context.Context, id int) (*models.User, error) {
	if r.getErr != nil {
		return nil, r.getErr
	}
	if r.user != nil && id == r.user.ID {
		return r.user, nil
	}
	// Caller 1 is the server Owner, so the tests that use it exercise the
	// scoped-key rules rather than the Owner rules.
	if id == scopedKeyTestOwnerID {
		return &models.User{ID: id, Role: models.RoleAdmin, Enabled: true, IsOwner: true}, nil
	}
	return nil, auth.ErrNotFound
}

const scopedKeyTestOwnerID = 1

// newScopedKeyAdminHandler builds an AdminHandler whose target account has the
// given role, so the "target is already an admin" rule can be exercised.
func newScopedKeyAdminHandler(targetRole string) (*AdminHandler, *scopedKeyUserRepo) {
	repo := &scopedKeyUserRepo{user: &models.User{
		ID:          42,
		Username:    "ada",
		Email:       "ada@example.com",
		Role:        targetRole,
		Permissions: []string{},
		Enabled:     true,
		MaxProfiles: new(5),
	}}
	return &AdminHandler{
		userRepo:           repo,
		accountProvisioner: auth.NewAccountProvisioner(repo, nil),
	}, repo
}

// scopedKeyClaims is what RequireAuth builds for an API key carrying scopes.
func scopedKeyClaims() *auth.Claims {
	return &auth.Claims{
		UserID:       1,
		Role:         "admin",
		TokenType:    auth.TokenTypeAPIKey,
		APIKeyID:     9,
		APIKeyScopes: []string{auth.ScopeAdminUsers},
	}
}

func unscopedKeyClaims() *auth.Claims {
	return &auth.Claims{
		UserID:    1,
		Role:      "admin",
		TokenType: auth.TokenTypeAPIKey,
		APIKeyID:  9,
	}
}

func jwtAdminClaims() *auth.Claims {
	return &auth.Claims{UserID: 1, Role: "admin", TokenType: auth.TokenTypeAccess, SessionID: "s1"}
}

func decodeErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Error
}

func TestHandleCreateUserRejectsScopedAPIKeyEscalation(t *testing.T) {
	tests := []struct {
		name       string
		claims     *auth.Claims
		body       string
		wantStatus int
		wantCreate bool
	}{
		{
			name:       "scoped key cannot mint an admin",
			claims:     scopedKeyClaims(),
			body:       `{"username":"mallory","email":"m@example.com","password":"hunter2","role":"admin"}`,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "scoped key may provision an ordinary account",
			claims:     scopedKeyClaims(),
			body:       `{"username":"ada","email":"ada@example.com","password":"hunter2","role":"user"}`,
			wantStatus: http.StatusCreated,
			wantCreate: true,
		},
		{
			name:       "unscoped key keeps full access",
			claims:     unscopedKeyClaims(),
			body:       `{"username":"ada","email":"ada@example.com","password":"hunter2","role":"admin"}`,
			wantStatus: http.StatusCreated,
			wantCreate: true,
		},
		{
			name:       "jwt admin keeps full access",
			claims:     jwtAdminClaims(),
			body:       `{"username":"ada","email":"ada@example.com","password":"hunter2","role":"admin"}`,
			wantStatus: http.StatusCreated,
			wantCreate: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newScopedKeyAdminHandler("user")
			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users", strings.NewReader(tt.body))
			req = req.WithContext(apimw.SetClaims(req.Context(), tt.claims))
			rec := httptest.NewRecorder()

			h.HandleCreateUser(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus == http.StatusForbidden {
				if code := decodeErrorCode(t, rec); code != "insufficient_scope" {
					t.Fatalf("error code = %q, want insufficient_scope", code)
				}
			}
			if got := repo.created != nil; got != tt.wantCreate {
				t.Fatalf("user created = %v, want %v", got, tt.wantCreate)
			}
		})
	}
}
