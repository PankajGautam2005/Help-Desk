package middleware

import (
	"net/http"
	"slices"
	"strings"

	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

const authUserKey = "auth_user"

// AuthUser represents the authenticated principal extracted from a validated JWT.
type AuthUser struct {
	ID   uint
	Role model.UserRole
}

// Auth validates JWT Bearer access tokens and attaches the principal to the Gin context.
func Auth(jwtManager *service.JWTManager) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := strings.TrimSpace(c.GetHeader("Authorization"))
		if header == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "missing authorization header",
			})
			return
		}

		parts := strings.SplitN(header, " ", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "invalid authorization header",
			})
			return
		}

		claims, err := jwtManager.VerifyAccessToken(strings.TrimSpace(parts[1]))
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "invalid or expired token",
			})
			return
		}

		c.Set(authUserKey, AuthUser{
			ID:   claims.UserID,
			Role: claims.Role,
		})
		c.Next()
	}
}

// RequireRoles restricts access to users whose role matches one of the allowed roles.
func RequireRoles(roles ...model.UserRole) gin.HandlerFunc {
	return func(c *gin.Context) {
		user, ok := GetAuthUser(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "authentication required",
			})
			return
		}

		if !slices.Contains(roles, user.Role) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "insufficient permissions",
			})
			return
		}

		c.Next()
	}
}

// GetAuthUser extracts the authenticated user from Gin context.
func GetAuthUser(c *gin.Context) (AuthUser, bool) {
	val, ok := c.Get(authUserKey)
	if !ok {
		return AuthUser{}, false
	}
	user, ok := val.(AuthUser)
	return user, ok
}
