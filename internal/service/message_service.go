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

var ErrTicketClosed = errors.New("ticket is closed and accepts no replies")

const maxMessageLength = 10000

// MessageStore defines the persistence operations required by MessageService.
type MessageStore interface {
	Create(ctx context.Context, msg *model.Message, effects repository.TicketEffects) error
	ListByTicket(ctx context.Context, ticketID uint, includeInternal bool) ([]model.Message, error)
	FindByID(ctx context.Context, id uint) (*model.Message, error)
}

// MessageService implements ticket conversations: public replies and staff internal notes.
type MessageService struct {
	tickets  *TicketService // reused for ticket visibility rules
	messages MessageStore
	now      func() time.Time
}

func NewMessageService(tickets *TicketService, messages MessageStore) *MessageService {
	return &MessageService{
		tickets:  tickets,
		messages: messages,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// ListMessages returns a ticket's conversation, oldest first. Customers only see
// public messages on their own tickets; staff also see internal notes.
func (s *MessageService) ListMessages(ctx context.Context, actor Actor, ticketID uint) ([]model.Message, error) {
	if _, err := s.tickets.GetTicket(ctx, actor, ticketID); err != nil {
		return nil, err
	}
	return s.messages.ListByTicket(ctx, ticketID, actor.IsStaff())
}

// PostMessage adds a reply (internal=false) or a staff internal note (internal=true).
//
// Rules:
//   - customers may only post public replies on their own tickets;
//   - closed tickets accept no public replies (staff may still add internal notes);
//   - the first public staff reply sets first_reply_at (internal notes never do);
//   - a customer reply on a resolved ticket reopens it.
func (s *MessageService) PostMessage(ctx context.Context, actor Actor, ticketID uint, body string, internal bool) (*model.Message, error) {
	body = strings.TrimSpace(body)
	if n := utf8.RuneCountInString(body); n == 0 || n > maxMessageLength {
		return nil, fmt.Errorf("%w: body must be 1-%d characters", ErrInvalidInput, maxMessageLength)
	}
	if internal && !actor.IsStaff() {
		return nil, ErrForbidden
	}

	ticket, err := s.tickets.GetTicket(ctx, actor, ticketID)
	if err != nil {
		return nil, err
	}
	if ticket.Status == model.TicketStatusClosed && !internal {
		return nil, ErrTicketClosed
	}

	msg := &model.Message{
		TicketID:  ticket.ID,
		AuthorID:  actor.ID,
		Body:      body,
		Internal:  internal,
		CreatedAt: s.now(),
	}
	effects := repository.TicketEffects{
		MarkFirstReply:   actor.IsStaff() && !internal,
		ReopenIfResolved: !actor.IsStaff() && ticket.Status == model.TicketStatusResolved,
	}

	if err := s.messages.Create(ctx, msg, effects); err != nil {
		return nil, err
	}
	return s.messages.FindByID(ctx, msg.ID)
}
