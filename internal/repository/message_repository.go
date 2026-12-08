package repository

import (
	"context"
	"errors"
	"fmt"

	"helpdesk/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TicketEffects are ticket changes applied in the same transaction as a new message.
// Each one is conditional in SQL, so concurrent messages cannot clobber each other.
type TicketEffects struct {
	// MarkFirstReply sets first_reply_at to the message time if it is still NULL.
	MarkFirstReply bool
	// ReopenIfResolved moves a resolved ticket back to open and clears resolved_at.
	ReopenIfResolved bool
}

// MessageRepository handles ticket conversation messages.
type MessageRepository struct {
	db *gorm.DB
}

func NewMessageRepository(db *gorm.DB) *MessageRepository {
	return &MessageRepository{db: db}
}

// Create inserts a message and applies its ticket effects atomically. msg.CreatedAt must be set.
func (r *MessageRepository) Create(ctx context.Context, msg *model.Message, effects TicketEffects) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return createMessageTx(tx, msg, effects)
	})
}

// createMessageTx is the transactional core of Create, reusable inside larger transactions
// (e.g. approving an AI draft).
func createMessageTx(tx *gorm.DB, msg *model.Message, effects TicketEffects) error {
	if msg.CreatedAt.IsZero() {
		return fmt.Errorf("create message: CreatedAt must be set")
	}
	if err := tx.Omit(clause.Associations).Create(msg).Error; err != nil {
		return fmt.Errorf("create message: %w", err)
	}

	// Any new message counts as ticket activity.
	if err := tx.Model(&model.Ticket{}).Where("id = ?", msg.TicketID).
		UpdateColumn("updated_at", msg.CreatedAt).Error; err != nil {
		return fmt.Errorf("touch ticket: %w", err)
	}

	if effects.MarkFirstReply {
		if err := tx.Model(&model.Ticket{}).
			Where("id = ? AND first_reply_at IS NULL", msg.TicketID).
			UpdateColumn("first_reply_at", msg.CreatedAt).Error; err != nil {
			return fmt.Errorf("set first_reply_at: %w", err)
		}
	}

	if effects.ReopenIfResolved {
		if err := tx.Model(&model.Ticket{}).
			Where("id = ? AND status = ?", msg.TicketID, model.TicketStatusResolved).
			UpdateColumns(map[string]any{"status": model.TicketStatusOpen, "resolved_at": nil}).Error; err != nil {
			return fmt.Errorf("reopen ticket: %w", err)
		}
	}
	return nil
}

// ListByTicket returns a ticket's messages oldest first, with authors loaded.
// Internal notes are excluded unless includeInternal is true.
func (r *MessageRepository) ListByTicket(ctx context.Context, ticketID uint, includeInternal bool) ([]model.Message, error) {
	q := r.db.WithContext(ctx).Preload("Author").Where("ticket_id = ?", ticketID)
	if !includeInternal {
		q = q.Where("internal = ?", false)
	}
	messages := []model.Message{}
	if err := q.Order("created_at ASC, id ASC").Find(&messages).Error; err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	return messages, nil
}

// LatestStaffReply returns the most recent public message written by staff or an admin on a
// ticket, or ErrNotFound. Used as the "resolution" of a similar ticket during triage.
func (r *MessageRepository) LatestStaffReply(ctx context.Context, ticketID uint) (*model.Message, error) {
	var msg model.Message
	err := r.db.WithContext(ctx).
		Joins("JOIN users ON users.id = messages.author_id").
		Where("messages.ticket_id = ? AND messages.internal = ? AND users.role IN ?",
			ticketID, false, []model.UserRole{model.RoleStaff, model.RoleAdmin}).
		Order("messages.created_at DESC, messages.id DESC").
		Take(&msg).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("latest staff reply: %w", err)
	}
	return &msg, nil
}

// FindByID returns one message with its author loaded.
func (r *MessageRepository) FindByID(ctx context.Context, id uint) (*model.Message, error) {
	var msg model.Message
	if err := r.db.WithContext(ctx).Preload("Author").First(&msg, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("find message: %w", err)
	}
	return &msg, nil
}
