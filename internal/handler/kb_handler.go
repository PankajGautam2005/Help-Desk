package handler

import (
	"errors"
	"net/http"
	"time"

	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

type KBHandler struct {
	kb *service.KBService
}

func NewKBHandler(kb *service.KBService) *KBHandler {
	return &KBHandler{kb: kb}
}

// RegisterRoutes mounts the knowledge-base endpoints. auth must be the JWT middleware.
func (h *KBHandler) RegisterRoutes(rg *gin.RouterGroup, auth gin.HandlerFunc) {
	adminOnly := middleware.RequireRoles(model.RoleAdmin)

	g := rg.Group("/kb", auth)
	g.GET("", h.Search)
	g.GET("/:id", h.Get)
	g.POST("", adminOnly, h.Create)
	g.PUT("/:id", adminOnly, h.Update)
	g.DELETE("/:id", adminOnly, h.Delete)
}

type KBArticleDTO struct {
	ID        uint      `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toKBArticleDTO(a *model.KBArticle) KBArticleDTO {
	return KBArticleDTO{ID: a.ID, Title: a.Title, Body: a.Body, UpdatedAt: a.UpdatedAt}
}

type kbArticleRequest struct {
	Title string `json:"title" binding:"required"`
	Body  string `json:"body" binding:"required"`
}

func (h *KBHandler) Search(c *gin.Context) {
	page, err := queryInt(c, "page")
	if err != nil {
		respondError(c, http.StatusBadRequest, "page must be a positive integer")
		return
	}
	pageSize, err := queryInt(c, "page_size")
	if err != nil {
		respondError(c, http.StatusBadRequest, "page_size must be a positive integer")
		return
	}

	result, err := h.kb.SearchArticles(c.Request.Context(), c.Query("q"), page, pageSize)
	if err != nil {
		respondKBError(c, err, "failed to search knowledge base")
		return
	}
	items := make([]KBArticleDTO, len(result.Articles))
	for i := range result.Articles {
		items[i] = toKBArticleDTO(&result.Articles[i])
	}
	c.JSON(http.StatusOK, gin.H{
		"articles":  items,
		"page":      result.Page,
		"page_size": result.PageSize,
		"total":     result.Total,
	})
}

func (h *KBHandler) Get(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	a, err := h.kb.GetArticle(c.Request.Context(), id)
	if err != nil {
		respondKBError(c, err, "failed to load article")
		return
	}
	c.JSON(http.StatusOK, gin.H{"article": toKBArticleDTO(a)})
}

func (h *KBHandler) Create(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	var req kbArticleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "title and body are required")
		return
	}
	a, err := h.kb.CreateArticle(c.Request.Context(), actor, req.Title, req.Body)
	if err != nil {
		respondKBError(c, err, "failed to create article")
		return
	}
	c.JSON(http.StatusCreated, gin.H{"article": toKBArticleDTO(a)})
}

func (h *KBHandler) Update(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req kbArticleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "title and body are required")
		return
	}
	a, err := h.kb.UpdateArticle(c.Request.Context(), actor, id, req.Title, req.Body)
	if err != nil {
		respondKBError(c, err, "failed to update article")
		return
	}
	c.JSON(http.StatusOK, gin.H{"article": toKBArticleDTO(a)})
}

func (h *KBHandler) Delete(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := h.kb.DeleteArticle(c.Request.Context(), actor, id); err != nil {
		respondKBError(c, err, "failed to delete article")
		return
	}
	c.Status(http.StatusNoContent)
}

func respondKBError(c *gin.Context, err error, fallback string) {
	switch {
	case errors.Is(err, service.ErrArticleNotFound):
		respondError(c, http.StatusNotFound, err.Error())
	case errors.Is(err, service.ErrForbidden):
		respondError(c, http.StatusForbidden, err.Error())
	case errors.Is(err, service.ErrInvalidInput):
		respondError(c, http.StatusBadRequest, err.Error())
	default:
		_ = c.Error(err)
		respondError(c, http.StatusInternalServerError, fallback)
	}
}
