package handler

import (
	"net/http"
	"time"

	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

type MessageHandler struct {
	messages *service.MessageService
}

func NewMessageHandler(messages *service.MessageService) *MessageHandler {
	return &MessageHandler{messages: messages}
}

// RegisterRoutes mounts the conversation endpoints. auth must be the JWT middleware.
func (h *MessageHandler) RegisterRoutes(rg *gin.RouterGroup, auth gin.HandlerFunc) {
	g := rg.Group("/tickets/:id/messages", auth)
	g.GET("", h.List)
	g.POST("", h.Create)
}

// MessageAuthorDTO identifies who wrote a message; role lets clients tell staff replies apart.
type MessageAuthorDTO struct {
	ID   uint           `json:"id"`
	Name string         `json:"name"`
	Role model.UserRole `json:"role"`
}

type MessageDTO struct {
	ID        uint             `json:"id"`
	TicketID  uint             `json:"ticket_id"`
	Author    MessageAuthorDTO `json:"author"`
	Body      string           `json:"body"`
	Internal  bool             `json:"internal"`
	CreatedAt time.Time        `json:"created_at"`
}

func toMessageDTO(m *model.Message) MessageDTO {
	return MessageDTO{
		ID:        m.ID,
		TicketID:  m.TicketID,
		Author:    MessageAuthorDTO{ID: m.AuthorID, Name: m.Author.Name, Role: m.Author.Role},
		Body:      m.Body,
		Internal:  m.Internal,
		CreatedAt: m.CreatedAt,
	}
}

type createMessageRequest struct {
	Body     string `json:"body" binding:"required"`
	Internal bool   `json:"internal"`
}

func (h *MessageHandler) List(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	ticketID, ok := pathID(c, "id")
	if !ok {
		return
	}

	messages, err := h.messages.ListMessages(c.Request.Context(), actor, ticketID)
	if err != nil {
		respondTicketError(c, err, "failed to list messages")
		return
	}
	out := make([]MessageDTO, len(messages))
	for i := range messages {
		out[i] = toMessageDTO(&messages[i])
	}
	c.JSON(http.StatusOK, gin.H{"messages": out})
}

func (h *MessageHandler) Create(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	ticketID, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req createMessageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "body is required")
		return
	}

	msg, err := h.messages.PostMessage(c.Request.Context(), actor, ticketID, req.Body, req.Internal)
	if err != nil {
		respondTicketError(c, err, "failed to post message")
		return
	}
	c.JSON(http.StatusCreated, gin.H{"message": toMessageDTO(msg)})
}
