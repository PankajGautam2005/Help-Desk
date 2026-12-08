package handler

import (
	"errors"
	"net/http"

	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

// StatsHandler serves admin analytics.
type StatsHandler struct {
	stats *service.StatsService
}

func NewStatsHandler(stats *service.StatsService) *StatsHandler {
	return &StatsHandler{stats: stats}
}

// RegisterRoutes mounts GET /admin/stats (admin only; the service enforces it as well).
func (h *StatsHandler) RegisterRoutes(rg *gin.RouterGroup, auth gin.HandlerFunc) {
	rg.GET("/admin/stats", auth, middleware.RequireRoles(model.RoleAdmin), h.Get)
}

func (h *StatsHandler) Get(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}

	stats, err := h.stats.Overview(c.Request.Context(), actor)
	if err != nil {
		if errors.Is(err, service.ErrForbidden) {
			respondError(c, http.StatusForbidden, err.Error())
			return
		}
		respondError(c, http.StatusInternalServerError, "failed to load statistics")
		return
	}

	c.JSON(http.StatusOK, gin.H{"stats": stats})
}
