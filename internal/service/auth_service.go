package service

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"helpdesk/internal/model"
	"helpdesk/internal/repository"

	"golang.org/x/crypto/bcrypt"
)

var (
	ErrInvalidInput        = errors.New("invalid input")
	ErrInvalidCredentials  = errors.New("invalid email or password")
	ErrEmailAlreadyExists  = errors.New("email already registered")
	ErrUserNotFound        = errors.New("user not found")
	ErrInvalidRole         = errors.New("invalid role")
	ErrCannotChangeOwnRole = errors.New("admins cannot change their own role")
)

const minPasswordLength = 8

// dummyPasswordHash is compared against when a login email is unknown, so that
// unknown and known emails take roughly the same time (limits user enumeration).
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("helpdesk-dummy-password"), bcrypt.DefaultCost)

// UserStore defines the persistence operations required by AuthService.
type UserStore interface {
	Create(ctx context.Context, user *model.User) error
	FindByEmail(ctx context.Context, email string) (*model.User, error)
	FindByID(ctx context.Context, id uint) (*model.User, error)
	List(ctx context.Context) ([]model.User, error)
	UpdateRole(ctx context.Context, id uint, role model.UserRole) (*model.User, error)
}

// AuthService handles user registration, authentication, token refresh, and role management.
type AuthService struct {
	users UserStore
	jwt   *JWTManager
}

func NewAuthService(users UserStore, jwt *JWTManager) *AuthService {
	return &AuthService{
		users: users,
		jwt:   jwt,
	}
}

func (s *AuthService) Register(ctx context.Context, name, email, password string) (*model.User, *TokenPair, error) {
	// Self-registration always creates customers; staff/admin roles are granted by an admin.
	user, err := s.newUser(name, normalizeEmail(email), password, model.RoleCustomer)
	if err != nil {
		return nil, nil, err
	}

	if err := s.users.Create(ctx, user); err != nil {
		if errors.Is(err, repository.ErrConflict) {
			return nil, nil, ErrEmailAlreadyExists
		}
		return nil, nil, err
	}

	tokens, err := s.jwt.GenerateTokenPair(user)
	if err != nil {
		return nil, nil, err
	}

	return user, tokens, nil
}

func (s *AuthService) Login(ctx context.Context, email, password string) (*model.User, *TokenPair, error) {
	cleanEmail := normalizeEmail(email)
	if cleanEmail == "" || password == "" {
		return nil, nil, ErrInvalidCredentials
	}

	user, err := s.users.FindByEmail(ctx, cleanEmail)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
			return nil, nil, ErrInvalidCredentials
		}
		return nil, nil, err
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, nil, ErrInvalidCredentials
	}

	tokens, err := s.jwt.GenerateTokenPair(user)
	if err != nil {
		return nil, nil, err
	}

	return user, tokens, nil
}

func (s *AuthService) Refresh(ctx context.Context, refreshToken string) (*model.User, *TokenPair, error) {
	claims, err := s.jwt.VerifyRefreshToken(refreshToken)
	if err != nil {
		return nil, nil, ErrInvalidToken
	}

	user, err := s.users.FindByID(ctx, claims.UserID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, nil, ErrInvalidToken
		}
		return nil, nil, err
	}

	tokens, err := s.jwt.GenerateTokenPair(user)
	if err != nil {
		return nil, nil, err
	}

	return user, tokens, nil
}

func (s *AuthService) GetProfile(ctx context.Context, userID uint) (*model.User, error) {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrUserNotFound
		}
		return nil, err
	}
	return user, nil
}

func (s *AuthService) ListUsers(ctx context.Context) ([]model.User, error) {
	return s.users.List(ctx)
}

// UpdateUserRole changes a user's role. actorID is the admin performing the change;
// admins may not change their own role, which guarantees at least one admin always remains.
func (s *AuthService) UpdateUserRole(ctx context.Context, actorID, userID uint, role model.UserRole) (*model.User, error) {
	if !role.IsValid() {
		return nil, ErrInvalidRole
	}
	if actorID == userID {
		return nil, ErrCannotChangeOwnRole
	}
	user, err := s.users.UpdateRole(ctx, userID, role)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrUserNotFound
		}
		return nil, err
	}
	return user, nil
}

// EnsureAdmin creates the bootstrap admin account if no user with that email exists.
// It returns created=true when a new account was made. An existing account with that
// email is never modified: promoting it could hand admin rights to whoever registered
// the address first, so the caller should log a warning when existing.Role != admin.
func (s *AuthService) EnsureAdmin(ctx context.Context, name, email, password string) (existing *model.User, created bool, err error) {
	cleanEmail := normalizeEmail(email)

	found, err := s.users.FindByEmail(ctx, cleanEmail)
	if err == nil {
		return found, false, nil
	}
	if !errors.Is(err, repository.ErrNotFound) {
		return nil, false, err
	}

	user, err := s.newUser(name, cleanEmail, password, model.RoleAdmin)
	if err != nil {
		return nil, false, err
	}
	if err := s.users.Create(ctx, user); err != nil {
		if errors.Is(err, repository.ErrConflict) {
			// Created concurrently by another instance; treat as existing.
			found, findErr := s.users.FindByEmail(ctx, cleanEmail)
			return found, false, findErr
		}
		return nil, false, err
	}
	return user, true, nil
}

// newUser validates input and builds a user with a bcrypt-hashed password.
func (s *AuthService) newUser(name, cleanEmail, password string, role model.UserRole) (*model.User, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	if _, err := mail.ParseAddress(cleanEmail); err != nil || cleanEmail == "" {
		return nil, fmt.Errorf("%w: valid email is required", ErrInvalidInput)
	}
	if len(password) < minPasswordLength {
		return nil, fmt.Errorf("%w: password must be at least %d characters", ErrInvalidInput, minPasswordLength)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	return &model.User{
		Name:         cleanName,
		Email:        cleanEmail,
		PasswordHash: string(hash),
		Role:         role,
	}, nil
}

func normalizeEmail(email string) string {
	return strings.TrimSpace(strings.ToLower(email))
}
