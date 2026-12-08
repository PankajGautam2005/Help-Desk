package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"helpdesk/internal/model"
	"helpdesk/internal/repository"
)

type memUserStore struct {
	users  map[uint]*model.User
	byMail map[string]uint
	nextID uint
}

func newMemUserStore() *memUserStore {
	return &memUserStore{
		users:  make(map[uint]*model.User),
		byMail: make(map[string]uint),
		nextID: 1,
	}
}

func (m *memUserStore) Create(_ context.Context, user *model.User) error {
	if _, exists := m.byMail[user.Email]; exists {
		return repository.ErrConflict
	}
	copyUser := *user
	copyUser.ID = m.nextID
	copyUser.CreatedAt = time.Now().UTC()
	m.nextID++
	m.users[copyUser.ID] = &copyUser
	m.byMail[copyUser.Email] = copyUser.ID
	*user = copyUser
	return nil
}

func (m *memUserStore) FindByEmail(_ context.Context, email string) (*model.User, error) {
	id, ok := m.byMail[email]
	if !ok {
		return nil, repository.ErrNotFound
	}
	copyUser := *m.users[id]
	return &copyUser, nil
}

func (m *memUserStore) FindByID(_ context.Context, id uint) (*model.User, error) {
	u, ok := m.users[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	copyUser := *u
	return &copyUser, nil
}

func (m *memUserStore) List(_ context.Context) ([]model.User, error) {
	out := make([]model.User, 0, len(m.users))
	for _, u := range m.users {
		out = append(out, *u)
	}
	return out, nil
}

func (m *memUserStore) UpdateRole(_ context.Context, id uint, role model.UserRole) (*model.User, error) {
	u, ok := m.users[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	u.Role = role
	copyUser := *u
	return &copyUser, nil
}

func TestAuthServiceRegisterLoginRefreshAndRoleUpdate(t *testing.T) {
	ctx := context.Background()
	store := newMemUserStore()
	jwtMgr := NewJWTManager("access-secret", "refresh-secret", 15*time.Minute, time.Hour)
	svc := NewAuthService(store, jwtMgr)

	user, tokens, err := svc.Register(ctx, "Alice", "Alice@Example.com", "strongpass123")
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if user.Email != "alice@example.com" {
		t.Fatalf("expected normalized email, got %s", user.Email)
	}
	if user.Role != model.RoleCustomer {
		t.Fatalf("expected customer role, got %s", user.Role)
	}
	if user.PasswordHash == "strongpass123" || user.PasswordHash == "" {
		t.Fatal("expected hashed password")
	}
	if tokens.AccessToken == "" || tokens.RefreshToken == "" {
		t.Fatal("expected token pair")
	}

	// Duplicate registration fails
	if _, _, err := svc.Register(ctx, "Alice 2", "alice@example.com", "strongpass123"); !errors.Is(err, ErrEmailAlreadyExists) {
		t.Fatalf("expected ErrEmailAlreadyExists, got %v", err)
	}

	// Wrong password fails
	if _, _, err := svc.Login(ctx, "alice@example.com", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}

	// Valid login succeeds
	loggedIn, loginTokens, err := svc.Login(ctx, "ALICE@example.com", "strongpass123")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	if loggedIn.ID != user.ID || loginTokens.AccessToken == "" {
		t.Fatal("unexpected login result")
	}

	// Role update reflects on refresh
	const adminActorID = 999
	updated, err := svc.UpdateUserRole(ctx, adminActorID, user.ID, model.RoleStaff)
	if err != nil {
		t.Fatalf("UpdateUserRole failed: %v", err)
	}
	if updated.Role != model.RoleStaff {
		t.Fatalf("expected staff role, got %s", updated.Role)
	}

	refreshedUser, refreshedTokens, err := svc.Refresh(ctx, loginTokens.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if refreshedUser.Role != model.RoleStaff {
		t.Fatalf("expected refreshed user role staff, got %s", refreshedUser.Role)
	}
	claims, err := jwtMgr.VerifyAccessToken(refreshedTokens.AccessToken)
	if err != nil || claims.Role != model.RoleStaff {
		t.Fatalf("expected refreshed access token to carry staff role, got err=%v claims=%+v", err, claims)
	}

	// Invalid role rejected
	if _, err := svc.UpdateUserRole(ctx, adminActorID, user.ID, model.UserRole("owner")); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("expected ErrInvalidRole, got %v", err)
	}

	// Unknown email still fails with the generic error
	if _, _, err := svc.Login(ctx, "nobody@example.com", "strongpass123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for unknown email, got %v", err)
	}
}

func TestUpdateUserRoleRejectsSelfChange(t *testing.T) {
	ctx := context.Background()
	store := newMemUserStore()
	svc := NewAuthService(store, NewJWTManager("a", "r", time.Minute, time.Hour))

	admin, _, err := svc.EnsureAdmin(ctx, "Root", "root@example.com", "supersecret")
	if err != nil {
		t.Fatalf("EnsureAdmin failed: %v", err)
	}

	if _, err := svc.UpdateUserRole(ctx, admin.ID, admin.ID, model.RoleCustomer); !errors.Is(err, ErrCannotChangeOwnRole) {
		t.Fatalf("expected ErrCannotChangeOwnRole, got %v", err)
	}
	stored, _ := store.FindByID(ctx, admin.ID)
	if stored.Role != model.RoleAdmin {
		t.Fatalf("admin role must be unchanged, got %s", stored.Role)
	}
}

func TestEnsureAdmin(t *testing.T) {
	ctx := context.Background()
	store := newMemUserStore()
	svc := NewAuthService(store, NewJWTManager("a", "r", time.Minute, time.Hour))

	user, created, err := svc.EnsureAdmin(ctx, "Root", "Root@Example.com", "supersecret")
	if err != nil || !created {
		t.Fatalf("expected admin to be created, created=%v err=%v", created, err)
	}
	if user.Role != model.RoleAdmin || user.Email != "root@example.com" {
		t.Fatalf("unexpected admin: %+v", user)
	}

	// Second call is a no-op.
	again, created, err := svc.EnsureAdmin(ctx, "Root", "root@example.com", "supersecret")
	if err != nil || created || again.ID != user.ID {
		t.Fatalf("expected idempotent no-op, created=%v err=%v", created, err)
	}

	// Bootstrap admin can log in.
	if _, _, err := svc.Login(ctx, "root@example.com", "supersecret"); err != nil {
		t.Fatalf("bootstrap admin login failed: %v", err)
	}

	// An existing non-admin account with the configured email is never promoted.
	customer, _, err := svc.Register(ctx, "Eve", "eve@example.com", "strongpass123")
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	existing, created, err := svc.EnsureAdmin(ctx, "Root", "eve@example.com", "supersecret")
	if err != nil || created {
		t.Fatalf("expected existing account, created=%v err=%v", created, err)
	}
	if existing.ID != customer.ID || existing.Role != model.RoleCustomer {
		t.Fatalf("existing account must not be promoted: %+v", existing)
	}

	// Weak password is rejected.
	if _, _, err := svc.EnsureAdmin(ctx, "Root", "other@example.com", "short"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput, got %v", err)
	}
}
