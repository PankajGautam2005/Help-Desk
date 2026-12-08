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
	ErrDraftNotFound        = errors.New("draft not found")
	ErrDraftAlreadyReviewed = errors.New("draft has already been reviewed")
)

// DraftStore defines the persistence operations required by DraftService.
type DraftStore interface {
	ListByTicket(ctx context.Context, ticketID uint) ([]model.AIDraft, error)
	FindByID(ctx context.Context, id uint) (*model.AIDraft, error)
	Approve(ctx context.Context, a repository.DraftApproval) (uint, error)
	Reject(ctx context.Context, draftID, reviewerID uint) error
}

// MessageFinder loads a message (used to return the message created by an approval).
type MessageFinder interface {
	FindByID(ctx context.Context, id uint) (*model.Message, error)
}

// DraftService lets staff review AI drafts. AI output never reaches a customer without an
// explicit approval here. Customers cannot see drafts at all: every call returns
// ErrDraftNotFound (or ErrTicketNotFound) for them.
type DraftService struct {
	tickets  *TicketService
	drafts   DraftStore
	messages MessageFinder
	now      func() time.Time
}

func NewDraftService(tickets *TicketService, drafts DraftStore, messages MessageFinder) *DraftService {
	return &DraftService{
		tickets:  tickets,
		drafts:   drafts,
		messages: messages,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// ListDrafts returns a ticket's drafts, newest first (staff only).
func (s *DraftService) ListDrafts(ctx context.Context, actor Actor, ticketID uint) ([]model.AIDraft, error) {
	if !actor.IsStaff() {
		return nil, ErrTicketNotFound
	}
	if _, err := s.tickets.GetTicket(ctx, actor, ticketID); err != nil {
		return nil, err
	}
	return s.drafts.ListByTicket(ctx, ticketID)
}

// GetDraft returns one draft (staff only).
func (s *DraftService) GetDraft(ctx context.Context, actor Actor, draftID uint) (*model.AIDraft, error) {
	if !actor.IsStaff() {
		return nil, ErrDraftNotFound
	}
	d, err := s.drafts.FindByID(ctx, draftID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrDraftNotFound
		}
		return nil, err
	}
	return d, nil
}

// ApprovalResult is everything an approval produced.
type ApprovalResult struct {
	Draft   *model.AIDraft
	Message *model.Message // the public reply sent to the customer
	Ticket  *model.Ticket  // with the suggested category/priority applied
}

// ApproveDraft approves a pending draft and sends it to the customer as a public message
// authored by the approving staff member. editedReply, if non-nil, replaces the AI text in the
// message (the draft keeps the original AI reply). The suggested category and priority are
// applied to the ticket. Everything happens in one transaction; a draft can be approved once.
func (s *DraftService) ApproveDraft(ctx context.Context, actor Actor, draftID uint, editedReply *string) (*ApprovalResult, error) {
	draft, ticket, err := s.loadForReview(ctx, actor, draftID)
	if err != nil {
		return nil, err
	}
	if ticket.Status == model.TicketStatusClosed {
		return nil, ErrTicketClosed
	}

	reply := draft.Reply
	if editedReply != nil {
		reply = strings.TrimSpace(*editedReply)
		if n := utf8.RuneCountInString(reply); n == 0 || n > maxMessageLength {
			return nil, fmt.Errorf("%w: reply must be 1-%d characters", ErrInvalidInput, maxMessageLength)
		}
	}

	messageID, err := s.drafts.Approve(ctx, repository.DraftApproval{
		DraftID: draft.ID, ReviewerID: actor.ID, Reply: reply, At: s.now(),
	})
	if err != nil {
		return nil, mapReviewError(err)
	}

	result := &ApprovalResult{}
	if result.Draft, err = s.drafts.FindByID(ctx, draft.ID); err != nil {
		return nil, err
	}
	if result.Message, err = s.messages.FindByID(ctx, messageID); err != nil {
		return nil, err
	}
	if result.Ticket, err = s.tickets.GetTicket(ctx, actor, draft.TicketID); err != nil {
		return nil, err
	}
	return result, nil
}

// RejectDraft rejects a pending draft. Nothing is sent to the customer and the ticket is unchanged.
func (s *DraftService) RejectDraft(ctx context.Context, actor Actor, draftID uint) (*model.AIDraft, error) {
	draft, _, err := s.loadForReview(ctx, actor, draftID)
	if err != nil {
		return nil, err
	}
	if err := s.drafts.Reject(ctx, draft.ID, actor.ID); err != nil {
		return nil, mapReviewError(err)
	}
	return s.drafts.FindByID(ctx, draft.ID)
}

// loadForReview loads a draft that the actor may review, and its ticket.
func (s *DraftService) loadForReview(ctx context.Context, actor Actor, draftID uint) (*model.AIDraft, *model.Ticket, error) {
	draft, err := s.GetDraft(ctx, actor, draftID)
	if err != nil {
		return nil, nil, err
	}
	if draft.Status != model.DraftPendingReview {
		return nil, nil, ErrDraftAlreadyReviewed
	}
	ticket, err := s.tickets.GetTicket(ctx, actor, draft.TicketID)
	if err != nil {
		return nil, nil, err
	}
	return draft, ticket, nil
}

func mapReviewError(err error) error {
	switch {
	case errors.Is(err, repository.ErrConflict):
		return ErrDraftAlreadyReviewed
	case errors.Is(err, repository.ErrNotFound):
		return ErrDraftNotFound
	default:
		return err
	}
}
