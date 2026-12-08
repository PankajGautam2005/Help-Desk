package service_test

import (
	"context"
	"errors"
	"testing"

	"helpdesk/internal/model"
	"helpdesk/internal/repository"
	"helpdesk/internal/service"
)

type fakeStatsStore struct {
	snap *repository.StatsSnapshot
	err  error
}

func (f fakeStatsStore) Snapshot(context.Context) (*repository.StatsSnapshot, error) {
	return f.snap, f.err
}

func f64(v float64) *float64 { return &v }

func TestStatsOverviewOnlyForAdmins(t *testing.T) {
	svc := service.NewStatsService(fakeStatsStore{snap: &repository.StatsSnapshot{}})
	for _, role := range []model.UserRole{model.RoleCustomer, model.RoleStaff} {
		if _, err := svc.Overview(context.Background(), service.Actor{ID: 1, Role: role}); !errors.Is(err, service.ErrForbidden) {
			t.Errorf("%s: expected ErrForbidden, got %v", role, err)
		}
	}
	if _, err := svc.Overview(context.Background(), service.Actor{ID: 1, Role: model.RoleAdmin}); err != nil {
		t.Fatalf("admin: %v", err)
	}
}

func TestStatsOverviewEmptyDatabase(t *testing.T) {
	svc := service.NewStatsService(fakeStatsStore{snap: &repository.StatsSnapshot{}})
	s, err := svc.Overview(context.Background(), service.Actor{Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}

	// Every enum value is present with 0, averages and the approval rate are null.
	if s.Tickets.Total != 0 || len(s.Tickets.ByStatus) != 4 || len(s.Tickets.ByPriority) != 3 ||
		len(s.Tickets.ByCategory) != 4 || len(s.AI.Triage) != 4 || len(s.Users) != 3 {
		t.Fatalf("expected zero-filled maps, got %+v", s)
	}
	if s.ResponseTimes.AvgFirstReplySeconds != nil || s.ResponseTimes.AvgResolutionSeconds != nil || s.AI.Drafts.ApprovalRate != nil {
		t.Fatalf("expected null averages/rate, got %+v %+v", s.ResponseTimes, s.AI.Drafts)
	}
}

func TestStatsOverviewComputesTotalsAndApprovalRate(t *testing.T) {
	snap := &repository.StatsSnapshot{
		TicketsByStatus:      map[string]int64{"open": 3, "resolved": 2, "closed": 1},
		TicketsByCategory:    map[string]int64{"billing": 4},
		TriageByStatus:       map[string]int64{"done": 5, "failed": 1},
		UsersByRole:          map[string]int64{"customer": 2, "admin": 1},
		DraftsByState:        map[string]int64{"approved": 3, "rejected": 1, "superseded": 4, "pending_review": 2},
		AvgFirstReplySeconds: f64(125.04), TicketsWithFirstReply: 4,
		AvgResolutionSeconds: f64(3600), TicketsResolved: 2,
		UnassignedActive: 3,
	}
	s, err := service.NewStatsService(fakeStatsStore{snap: snap}).Overview(context.Background(), service.Actor{Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}

	if s.Tickets.Total != 6 || s.Tickets.ByStatus["in_progress"] != 0 || s.Tickets.ByCategory["billing"] != 4 || s.Tickets.UnassignedActive != 3 {
		t.Fatalf("unexpected tickets: %+v", s.Tickets)
	}
	d := s.AI.Drafts
	if d.Total != 10 || d.PendingReview != 2 || d.Superseded != 4 {
		t.Fatalf("unexpected drafts: %+v", d)
	}
	// Superseded and pending drafts are not human decisions: 3 approved / (3 + 1 rejected) = 0.75.
	if d.ApprovalRate == nil || *d.ApprovalRate != 0.75 {
		t.Fatalf("expected approval rate 0.75, got %v", d.ApprovalRate)
	}
	if got := *s.ResponseTimes.AvgFirstReplySeconds; got != 125.0 {
		t.Fatalf("expected avg first reply rounded to 125.0, got %v", got)
	}
}

func TestStatsOverviewPropagatesStoreError(t *testing.T) {
	boom := errors.New("db down")
	_, err := service.NewStatsService(fakeStatsStore{err: boom}).Overview(context.Background(), service.Actor{Role: model.RoleAdmin})
	if !errors.Is(err, boom) {
		t.Fatalf("expected wrapped store error, got %v", err)
	}
}
