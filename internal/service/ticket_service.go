package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"helpdesk/internal/model"
	"helpdesk/internal/repository"
)

var (
	ErrTicketNotFound   = errors.New("ticket not found")
	ErrForbidden        = errors.New("insufficient permissions")
	ErrInvalidAssignee  = errors.New("assignee must be an existing staff or admin user")
	ErrTriageInProgress = errors.New("triage is already in progress for this ticket")
	ErrTriageQueueFull  = errors.New("triage queue is full; the ticket stays pending, try again later")
)

const (
	minSubjectLength = 3
	maxSubjectLength = 255
	maxBodyLength    = 10000
)

// TicketStore defines the persistence operations required by TicketService.
type TicketStore interface {
	Create(ctx context.Context, ticket *model.Ticket) error
	FindByID(ctx context.Context, id uint) (*model.Ticket, error)
	List(ctx context.Context, f repository.TicketFilter) ([]model.Ticket, int64, error)
	Update(ctx context.Context, id uint, fields map[string]any) error
	MarkTriagePending(ctx context.Context, id uint) (bool, error)
}

// UserFinder looks up users by ID (used to validate assignees).
type UserFinder interface {
	FindByID(ctx context.Context, id uint) (*model.User, error)
}

// TriageEnqueuer accepts newly created tickets for background AI triage.
// Enqueue must not block; it returns false when the ticket could not be queued
// (the ticket then stays triage_status=pending and can be re-triaged later).
type TriageEnqueuer interface {
	Enqueue(ticketID uint) bool
}

// TicketService implements ticket business rules: ownership, role checks and status lifecycle.
type TicketService struct {
	tickets TicketStore
	users   UserFinder
	triage  TriageEnqueuer // optional; nil disables triage
	now     func() time.Time
}

func NewTicketService(tickets TicketStore, users UserFinder, triage TriageEnqueuer) *TicketService {
	return &TicketService{
		tickets: tickets,
		users:   users,
		triage:  triage,
		now:     func() time.Time { return time.Now().UTC() },
	}
}

// CreateTicket stores a new ticket for the acting customer and hands it to triage.
// It does not wait for triage to finish.
func (s *TicketService) CreateTicket(ctx context.Context, actor Actor, subject, body string) (*model.Ticket, error) {
	if actor.Role != model.RoleCustomer {
		return nil, ErrForbidden
	}

	subject = strings.TrimSpace(subject)
	body = strings.TrimSpace(body)
	if n := utf8.RuneCountInString(subject); n < minSubjectLength || n > maxSubjectLength {
		return nil, fmt.Errorf("%w: subject must be %d-%d characters", ErrInvalidInput, minSubjectLength, maxSubjectLength)
	}
	if n := utf8.RuneCountInString(body); n == 0 || n > maxBodyLength {
		return nil, fmt.Errorf("%w: body must be 1-%d characters", ErrInvalidInput, maxBodyLength)
	}

	ticket := &model.Ticket{
		Subject:      subject,
		Body:         body,
		Status:       model.TicketStatusOpen,
		Priority:     model.PriorityMedium,
		Category:     model.CategoryOther,
		CustomerID:   actor.ID,
		TriageStatus: model.TriagePending,
	}
	if err := s.tickets.Create(ctx, ticket); err != nil {
		return nil, err
	}

	if s.triage != nil {
		// A full queue is not an error for the customer: the ticket stays pending.
		_ = s.triage.Enqueue(ticket.ID)
	}

	return s.tickets.FindByID(ctx, ticket.ID)
}

// GetTicket returns a ticket the actor may see. Customers get ErrTicketNotFound for
// tickets they do not own, so ticket IDs of other customers are not disclosed.
func (s *TicketService) GetTicket(ctx context.Context, actor Actor, id uint) (*model.Ticket, error) {
	ticket, err := s.tickets.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrTicketNotFound
		}
		return nil, err
	}
	if !actor.IsStaff() && ticket.CustomerID != actor.ID {
		return nil, ErrTicketNotFound
	}
	return ticket, nil
}

// ListTicketsParams are the optional filters and pagination for ListTickets.
type ListTicketsParams struct {
	Status     model.TicketStatus
	Priority   model.TicketPriority
	Category   model.TicketCategory
	AssigneeID *uint
	Page       int // 1-based; defaults to 1
	PageSize   int // defaults to DefaultPageSize, capped at MaxPageSize
}

// TicketPage is one page of a ticket listing.
type TicketPage struct {
	Tickets  []model.Ticket
	Total    int64
	Page     int
	PageSize int
}

// ListTickets lists tickets visible to the actor: customers only ever see their own.
func (s *TicketService) ListTickets(ctx context.Context, actor Actor, p ListTicketsParams) (*TicketPage, error) {
	if p.Status != "" && !p.Status.IsValid() {
		return nil, fmt.Errorf("%w: invalid status", ErrInvalidInput)
	}
	if p.Priority != "" && !p.Priority.IsValid() {
		return nil, fmt.Errorf("%w: invalid priority", ErrInvalidInput)
	}
	if p.Category != "" && !p.Category.IsValid() {
		return nil, fmt.Errorf("%w: invalid category", ErrInvalidInput)
	}

	page, pageSize, offset := normalizePage(p.Page, p.PageSize)

	filter := repository.TicketFilter{
		AssigneeID: p.AssigneeID,
		Status:     p.Status,
		Priority:   p.Priority,
		Category:   p.Category,
		Limit:      pageSize,
		Offset:     offset,
	}
	if !actor.IsStaff() {
		id := actor.ID
		filter.CustomerID = &id
	}

	tickets, total, err := s.tickets.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	return &TicketPage{Tickets: tickets, Total: total, Page: page, PageSize: pageSize}, nil
}

// TicketUpdate holds the staff-editable ticket fields. Nil pointers mean "leave unchanged".
// SetAssignee distinguishes "unassign" (SetAssignee=true, AssigneeID=nil) from "no change".
type TicketUpdate struct {
	Status      *model.TicketStatus
	Priority    *model.TicketPriority
	Category    *model.TicketCategory
	SetAssignee bool
	AssigneeID  *uint
}

func (u TicketUpdate) isEmpty() bool {
	return u.Status == nil && u.Priority == nil && u.Category == nil && !u.SetAssignee
}

// UpdateTicket changes status, priority, category and/or assignee. Staff/admin only.
func (s *TicketService) UpdateTicket(ctx context.Context, actor Actor, id uint, u TicketUpdate) (*model.Ticket, error) {
	if !actor.IsStaff() {
		return nil, ErrForbidden
	}
	if u.isEmpty() {
		return nil, fmt.Errorf("%w: no fields to update", ErrInvalidInput)
	}
	if u.Status != nil && !u.Status.IsValid() {
		return nil, fmt.Errorf("%w: invalid status", ErrInvalidInput)
	}
	if u.Priority != nil && !u.Priority.IsValid() {
		return nil, fmt.Errorf("%w: invalid priority", ErrInvalidInput)
	}
	if u.Category != nil && !u.Category.IsValid() {
		return nil, fmt.Errorf("%w: invalid category", ErrInvalidInput)
	}

	ticket, err := s.GetTicket(ctx, actor, id)
	if err != nil {
		return nil, err
	}

	if u.SetAssignee && u.AssigneeID != nil {
		if err := s.validateAssignee(ctx, *u.AssigneeID); err != nil {
			return nil, err
		}
	}

	fields := map[string]any{"updated_at": s.now()}
	if u.Status != nil && *u.Status != ticket.Status {
		fields["status"] = *u.Status
		for k, v := range s.resolvedAtChange(*u.Status) {
			fields[k] = v
		}
	}
	if u.Priority != nil {
		fields["priority"] = *u.Priority
	}
	if u.Category != nil {
		fields["category"] = *u.Category
	}
	if u.SetAssignee {
		fields["assignee_id"] = u.AssigneeID // nil pointer -> NULL
	}

	if err := s.tickets.Update(ctx, ticket.ID, fields); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrTicketNotFound
		}
		return nil, err
	}
	return s.tickets.FindByID(ctx, ticket.ID)
}

// CloseTicket closes a ticket. The owning customer or any staff member may close it.
// Closing an already-closed ticket is a no-op.
func (s *TicketService) CloseTicket(ctx context.Context, actor Actor, id uint) (*model.Ticket, error) {
	ticket, err := s.GetTicket(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	if ticket.Status == model.TicketStatusClosed {
		return ticket, nil
	}

	fields := map[string]any{
		"status":     model.TicketStatusClosed,
		"updated_at": s.now(),
	}
	if err := s.tickets.Update(ctx, ticket.ID, fields); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrTicketNotFound
		}
		return nil, err
	}
	return s.tickets.FindByID(ctx, ticket.ID)
}

// RetriageTicket asks the AI to analyse a ticket again (staff/admin only). The ticket goes
// back to triage_status=pending and is queued. When the new draft is saved, any older draft
// still awaiting review is rejected as superseded.
func (s *TicketService) RetriageTicket(ctx context.Context, actor Actor, id uint) (*model.Ticket, error) {
	if !actor.IsStaff() {
		return nil, ErrForbidden
	}
	ticket, err := s.GetTicket(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	if ticket.Status == model.TicketStatusClosed {
		return nil, ErrTicketClosed
	}

	ok, err := s.tickets.MarkTriagePending(ctx, ticket.ID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrTriageInProgress
	}
	if s.triage == nil || !s.triage.Enqueue(ticket.ID) {
		return nil, ErrTriageQueueFull
	}
	return s.tickets.FindByID(ctx, ticket.ID)
}

// resolvedAtChange returns the resolved_at change implied by moving to newStatus:
// resolving stamps it, reopening (open/in_progress) clears it, closing keeps it as is.
func (s *TicketService) resolvedAtChange(newStatus model.TicketStatus) map[string]any {
	switch newStatus {
	case model.TicketStatusResolved:
		return map[string]any{"resolved_at": s.now()}
	case model.TicketStatusOpen, model.TicketStatusInProgress:
		return map[string]any{"resolved_at": nil}
	default:
		return nil
	}
}

func (s *TicketService) validateAssignee(ctx context.Context, userID uint) error {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return ErrInvalidAssignee
		}
		return err
	}
	if user.Role != model.RoleStaff && user.Role != model.RoleAdmin {
		return ErrInvalidAssignee
	}
	return nil
}
