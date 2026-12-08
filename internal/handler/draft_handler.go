package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"helpdesk/internal/model"
	"helpdesk/internal/service"

	"github.com/gin-gonic/gin"
)

const maxApproveBodyBytes = 64 << 10

type DraftHandler struct {
	drafts *service.DraftService
}

func NewDraftHandler(drafts *service.DraftService) *DraftHandler {
	return &DraftHandler{drafts: drafts}
}

// RegisterRoutes mounts the AI draft review endpoints. auth must be the JWT middleware.
// There is deliberately no role middleware: the service answers 404 to customers so that
// they cannot even learn whether drafts exist.
func (h *DraftHandler) RegisterRoutes(rg *gin.RouterGroup, auth gin.HandlerFunc) {
	rg.GET("/tickets/:id/drafts", auth, h.ListForTicket)

	g := rg.Group("/drafts", auth)
	g.GET("/:id", h.Get)
	g.POST("/:id/approve", h.Approve)
	g.POST("/:id/reject", h.Reject)
}

type AIDraftDTO struct {
	ID                uint                 `json:"id"`
	TicketID          uint                 `json:"ticket_id"`
	SuggestedCategory model.TicketCategory `json:"suggested_category"`
	SuggestedPriority model.TicketPriority `json:"suggested_priority"`
	Reply             string               `json:"reply"`
	Summary           string               `json:"summary"`
	Status            model.DraftStatus    `json:"status"`
	// ReviewedBy is null while pending, and also for drafts superseded by a newer triage run.
	ReviewedBy *UserSummaryDTO `json:"reviewed_by"`
	Model      string          `json:"model"`
	Steps      []string        `json:"steps"`
	CreatedAt  time.Time       `json:"created_at"`
}

func toAIDraftDTO(d *model.AIDraft) AIDraftDTO {
	dto := AIDraftDTO{
		ID:                d.ID,
		TicketID:          d.TicketID,
		SuggestedCategory: d.SuggestedCategory,
		SuggestedPriority: d.SuggestedPriority,
		Reply:             d.Reply,
		Summary:           d.Summary,
		Status:            d.Status,
		Model:             d.Model,
		Steps:             append([]string{}, d.Steps...),
		CreatedAt:         d.CreatedAt,
	}
	if d.ReviewedBy != nil {
		dto.ReviewedBy = &UserSummaryDTO{ID: *d.ReviewedBy}
		if d.Reviewer != nil {
			dto.ReviewedBy.Name = d.Reviewer.Name
		}
	}
	return dto
}

func (h *DraftHandler) ListForTicket(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	ticketID, ok := pathID(c, "id")
	if !ok {
		return
	}
	drafts, err := h.drafts.ListDrafts(c.Request.Context(), actor, ticketID)
	if err != nil {
		respondDraftError(c, err, "failed to list drafts")
		return
	}
	out := make([]AIDraftDTO, len(drafts))
	for i := range drafts {
		out[i] = toAIDraftDTO(&drafts[i])
	}
	c.JSON(http.StatusOK, gin.H{"drafts": out})
}

func (h *DraftHandler) Get(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	d, err := h.drafts.GetDraft(c.Request.Context(), actor, id)
	if err != nil {
		respondDraftError(c, err, "failed to load draft")
		return
	}
	c.JSON(http.StatusOK, gin.H{"draft": toAIDraftDTO(d)})
}

type approveDraftRequest struct {
	// Reply optionally replaces the AI-written text sent to the customer.
	Reply *string `json:"reply"`
}

func (h *DraftHandler) Approve(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}

	// The body is optional: no body (or {}) approves the AI reply unchanged.
	var req approveDraftRequest
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxApproveBodyBytes))
	if err != nil {
		respondError(c, http.StatusBadRequest, "could not read request body")
		return
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			respondError(c, http.StatusBadRequest, "invalid approve payload")
			return
		}
	}

	res, err := h.drafts.ApproveDraft(c.Request.Context(), actor, id, req.Reply)
	if err != nil {
		respondDraftError(c, err, "failed to approve draft")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"draft":   toAIDraftDTO(res.Draft),
		"message": toMessageDTO(res.Message),
		"ticket":  toTicketDTO(res.Ticket, true),
	})
}

func (h *DraftHandler) Reject(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	d, err := h.drafts.RejectDraft(c.Request.Context(), actor, id)
	if err != nil {
		respondDraftError(c, err, "failed to reject draft")
		return
	}
	c.JSON(http.StatusOK, gin.H{"draft": toAIDraftDTO(d)})
}

func respondDraftError(c *gin.Context, err error, fallback string) {
	switch {
	case errors.Is(err, service.ErrDraftNotFound):
		respondError(c, http.StatusNotFound, err.Error())
	case errors.Is(err, service.ErrDraftAlreadyReviewed):
		respondError(c, http.StatusConflict, err.Error())
	default:
		respondTicketError(c, err, fallback)
	}
}
