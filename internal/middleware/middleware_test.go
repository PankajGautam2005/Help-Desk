package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

func TestRequestIDMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID())
	r.GET("/ping", func(c *gin.Context) {
		c.String(http.StatusOK, GetRequestID(c))
	})

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get(RequestIDHeader) == "" || rec.Body.String() == "" {
		t.Fatalf("expected generated request id, header=%q body=%q", rec.Header().Get(RequestIDHeader), rec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req2.Header.Set(RequestIDHeader, "trace-123")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Header().Get(RequestIDHeader) != "trace-123" || rec2.Body.String() != "trace-123" {
		t.Fatalf("expected preserved request id, got %q", rec2.Body.String())
	}
}

func TestAuthAndRequireRolesMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	jwtMgr := service.NewJWTManager("access-secret", "refresh-secret", 15*time.Minute, time.Hour)

	custTokens, err := jwtMgr.GenerateTokenPair(&model.User{ID: 1, Role: model.RoleCustomer})
	if err != nil {
		t.Fatalf("GenerateTokenPair failed: %v", err)
	}
	adminTokens, err := jwtMgr.GenerateTokenPair(&model.User{ID: 2, Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("GenerateTokenPair failed: %v", err)
	}

	r := gin.New()
	r.GET("/admin", Auth(jwtMgr), RequireRoles(model.RoleAdmin), func(c *gin.Context) {
		u, _ := GetAuthUser(c)
		c.JSON(http.StatusOK, gin.H{"id": u.ID, "role": u.Role})
	})

	// Missing token -> 401
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Customer token -> 403
	reqCust := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqCust.Header.Set("Authorization", "Bearer "+custTokens.AccessToken)
	recCust := httptest.NewRecorder()
	r.ServeHTTP(recCust, reqCust)
	if recCust.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for customer, got %d", recCust.Code)
	}

	// Admin token -> 200
	reqAdmin := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqAdmin.Header.Set("Authorization", "Bearer "+adminTokens.AccessToken)
	recAdmin := httptest.NewRecorder()
	r.ServeHTTP(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin, got %d", recAdmin.Code)
	}
}

func TestRateLimiterMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(1000, 0)
	rl := NewRateLimiter(2, time.Minute)
	rl.nowFn = func() time.Time { return now }

	r := gin.New()
	r.Use(rl.Middleware())
	r.GET("/test", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.RemoteAddr = "192.0.2.1:1234"
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d expected 200, got %d", i+1, rec.Code)
		}
	}

	// 3rd request hits limit
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "/test", nil)
	req3.RemoteAddr = "192.0.2.1:1234"
	r.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec3.Code)
	}

	// Advance past window -> resets
	now = now.Add(61 * time.Second)
	rec4 := httptest.NewRecorder()
	req4 := httptest.NewRequest(http.MethodGet, "/test", nil)
	req4.RemoteAddr = "192.0.2.1:1234"
	r.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("expected 200 after window reset, got %d", rec4.Code)
	}
}

func TestMaxBodyBytes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(MaxBodyBytes(16))
	r.POST("/echo", func(c *gin.Context) {
		var v map[string]any
		if err := c.ShouldBindJSON(&v); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "bad json"})
			return
		}
		c.Status(http.StatusOK)
	})

	post := func(body string, chunked bool) int {
		req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if chunked {
			req.ContentLength = -1 // unknown length: the declared-size check can't help
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}

	if got := post(`{"a":"b"}`, false); got != http.StatusOK {
		t.Errorf("small body: expected 200, got %d", got)
	}
	if got := post(`{"a":"`+strings.Repeat("x", 100)+`"}`, false); got != http.StatusRequestEntityTooLarge {
		t.Errorf("declared oversize body: expected 413, got %d", got)
	}
	if got := post(`{"a":"`+strings.Repeat("x", 100)+`"}`, true); got != http.StatusBadRequest {
		t.Errorf("undeclared oversize body: expected the read to fail (400), got %d", got)
	}
}
