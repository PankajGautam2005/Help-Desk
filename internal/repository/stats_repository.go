package repository

import (
	"context"
	"database/sql"
	"fmt"

	"gorm.io/gorm"
)

// StatsSnapshot is the raw aggregate data behind GET /admin/stats. Counts are keyed by the
// column value; keys with zero rows are absent (the service zero-fills them).
type StatsSnapshot struct {
	TicketsByStatus   map[string]int64
	TicketsByPriority map[string]int64
	TicketsByCategory map[string]int64
	TriageByStatus    map[string]int64
	UsersByRole       map[string]int64
	// DraftsByState uses the draft status, except that rejected drafts with no reviewer
	// (replaced by a re-triage) are reported as "superseded" so they don't count as human rejections.
	DraftsByState map[string]int64

	// UnassignedActive counts open / in_progress tickets that have no assignee.
	UnassignedActive int64

	// Averages are nil when no ticket qualifies.
	AvgFirstReplySeconds  *float64
	TicketsWithFirstReply int64
	AvgResolutionSeconds  *float64
	TicketsResolved       int64
}

// StatsRepository runs read-only aggregate queries for analytics.
type StatsRepository struct {
	db *gorm.DB
}

func NewStatsRepository(db *gorm.DB) *StatsRepository {
	return &StatsRepository{db: db}
}

// Snapshot gathers all analytics numbers. The queries only aggregate (GROUP BY / AVG), so they
// stay cheap with the existing indexes at MVP scale; they are not run in one transaction, so the
// numbers can differ by a request or two on a busy system.
func (r *StatsRepository) Snapshot(ctx context.Context) (*StatsSnapshot, error) {
	s := &StatsSnapshot{}

	groups := []struct {
		dest  *map[string]int64
		table string
		expr  string
	}{
		{&s.TicketsByStatus, "tickets", "status"},
		{&s.TicketsByPriority, "tickets", "priority"},
		{&s.TicketsByCategory, "tickets", "category"},
		{&s.TriageByStatus, "tickets", "triage_status"},
		{&s.UsersByRole, "users", "role"},
		{&s.DraftsByState, "ai_drafts", "CASE WHEN status = 'rejected' AND reviewed_by IS NULL THEN 'superseded' ELSE status END"},
	}
	for _, g := range groups {
		counts, err := r.countBy(ctx, g.table, g.expr)
		if err != nil {
			return nil, err
		}
		*g.dest = counts
	}

	var times struct {
		AvgFirstReply    sql.NullFloat64
		WithFirstReply   int64
		AvgResolution    sql.NullFloat64
		Resolved         int64
		UnassignedActive int64
	}
	err := r.db.WithContext(ctx).Raw(`
		SELECT
			AVG(EXTRACT(EPOCH FROM (first_reply_at - created_at)))::float8 AS avg_first_reply,
			COUNT(first_reply_at)                                          AS with_first_reply,
			AVG(EXTRACT(EPOCH FROM (resolved_at - created_at)))::float8    AS avg_resolution,
			COUNT(resolved_at)                                             AS resolved,
			COUNT(*) FILTER (WHERE assignee_id IS NULL AND status IN ('open', 'in_progress')) AS unassigned_active
		FROM tickets`).Scan(&times).Error
	if err != nil {
		return nil, fmt.Errorf("ticket timing stats: %w", err)
	}
	s.TicketsWithFirstReply = times.WithFirstReply
	s.TicketsResolved = times.Resolved
	s.UnassignedActive = times.UnassignedActive
	if times.AvgFirstReply.Valid {
		s.AvgFirstReplySeconds = &times.AvgFirstReply.Float64
	}
	if times.AvgResolution.Valid {
		s.AvgResolutionSeconds = &times.AvgResolution.Float64
	}
	return s, nil
}

// countBy returns COUNT(*) grouped by expr. table and expr are compile-time constants from
// Snapshot, never user input.
func (r *StatsRepository) countBy(ctx context.Context, table, expr string) (map[string]int64, error) {
	var rows []struct {
		Key   string
		Total int64
	}
	query := fmt.Sprintf("SELECT %s AS key, COUNT(*) AS total FROM %s GROUP BY 1", expr, table)
	if err := r.db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("count %s by %s: %w", table, expr, err)
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[row.Key] = row.Total
	}
	return out, nil
}
