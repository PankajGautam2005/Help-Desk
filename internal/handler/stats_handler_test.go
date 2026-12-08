package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/repository"
	"helpdesk/internal/service"
	"helpdesk/internal/testutil"

	"github.com/gin-gonic/gin"
)

type fakeStats struct{}

func (fakeStats) Snapshot(context.Context) (*repository.StatsSnapshot, error) {
	return &repository.StatsSnapshot{
		TicketsByStatus: map[string]int64{"open": 2},
		DraftsByState:   map[string]int64{"approved": 1},
	}, nil
}

func TestAdminStatsEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	users := testutil.NewMemUserStore()
	jwtMgr := service.NewJWTManager("access-secret", "refresh-secret", 15*time.Minute, time.Hour)
	r := gin.New()
	NewStatsHandler(service.NewStatsService(fakeStats{})).RegisterRoutes(r.Group("/api/v1"), middleware.Auth(jwtMgr))

	get := func(role model.UserRole) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/stats", nil)
		if role != "" {
			pair, err := jwtMgr.GenerateTokenPair(users.Add(string(role), string(role)+"@example.com", role))
			if err != nil {
				t.Fatalf("token: %v", err)
			}
			req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: expected 401, got %d", rec.Code)
	}
	for _, role := range []model.UserRole{model.RoleCustomer, model.RoleStaff} {
		if rec := get(role); rec.Code != http.StatusForbidden {
			t.Errorf("%s: expected 403, got %d", role, rec.Code)
		}
	}

	rec := get(model.RoleAdmin)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin: expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"stats"`, `"by_status":{"closed":0,"in_progress":0,"open":2,"resolved":0}`, `"approval_rate":1`, `"avg_first_reply_seconds":null`} {
		if !strings.Contains(body, want) {
			t.Errorf("response missing %s: %s", want, body)
		}
	}
}
