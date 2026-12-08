package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"helpdesk/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DraftRepository handles AI-generated reply drafts.
type DraftRepository struct {
	db *gorm.DB
}

func NewDraftRepository(db *gorm.DB) *DraftRepository {
	return &DraftRepository{db: db}
}

// SaveTriageDraft stores a freshly generated draft in one transaction:
//  1. any draft of the ticket still pending review is marked rejected (superseded; reviewed_by stays NULL),
//  2. the new draft is inserted as pending_review,
//  3. the ticket's triage_status becomes done.
func (r *DraftRepository) SaveTriageDraft(ctx context.Context, draft *model.AIDraft) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.AIDraft{}).
			Where("ticket_id = ? AND status = ?", draft.TicketID, model.DraftPendingReview).
			UpdateColumn("status", model.DraftRejected).Error; err != nil {
			return fmt.Errorf("supersede pending drafts: %w", err)
		}

		draft.Status = model.DraftPendingReview
		if err := tx.Omit(clause.Associations).Create(draft).Error; err != nil {
			return fmt.Errorf("create draft: %w", err)
		}

		res := tx.Model(&model.Ticket{}).Where("id = ?", draft.TicketID).
			UpdateColumn("triage_status", model.TriageDone)
		if res.Error != nil {
			return fmt.Errorf("mark ticket triaged: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ListByTicket returns a ticket's drafts, newest first, with reviewers loaded.
func (r *DraftRepository) ListByTicket(ctx context.Context, ticketID uint) ([]model.AIDraft, error) {
	drafts := []model.AIDraft{}
	err := r.db.WithContext(ctx).Preload("Reviewer").
		Where("ticket_id = ?", ticketID).
		Order("created_at DESC, id DESC").
		Find(&drafts).Error
	if err != nil {
		return nil, fmt.Errorf("list drafts: %w", err)
	}
	return drafts, nil
}

// FindByID returns one draft with its reviewer loaded.
func (r *DraftRepository) FindByID(ctx context.Context, id uint) (*model.AIDraft, error) {
	var d model.AIDraft
	if err := r.db.WithContext(ctx).Preload("Reviewer").First(&d, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("find draft: %w", err)
	}
	return &d, nil
}

// DraftApproval describes an approval: Reply is the (possibly edited) text sent to the customer.
type DraftApproval struct {
	DraftID    uint
	ReviewerID uint
	Reply      string
	At         time.Time
}

// Approve approves a pending draft in one transaction:
//  1. the draft moves pending_review → approved with reviewed_by set (conditional UPDATE: a draft
//     can be approved only once, even under concurrent requests);
//  2. a public message authored by the reviewer is created, with the usual staff-reply effects
//     (first_reply_at is set if still empty);
//  3. the draft's suggested category and priority are applied to the ticket.
//
// It returns the new message's ID, ErrNotFound if the draft does not exist, or ErrConflict if
// the draft was already reviewed.
func (r *DraftRepository) Approve(ctx context.Context, a DraftApproval) (uint, error) {
	var messageID uint
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		draft, err := r.reviewTx(tx, a.DraftID, a.ReviewerID, model.DraftApproved)
		if err != nil {
			return err
		}

		msg := &model.Message{TicketID: draft.TicketID, AuthorID: a.ReviewerID, Body: a.Reply, CreatedAt: a.At}
		if err := createMessageTx(tx, msg, TicketEffects{MarkFirstReply: true}); err != nil {
			return err
		}
		messageID = msg.ID

		if err := tx.Model(&model.Ticket{}).Where("id = ?", draft.TicketID).UpdateColumns(map[string]any{
			"category": draft.SuggestedCategory,
			"priority": draft.SuggestedPriority,
		}).Error; err != nil {
			return fmt.Errorf("apply suggestions: %w", err)
		}
		return nil
	})
	return messageID, err
}

// Reject marks a pending draft rejected by reviewerID. Nothing is sent to the customer.
// Returns ErrNotFound or ErrConflict (already reviewed) like Approve.
func (r *DraftRepository) Reject(ctx context.Context, draftID, reviewerID uint) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, err := r.reviewTx(tx, draftID, reviewerID, model.DraftRejected)
		return err
	})
}

// reviewTx moves a pending draft to the given status and returns it.
func (r *DraftRepository) reviewTx(tx *gorm.DB, draftID, reviewerID uint, status model.DraftStatus) (*model.AIDraft, error) {
	var draft model.AIDraft
	if err := tx.First(&draft, draftID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load draft: %w", err)
	}

	// The status condition makes this safe under concurrency: a second reviewer's UPDATE waits for
	// the first transaction's row lock, then re-checks the condition and matches zero rows.
	res := tx.Model(&model.AIDraft{}).
		Where("id = ? AND status = ?", draftID, model.DraftPendingReview).
		UpdateColumns(map[string]any{"status": status, "reviewed_by": reviewerID})
	if res.Error != nil {
		return nil, fmt.Errorf("review draft: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return nil, ErrConflict
	}
	return &draft, nil
}
