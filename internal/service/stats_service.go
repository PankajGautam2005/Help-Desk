package service

import (
	"context"
	"fmt"
	"math"

	"helpdesk/internal/model"
	"helpdesk/internal/repository"
)

// StatsStore provides the raw aggregates for analytics.
type StatsStore interface {
	Snapshot(ctx context.Context) (*repository.StatsSnapshot, error)
}

// Stats is the admin analytics read model. It holds only aggregate numbers (no user data),
// so it is serialised directly by the handler.
type Stats struct {
	Tickets       TicketStats       `json:"tickets"`
	ResponseTimes ResponseTimeStats `json:"response_times"`
	AI            AIStats           `json:"ai"`
	Users         map[string]int64  `json:"users"`
}

type TicketStats struct {
	Total            int64            `json:"total"`
	ByStatus         map[string]int64 `json:"by_status"`
	ByPriority       map[string]int64 `json:"by_priority"`
	ByCategory       map[string]int64 `json:"by_category"`
	UnassignedActive int64            `json:"unassigned_active"` // open or in_progress, no assignee
}

type ResponseTimeStats struct {
	// Averages are null until at least one ticket qualifies.
	AvgFirstReplySeconds  *float64 `json:"avg_first_reply_seconds"`
	TicketsWithFirstReply int64    `json:"tickets_with_first_reply"`
	AvgResolutionSeconds  *float64 `json:"avg_resolution_seconds"`
	TicketsResolved       int64    `json:"tickets_resolved"`
}

type AIStats struct {
	Triage map[string]int64 `json:"triage"` // tickets by triage_status
	Drafts DraftStats       `json:"drafts"`
}

type DraftStats struct {
	Total         int64 `json:"total"`
	PendingReview int64 `json:"pending_review"`
	Approved      int64 `json:"approved"`
	Rejected      int64 `json:"rejected"`   // rejected by a staff member
	Superseded    int64 `json:"superseded"` // replaced by a re-triage; not a human decision
	// ApprovalRate = approved / (approved + rejected). Pending and superseded drafts are
	// excluded because no staff member has judged them. Null until a draft has been reviewed.
	ApprovalRate *float64 `json:"approval_rate"`
}

// StatsService produces admin analytics.
type StatsService struct {
	store StatsStore
}

func NewStatsService(store StatsStore) *StatsService {
	return &StatsService{store: store}
}

// Overview returns system-wide analytics. Admin only.
func (s *StatsService) Overview(ctx context.Context, actor Actor) (*Stats, error) {
	if actor.Role != model.RoleAdmin {
		return nil, ErrForbidden
	}

	snap, err := s.store.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("load stats: %w", err)
	}

	byStatus := fill(snap.TicketsByStatus,
		model.TicketStatusOpen, model.TicketStatusInProgress, model.TicketStatusResolved, model.TicketStatusClosed)

	var total int64
	for _, n := range byStatus {
		total += n
	}

	drafts := DraftStats{
		PendingReview: snap.DraftsByState[string(model.DraftPendingReview)],
		Approved:      snap.DraftsByState[string(model.DraftApproved)],
		Rejected:      snap.DraftsByState[string(model.DraftRejected)],
		Superseded:    snap.DraftsByState["superseded"],
	}
	drafts.Total = drafts.PendingReview + drafts.Approved + drafts.Rejected + drafts.Superseded
	if reviewed := drafts.Approved + drafts.Rejected; reviewed > 0 {
		rate := round(float64(drafts.Approved)/float64(reviewed), 3)
		drafts.ApprovalRate = &rate
	}

	return &Stats{
		Tickets: TicketStats{
			Total:    total,
			ByStatus: byStatus,
			ByPriority: fill(snap.TicketsByPriority,
				model.PriorityLow, model.PriorityMedium, model.PriorityHigh),
			ByCategory: fill(snap.TicketsByCategory,
				model.CategoryAccount, model.CategoryBilling, model.CategoryTechnical, model.CategoryOther),
			UnassignedActive: snap.UnassignedActive,
		},
		ResponseTimes: ResponseTimeStats{
			AvgFirstReplySeconds:  roundPtr(snap.AvgFirstReplySeconds, 1),
			TicketsWithFirstReply: snap.TicketsWithFirstReply,
			AvgResolutionSeconds:  roundPtr(snap.AvgResolutionSeconds, 1),
			TicketsResolved:       snap.TicketsResolved,
		},
		AI: AIStats{
			Triage: fill(snap.TriageByStatus,
				model.TriagePending, model.TriageProcessing, model.TriageDone, model.TriageFailed),
			Drafts: drafts,
		},
		Users: fill(snap.UsersByRole, model.RoleCustomer, model.RoleStaff, model.RoleAdmin),
	}, nil
}

// fill returns a copy of counts that contains every key in keys (0 when absent), so API
// consumers always see the full set of enum values.
func fill[K ~string](counts map[string]int64, keys ...K) map[string]int64 {
	out := make(map[string]int64, len(keys))
	for _, k := range keys {
		out[string(k)] = counts[string(k)]
	}
	return out
}

func round(v float64, places int) float64 {
	pow := math.Pow(10, float64(places))
	return math.Round(v*pow) / pow
}

func roundPtr(v *float64, places int) *float64 {
	if v == nil {
		return nil
	}
	r := round(*v, places)
	return &r
}
