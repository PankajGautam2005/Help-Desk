package handler

import (
	"errors"
	"net/http"
	"strconv"

	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

type AdminHandler struct {
	auth *service.AuthService
}

func NewAdminHandler(auth *service.AuthService) *AdminHandler {
	return &AdminHandler{auth: auth}
}

type updateRoleRequest struct {
	Role model.UserRole `json:"role" binding:"required"`
}

func (h *AdminHandler) ListUsers(c *gin.Context) {
	users, err := h.auth.ListUsers(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, "failed to list users")
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"users": toUserDTOs(users),
	})
}

func (h *AdminHandler) UpdateUserRole(c *gin.Context) {
	id64, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id64 == 0 {
		respondError(c, http.StatusBadRequest, "invalid user id")
		return
	}

	var req updateRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "role is required")
		return
	}

	actor, ok := middleware.GetAuthUser(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "authentication required")
		return
	}

	user, err := h.auth.UpdateUserRole(c.Request.Context(), actor.ID, uint(id64), req.Role)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidRole), errors.Is(err, service.ErrCannotChangeOwnRole):
			respondError(c, http.StatusBadRequest, err.Error())
		case errors.Is(err, service.ErrUserNotFound):
			respondError(c, http.StatusNotFound, err.Error())
		default:
			respondError(c, http.StatusInternalServerError, "failed to update user role")
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"user": toUserDTO(user),
	})
}
