package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/repository"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

type stubUserStore struct {
	users  map[uint]*model.User
	byMail map[string]uint
	nextID uint
}

func newStubUserStore() *stubUserStore {
	return &stubUserStore{
		users:  make(map[uint]*model.User),
		byMail: make(map[string]uint),
		nextID: 1,
	}
}

func (s *stubUserStore) Create(_ context.Context, user *model.User) error {
	if _, ok := s.byMail[user.Email]; ok {
		return repository.ErrConflict
	}
	u := *user
	u.ID = s.nextID
	u.CreatedAt = time.Now().UTC()
	s.nextID++
	s.users[u.ID] = &u
	s.byMail[u.Email] = u.ID
	*user = u
	return nil
}

func (s *stubUserStore) FindByEmail(_ context.Context, email string) (*model.User, error) {
	id, ok := s.byMail[email]
	if !ok {
		return nil, repository.ErrNotFound
	}
	u := *s.users[id]
	return &u, nil
}

func (s *stubUserStore) FindByID(_ context.Context, id uint) (*model.User, error) {
	u, ok := s.users[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	copyU := *u
	return &copyU, nil
}

func (s *stubUserStore) List(_ context.Context) ([]model.User, error) {
	out := make([]model.User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, *u)
	}
	return out, nil
}

func (s *stubUserStore) UpdateRole(_ context.Context, id uint, role model.UserRole) (*model.User, error) {
	u, ok := s.users[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	u.Role = role
	copyU := *u
	return &copyU, nil
}

func TestAuthAndAdminHandlerFlows(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newStubUserStore()
	jwtMgr := service.NewJWTManager("access-secret", "refresh-secret", 15*time.Minute, time.Hour)
	authSvc := service.NewAuthService(store, jwtMgr)
	authHandler := NewAuthHandler(authSvc)
	adminHandler := NewAdminHandler(authSvc)

	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.POST("/auth/register", authHandler.Register)
	v1.POST("/auth/login", authHandler.Login)
	v1.POST("/auth/refresh", authHandler.Refresh)
	v1.GET("/auth/me", middleware.Auth(jwtMgr), authHandler.Me)

	admin := v1.Group("/admin")
	admin.Use(middleware.Auth(jwtMgr), middleware.RequireRoles(model.RoleAdmin))
	admin.GET("/users", adminHandler.ListUsers)
	admin.PATCH("/users/:id/role", adminHandler.UpdateUserRole)

	// 1. Register customer
	regBody := `{"name":"Bob","email":"bob@example.com","password":"password123"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(regBody))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "password_hash") || strings.Contains(rec.Body.String(), "PasswordHash") {
		t.Fatal("response must never expose password hash")
	}

	var regResp authResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("unmarshal register response: %v", err)
	}
	if regResp.User.Role != model.RoleCustomer {
		t.Fatalf("expected customer role, got %s", regResp.User.Role)
	}

	// 2. Get /me with access token
	recMe := httptest.NewRecorder()
	reqMe := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	reqMe.Header.Set("Authorization", "Bearer "+regResp.Tokens.AccessToken)
	r.ServeHTTP(recMe, reqMe)
	if recMe.Code != http.StatusOK {
		t.Fatalf("expected /me 200, got %d", recMe.Code)
	}

	// 3. Customer forbidden from admin endpoint
	recForbid := httptest.NewRecorder()
	reqForbid := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	reqForbid.Header.Set("Authorization", "Bearer "+regResp.Tokens.AccessToken)
	r.ServeHTTP(recForbid, reqForbid)
	if recForbid.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for customer on admin route, got %d", recForbid.Code)
	}

	// 4. Admin can list and update role
	adminUser := &model.User{ID: 99, Name: "Admin", Email: "admin@example.com", Role: model.RoleAdmin}
	adminTokens, err := jwtMgr.GenerateTokenPair(adminUser)
	if err != nil {
		t.Fatalf("GenerateTokenPair failed: %v", err)
	}

	recList := httptest.NewRecorder()
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	reqList.Header.Set("Authorization", "Bearer "+adminTokens.AccessToken)
	r.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin list users, got %d", recList.Code)
	}

	recRole := httptest.NewRecorder()
	reqRole := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/users/1/role", bytes.NewBufferString(`{"role":"staff"}`))
	reqRole.Header.Set("Content-Type", "application/json")
	reqRole.Header.Set("Authorization", "Bearer "+adminTokens.AccessToken)
	r.ServeHTTP(recRole, reqRole)
	if recRole.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin role update, got %d body=%s", recRole.Code, recRole.Body.String())
	}

	// Admin cannot change their own role
	recSelf := httptest.NewRecorder()
	reqSelf := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/users/99/role", bytes.NewBufferString(`{"role":"customer"}`))
	reqSelf.Header.Set("Content-Type", "application/json")
	reqSelf.Header.Set("Authorization", "Bearer "+adminTokens.AccessToken)
	r.ServeHTTP(recSelf, reqSelf)
	if recSelf.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for self role change, got %d body=%s", recSelf.Code, recSelf.Body.String())
	}

	// 5. Refresh token works
	recRefresh := httptest.NewRecorder()
	reqRefresh := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewBufferString(`{"refresh_token":"`+regResp.Tokens.RefreshToken+`"}`))
	reqRefresh.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recRefresh, reqRefresh)
	if recRefresh.Code != http.StatusOK {
		t.Fatalf("expected 200 on refresh, got %d body=%s", recRefresh.Code, recRefresh.Body.String())
	}
}
