package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

type TicketHandler struct {
	tickets *service.TicketService
}

func NewTicketHandler(tickets *service.TicketService) *TicketHandler {
	return &TicketHandler{tickets: tickets}
}

// RegisterRoutes mounts the ticket endpoints. auth must be the JWT middleware.
func (h *TicketHandler) RegisterRoutes(rg *gin.RouterGroup, auth gin.HandlerFunc) {
	staffOnly := middleware.RequireRoles(model.RoleStaff, model.RoleAdmin)

	g := rg.Group("/tickets", auth)
	g.POST("", middleware.RequireRoles(model.RoleCustomer), h.Create)
	g.GET("", h.List)
	g.GET("/:id", h.Get)
	g.PATCH("/:id", staffOnly, h.Update)
	g.POST("/:id/close", h.Close)
	g.POST("/:id/triage", staffOnly, h.Retriage)
}

// ---- DTOs ----

// UserSummaryDTO is the public view of a user embedded in other resources (no email).
type UserSummaryDTO struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type TicketDTO struct {
	ID           uint                 `json:"id"`
	Subject      string               `json:"subject"`
	Body         string               `json:"body"`
	Status       model.TicketStatus   `json:"status"`
	Priority     model.TicketPriority `json:"priority"`
	Category     model.TicketCategory `json:"category"`
	Customer     UserSummaryDTO       `json:"customer"`
	Assignee     *UserSummaryDTO      `json:"assignee"`
	TriageStatus model.TriageStatus   `json:"triage_status,omitempty"` // staff view only
	CreatedAt    time.Time            `json:"created_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
	FirstReplyAt *time.Time           `json:"first_reply_at"`
	ResolvedAt   *time.Time           `json:"resolved_at"`
}

func toTicketDTO(t *model.Ticket, staffView bool) TicketDTO {
	dto := TicketDTO{
		ID:           t.ID,
		Subject:      t.Subject,
		Body:         t.Body,
		Status:       t.Status,
		Priority:     t.Priority,
		Category:     t.Category,
		Customer:     UserSummaryDTO{ID: t.CustomerID, Name: t.Customer.Name},
		CreatedAt:    t.CreatedAt,
		UpdatedAt:    t.UpdatedAt,
		FirstReplyAt: t.FirstReplyAt,
		ResolvedAt:   t.ResolvedAt,
	}
	if t.AssigneeID != nil {
		dto.Assignee = &UserSummaryDTO{ID: *t.AssigneeID}
		if t.Assignee != nil {
			dto.Assignee.Name = t.Assignee.Name
		}
	}
	// Triage state is AI-internal; customers never see AI details.
	if staffView {
		dto.TriageStatus = t.TriageStatus
	}
	return dto
}

// ---- requests ----

type createTicketRequest struct {
	Subject string `json:"subject" binding:"required"`
	Body    string `json:"body" binding:"required"`
}

// optionalID distinguishes an absent JSON field (Set=false) from an explicit null (Set=true, Value=nil).
type optionalID struct {
	Set   bool
	Value *uint
}

func (o *optionalID) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Value = nil
		return nil
	}
	var v uint
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v == 0 {
		return errors.New("id must be positive")
	}
	o.Value = &v
	return nil
}

type updateTicketRequest struct {
	Status     *model.TicketStatus   `json:"status"`
	Priority   *model.TicketPriority `json:"priority"`
	Category   *model.TicketCategory `json:"category"`
	AssigneeID optionalID            `json:"assignee_id"`
}

// ---- handlers ----

func (h *TicketHandler) Create(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	var req createTicketRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "subject and body are required")
		return
	}

	ticket, err := h.tickets.CreateTicket(c.Request.Context(), actor, req.Subject, req.Body)
	if err != nil {
		respondTicketError(c, err, "failed to create ticket")
		return
	}
	c.JSON(http.StatusCreated, gin.H{"ticket": toTicketDTO(ticket, actor.IsStaff())})
}

func (h *TicketHandler) List(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}

	params := service.ListTicketsParams{
		Status:   model.TicketStatus(c.Query("status")),
		Priority: model.TicketPriority(c.Query("priority")),
		Category: model.TicketCategory(c.Query("category")),
	}
	var err error
	if params.Page, err = queryInt(c, "page"); err != nil {
		respondError(c, http.StatusBadRequest, "page must be a positive integer")
		return
	}
	if params.PageSize, err = queryInt(c, "page_size"); err != nil {
		respondError(c, http.StatusBadRequest, "page_size must be a positive integer")
		return
	}
	if raw := c.Query("assignee_id"); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			respondError(c, http.StatusBadRequest, "assignee_id must be a positive integer")
			return
		}
		assignee := uint(id)
		params.AssigneeID = &assignee
	}

	page, err := h.tickets.ListTickets(c.Request.Context(), actor, params)
	if err != nil {
		respondTicketError(c, err, "failed to list tickets")
		return
	}

	items := make([]TicketDTO, len(page.Tickets))
	for i := range page.Tickets {
		items[i] = toTicketDTO(&page.Tickets[i], actor.IsStaff())
	}
	c.JSON(http.StatusOK, gin.H{
		"tickets":   items,
		"page":      page.Page,
		"page_size": page.PageSize,
		"total":     page.Total,
	})
}

func (h *TicketHandler) Get(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}

	ticket, err := h.tickets.GetTicket(c.Request.Context(), actor, id)
	if err != nil {
		respondTicketError(c, err, "failed to load ticket")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ticket": toTicketDTO(ticket, actor.IsStaff())})
}

func (h *TicketHandler) Update(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req updateTicketRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "invalid ticket update payload")
		return
	}

	ticket, err := h.tickets.UpdateTicket(c.Request.Context(), actor, id, service.TicketUpdate{
		Status:      req.Status,
		Priority:    req.Priority,
		Category:    req.Category,
		SetAssignee: req.AssigneeID.Set,
		AssigneeID:  req.AssigneeID.Value,
	})
	if err != nil {
		respondTicketError(c, err, "failed to update ticket")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ticket": toTicketDTO(ticket, actor.IsStaff())})
}

func (h *TicketHandler) Close(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}

	ticket, err := h.tickets.CloseTicket(c.Request.Context(), actor, id)
	if err != nil {
		respondTicketError(c, err, "failed to close ticket")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ticket": toTicketDTO(ticket, actor.IsStaff())})
}

// Retriage queues the ticket for AI triage again and returns 202 Accepted.
func (h *TicketHandler) Retriage(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}

	ticket, err := h.tickets.RetriageTicket(c.Request.Context(), actor, id)
	if err != nil {
		respondTicketError(c, err, "failed to queue triage")
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"ticket": toTicketDTO(ticket, actor.IsStaff())})
}

// ---- helpers ----

func respondTicketError(c *gin.Context, err error, fallback string) {
	switch {
	case errors.Is(err, service.ErrTicketClosed), errors.Is(err, service.ErrTriageInProgress):
		respondError(c, http.StatusConflict, err.Error())
	case errors.Is(err, service.ErrTriageQueueFull):
		respondError(c, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, service.ErrTicketNotFound):
		respondError(c, http.StatusNotFound, service.ErrTicketNotFound.Error())
	case errors.Is(err, service.ErrForbidden):
		respondError(c, http.StatusForbidden, service.ErrForbidden.Error())
	case errors.Is(err, service.ErrInvalidInput), errors.Is(err, service.ErrInvalidAssignee):
		respondError(c, http.StatusBadRequest, err.Error())
	default:
		_ = c.Error(err) // surfaced in the request log
		respondError(c, http.StatusInternalServerError, fallback)
	}
}

// actorFrom builds the service Actor from the authenticated JWT principal.
// It writes a 401 and returns false if there is none.
func actorFrom(c *gin.Context) (service.Actor, bool) {
	user, ok := middleware.GetAuthUser(c)
	if !ok {
		respondError(c, http.StatusUnauthorized, "authentication required")
		return service.Actor{}, false
	}
	return service.Actor{ID: user.ID, Role: user.Role}, true
}

// pathID parses a positive integer path parameter, writing a 400 on failure.
func pathID(c *gin.Context, name string) (uint, bool) {
	id, err := strconv.ParseUint(c.Param(name), 10, 64)
	if err != nil || id == 0 {
		respondError(c, http.StatusBadRequest, "invalid "+name)
		return 0, false
	}
	return uint(id), true
}

// queryInt parses an optional positive integer query parameter (0 when absent).
func queryInt(c *gin.Context, name string) (int, error) {
	raw := c.Query(name)
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return 0, errors.New("invalid")
	}
	return v, nil
}
