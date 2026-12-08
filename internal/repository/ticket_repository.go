package repository

import (
	"context"
	"errors"
	"fmt"

	"helpdesk/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TicketFilter narrows ticket listings. Zero values mean "no filter".
type TicketFilter struct {
	CustomerID *uint
	AssigneeID *uint
	Status     model.TicketStatus
	Priority   model.TicketPriority
	Category   model.TicketCategory
	Limit      int
	Offset     int
}

// TicketRepository handles ticket persistence in PostgreSQL.
type TicketRepository struct {
	db *gorm.DB
}

func NewTicketRepository(db *gorm.DB) *TicketRepository {
	return &TicketRepository{db: db}
}

func (r *TicketRepository) Create(ctx context.Context, ticket *model.Ticket) error {
	// Omit associations so GORM never tries to upsert the Customer/Assignee users.
	if err := r.db.WithContext(ctx).Omit(clause.Associations).Create(ticket).Error; err != nil {
		return fmt.Errorf("create ticket: %w", err)
	}
	return nil
}

// FindByID returns a ticket with its customer and assignee loaded.
func (r *TicketRepository) FindByID(ctx context.Context, id uint) (*model.Ticket, error) {
	var ticket model.Ticket
	err := r.db.WithContext(ctx).
		Preload("Customer").
		Preload("Assignee").
		First(&ticket, id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("find ticket by id: %w", err)
	}
	return &ticket, nil
}

// List returns one page of tickets (newest first) and the total number matching the filter.
func (r *TicketRepository) List(ctx context.Context, f TicketFilter) ([]model.Ticket, int64, error) {
	var total int64
	if err := applyTicketFilter(r.db.WithContext(ctx).Model(&model.Ticket{}), f).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count tickets: %w", err)
	}

	tickets := []model.Ticket{}
	if total == 0 {
		return tickets, 0, nil
	}

	err := applyTicketFilter(r.db.WithContext(ctx), f).
		Preload("Customer").
		Preload("Assignee").
		Order("created_at DESC, id DESC").
		Limit(f.Limit).
		Offset(f.Offset).
		Find(&tickets).Error
	if err != nil {
		return nil, 0, fmt.Errorf("list tickets: %w", err)
	}
	return tickets, total, nil
}

// Update sets the given columns on a ticket. Keys must be column names.
func (r *TicketRepository) Update(ctx context.Context, id uint, fields map[string]any) error {
	res := r.db.WithContext(ctx).Model(&model.Ticket{}).Where("id = ?", id).Updates(fields)
	if res.Error != nil {
		return fmt.Errorf("update ticket: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ticketDocument must match the expression of idx_tickets_fts (migration 000001).
const ticketDocument = `to_tsvector('english', coalesce(subject, '') || ' ' || coalesce(body, ''))`

// FindSimilarResolved returns up to limit previously resolved tickets (resolved_at set) that share
// any searchable word with text, most relevant first. excludeID is never returned.
func (r *TicketRepository) FindSimilarResolved(ctx context.Context, text string, excludeID uint, limit int) ([]model.Ticket, error) {
	tickets := []model.Ticket{}
	err := r.db.WithContext(ctx).
		Where("resolved_at IS NOT NULL AND id <> ?", excludeID).
		Where(ticketDocument+" @@ "+anyWordsTSQuery, text).
		Order(clause.OrderBy{Expression: clause.Expr{
			SQL:                "ts_rank(" + ticketDocument + ", " + anyWordsTSQuery + ") DESC",
			Vars:               []any{text},
			WithoutParentheses: true,
		}}).
		Order("resolved_at DESC").
		Limit(limit).
		Find(&tickets).Error
	if err != nil {
		return nil, fmt.Errorf("find similar tickets: %w", err)
	}
	return tickets, nil
}

// ClaimForTriage atomically moves a ticket from pending to processing. It returns false if the
// ticket is not pending (already claimed by another worker, done, or missing).
func (r *TicketRepository) ClaimForTriage(ctx context.Context, id uint) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.Ticket{}).
		Where("id = ? AND triage_status = ?", id, model.TriagePending).
		UpdateColumn("triage_status", model.TriageProcessing)
	if res.Error != nil {
		return false, fmt.Errorf("claim ticket for triage: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// SetTriageStatus sets triage_status without touching updated_at (triage is not ticket activity).
func (r *TicketRepository) SetTriageStatus(ctx context.Context, id uint, status model.TriageStatus) error {
	res := r.db.WithContext(ctx).Model(&model.Ticket{}).Where("id = ?", id).UpdateColumn("triage_status", status)
	if res.Error != nil {
		return fmt.Errorf("set triage status: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkTriagePending re-queues a ticket for triage unless it is currently processing.
// It returns false if triage is in progress.
func (r *TicketRepository) MarkTriagePending(ctx context.Context, id uint) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.Ticket{}).
		Where("id = ? AND triage_status <> ?", id, model.TriageProcessing).
		UpdateColumn("triage_status", model.TriagePending)
	if res.Error != nil {
		return false, fmt.Errorf("mark triage pending: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ResetStuckTriage moves tickets left in processing (e.g. after a crash) back to pending.
// Only safe while no workers are running, i.e. at startup of the single API instance.
func (r *TicketRepository) ResetStuckTriage(ctx context.Context) (int64, error) {
	res := r.db.WithContext(ctx).Model(&model.Ticket{}).
		Where("triage_status = ?", model.TriageProcessing).
		UpdateColumn("triage_status", model.TriagePending)
	if res.Error != nil {
		return 0, fmt.Errorf("reset stuck triage: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// ListPendingTriage returns up to limit ticket IDs awaiting triage, oldest first.
func (r *TicketRepository) ListPendingTriage(ctx context.Context, limit int) ([]uint, error) {
	var ids []uint
	err := r.db.WithContext(ctx).Model(&model.Ticket{}).
		Where("triage_status = ?", model.TriagePending).
		Order("created_at ASC, id ASC").Limit(limit).
		Pluck("id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list pending triage: %w", err)
	}
	return ids, nil
}

func applyTicketFilter(q *gorm.DB, f TicketFilter) *gorm.DB {
	if f.CustomerID != nil {
		q = q.Where("customer_id = ?", *f.CustomerID)
	}
	if f.AssigneeID != nil {
		q = q.Where("assignee_id = ?", *f.AssigneeID)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.Priority != "" {
		q = q.Where("priority = ?", f.Priority)
	}
	if f.Category != "" {
		q = q.Where("category = ?", f.Category)
	}
	return q
}
