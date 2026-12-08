package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"helpdesk/internal/model"
	"helpdesk/internal/service"
	"helpdesk/internal/testutil"
)

type ticketFixture struct {
	svc      *service.TicketService
	users    *testutil.MemUserStore
	tickets  *testutil.MemTicketStore
	triage   *testutil.RecordingEnqueuer
	asha     service.Actor
	bob      service.Actor
	staff    service.Actor
	admin    service.Actor
	staffID  uint
	customer *model.User
}

func newTicketFixture(t *testing.T) *ticketFixture {
	t.Helper()
	users := testutil.NewMemUserStore()
	tickets := testutil.NewMemTicketStore(users)
	triage := &testutil.RecordingEnqueuer{}

	asha := users.Add("Asha", "asha@example.com", model.RoleCustomer)
	bob := users.Add("Bob", "bob@example.com", model.RoleCustomer)
	staff := users.Add("Sam", "sam@example.com", model.RoleStaff)
	admin := users.Add("Ada", "ada@example.com", model.RoleAdmin)

	return &ticketFixture{
		svc:      service.NewTicketService(tickets, users, triage),
		users:    users,
		tickets:  tickets,
		triage:   triage,
		asha:     service.Actor{ID: asha.ID, Role: asha.Role},
		bob:      service.Actor{ID: bob.ID, Role: bob.Role},
		staff:    service.Actor{ID: staff.ID, Role: staff.Role},
		admin:    service.Actor{ID: admin.ID, Role: admin.Role},
		staffID:  staff.ID,
		customer: asha,
	}
}

func (f *ticketFixture) create(t *testing.T, actor service.Actor) *model.Ticket {
	t.Helper()
	ticket, err := f.svc.CreateTicket(context.Background(), actor, "Password reset problem", "I am not receiving the password reset email.")
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}
	return ticket
}

func ptr[T any](v T) *T { return &v }

func TestCreateTicketDefaultsAndEnqueue(t *testing.T) {
	f := newTicketFixture(t)

	ticket, err := f.svc.CreateTicket(context.Background(), f.asha, "  Password reset problem ", " Not receiving the email. ")
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}
	if ticket.Subject != "Password reset problem" || ticket.Body != "Not receiving the email." {
		t.Fatalf("expected trimmed subject/body, got %q / %q", ticket.Subject, ticket.Body)
	}
	if ticket.Status != model.TicketStatusOpen || ticket.Priority != model.PriorityMedium ||
		ticket.Category != model.CategoryOther || ticket.TriageStatus != model.TriagePending {
		t.Fatalf("unexpected defaults: %+v", ticket)
	}
	if ticket.CustomerID != f.asha.ID || ticket.Customer.Name != "Asha" {
		t.Fatalf("ticket not owned by creator: %+v", ticket)
	}
	if len(f.triage.IDs) != 1 || f.triage.IDs[0] != ticket.ID {
		t.Fatalf("expected ticket %d enqueued for triage, got %v", ticket.ID, f.triage.IDs)
	}
}

func TestCreateTicketWithFullQueueStillSucceeds(t *testing.T) {
	f := newTicketFixture(t)
	f.triage.Reject = true

	ticket := f.create(t, f.asha)
	if ticket.TriageStatus != model.TriagePending {
		t.Fatalf("expected ticket to stay pending, got %s", ticket.TriageStatus)
	}
}

func TestCreateTicketValidation(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()

	cases := map[string][2]string{
		"short subject": {"ab", "body"},
		"long subject":  {strings.Repeat("x", 256), "body"},
		"blank body":    {"Valid subject", "   "},
		"long body":     {"Valid subject", strings.Repeat("x", 10001)},
	}
	for name, in := range cases {
		if _, err := f.svc.CreateTicket(ctx, f.asha, in[0], in[1]); !errors.Is(err, service.ErrInvalidInput) {
			t.Errorf("%s: expected ErrInvalidInput, got %v", name, err)
		}
	}

	if _, err := f.svc.CreateTicket(ctx, f.staff, "Valid subject", "body"); !errors.Is(err, service.ErrForbidden) {
		t.Fatalf("staff creating ticket: expected ErrForbidden, got %v", err)
	}
	if len(f.triage.IDs) != 0 {
		t.Fatalf("invalid tickets must not be enqueued, got %v", f.triage.IDs)
	}
}

func TestCustomerCannotSeeOtherCustomersTickets(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()
	ashaTicket := f.create(t, f.asha)
	f.create(t, f.bob)

	if _, err := f.svc.GetTicket(ctx, f.bob, ashaTicket.ID); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("expected ErrTicketNotFound for other customer's ticket, got %v", err)
	}
	if _, err := f.svc.GetTicket(ctx, f.asha, 9999); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("expected ErrTicketNotFound for missing ticket, got %v", err)
	}
	if _, err := f.svc.GetTicket(ctx, f.asha, ashaTicket.ID); err != nil {
		t.Fatalf("owner should see ticket: %v", err)
	}
	if _, err := f.svc.GetTicket(ctx, f.staff, ashaTicket.ID); err != nil {
		t.Fatalf("staff should see ticket: %v", err)
	}

	page, err := f.svc.ListTickets(ctx, f.asha, service.ListTicketsParams{})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	if page.Total != 1 || len(page.Tickets) != 1 || page.Tickets[0].ID != ashaTicket.ID {
		t.Fatalf("customer must only list own tickets, got total=%d", page.Total)
	}

	all, err := f.svc.ListTickets(ctx, f.staff, service.ListTicketsParams{})
	if err != nil || all.Total != 2 {
		t.Fatalf("staff should list all tickets, total=%v err=%v", all, err)
	}
}

func TestListTicketsPaginationAndFilters(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()
	for range 5 {
		f.create(t, f.asha)
	}
	first := f.create(t, f.asha) // newest
	if _, err := f.svc.UpdateTicket(ctx, f.staff, first.ID, service.TicketUpdate{Priority: ptr(model.PriorityHigh)}); err != nil {
		t.Fatalf("UpdateTicket: %v", err)
	}

	page, err := f.svc.ListTickets(ctx, f.staff, service.ListTicketsParams{Page: 2, PageSize: 4})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	if page.Total != 6 || len(page.Tickets) != 2 || page.Page != 2 || page.PageSize != 4 {
		t.Fatalf("unexpected page: total=%d len=%d page=%d size=%d", page.Total, len(page.Tickets), page.Page, page.PageSize)
	}

	defaults, _ := f.svc.ListTickets(ctx, f.staff, service.ListTicketsParams{PageSize: 1000})
	if defaults.Page != 1 || defaults.PageSize != service.MaxPageSize {
		t.Fatalf("expected page 1 and capped page size, got %d/%d", defaults.Page, defaults.PageSize)
	}

	high, _ := f.svc.ListTickets(ctx, f.staff, service.ListTicketsParams{Priority: model.PriorityHigh})
	if high.Total != 1 || high.Tickets[0].ID != first.ID {
		t.Fatalf("priority filter failed, total=%d", high.Total)
	}

	if _, err := f.svc.ListTickets(ctx, f.staff, service.ListTicketsParams{Status: "bogus"}); !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for bad status filter, got %v", err)
	}
}

func TestUpdateTicketByStaff(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha)

	updated, err := f.svc.UpdateTicket(ctx, f.staff, ticket.ID, service.TicketUpdate{
		Status:      ptr(model.TicketStatusInProgress),
		Priority:    ptr(model.PriorityHigh),
		Category:    ptr(model.CategoryAccount),
		SetAssignee: true,
		AssigneeID:  ptr(f.staffID),
	})
	if err != nil {
		t.Fatalf("UpdateTicket: %v", err)
	}
	if updated.Status != model.TicketStatusInProgress || updated.Priority != model.PriorityHigh ||
		updated.Category != model.CategoryAccount || updated.AssigneeID == nil || *updated.AssigneeID != f.staffID {
		t.Fatalf("update not applied: %+v", updated)
	}
	if updated.Assignee == nil || updated.Assignee.Name != "Sam" {
		t.Fatalf("expected assignee loaded, got %+v", updated.Assignee)
	}

	// Assignee filter
	mine, _ := f.svc.ListTickets(ctx, f.staff, service.ListTicketsParams{AssigneeID: ptr(f.staffID)})
	if mine.Total != 1 {
		t.Fatalf("expected 1 ticket assigned to staff, got %d", mine.Total)
	}

	// Unassign with explicit null
	unassigned, err := f.svc.UpdateTicket(ctx, f.admin, ticket.ID, service.TicketUpdate{SetAssignee: true})
	if err != nil || unassigned.AssigneeID != nil {
		t.Fatalf("expected unassigned ticket, got %+v err=%v", unassigned.AssigneeID, err)
	}
}

func TestUpdateTicketResolvedAtLifecycle(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha)

	resolved, err := f.svc.UpdateTicket(ctx, f.staff, ticket.ID, service.TicketUpdate{Status: ptr(model.TicketStatusResolved)})
	if err != nil || resolved.ResolvedAt == nil {
		t.Fatalf("expected resolved_at set, got %v err=%v", resolved.ResolvedAt, err)
	}

	// Setting the same status again keeps the original timestamp.
	again, _ := f.svc.UpdateTicket(ctx, f.staff, ticket.ID, service.TicketUpdate{Status: ptr(model.TicketStatusResolved)})
	if !again.ResolvedAt.Equal(*resolved.ResolvedAt) {
		t.Fatalf("resolved_at must not change on no-op status update")
	}

	reopened, _ := f.svc.UpdateTicket(ctx, f.staff, ticket.ID, service.TicketUpdate{Status: ptr(model.TicketStatusOpen)})
	if reopened.ResolvedAt != nil {
		t.Fatalf("expected resolved_at cleared on reopen, got %v", reopened.ResolvedAt)
	}
}

func TestUpdateTicketRejections(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha)
	bobID := f.bob.ID

	tests := []struct {
		name  string
		actor service.Actor
		id    uint
		u     service.TicketUpdate
		want  error
	}{
		{"customer cannot update", f.asha, ticket.ID, service.TicketUpdate{Priority: ptr(model.PriorityHigh)}, service.ErrForbidden},
		{"empty update", f.staff, ticket.ID, service.TicketUpdate{}, service.ErrInvalidInput},
		{"invalid status", f.staff, ticket.ID, service.TicketUpdate{Status: ptr(model.TicketStatus("archived"))}, service.ErrInvalidInput},
		{"invalid priority", f.staff, ticket.ID, service.TicketUpdate{Priority: ptr(model.TicketPriority("urgent"))}, service.ErrInvalidInput},
		{"invalid category", f.staff, ticket.ID, service.TicketUpdate{Category: ptr(model.TicketCategory("sales"))}, service.ErrInvalidInput},
		{"customer as assignee", f.staff, ticket.ID, service.TicketUpdate{SetAssignee: true, AssigneeID: &bobID}, service.ErrInvalidAssignee},
		{"unknown assignee", f.staff, ticket.ID, service.TicketUpdate{SetAssignee: true, AssigneeID: ptr(uint(9999))}, service.ErrInvalidAssignee},
		{"missing ticket", f.staff, 9999, service.TicketUpdate{Priority: ptr(model.PriorityLow)}, service.ErrTicketNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.svc.UpdateTicket(ctx, tc.actor, tc.id, tc.u); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}

func TestCloseTicket(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha)

	if _, err := f.svc.CloseTicket(ctx, f.bob, ticket.ID); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("other customer closing: expected ErrTicketNotFound, got %v", err)
	}

	closed, err := f.svc.CloseTicket(ctx, f.asha, ticket.ID)
	if err != nil || closed.Status != model.TicketStatusClosed {
		t.Fatalf("owner close failed: status=%v err=%v", closed, err)
	}

	again, err := f.svc.CloseTicket(ctx, f.asha, ticket.ID)
	if err != nil || again.Status != model.TicketStatusClosed {
		t.Fatalf("closing twice should be a no-op, err=%v", err)
	}

	other := f.create(t, f.bob)
	if _, err := f.svc.CloseTicket(ctx, f.staff, other.ID); err != nil {
		t.Fatalf("staff should be able to close any ticket: %v", err)
	}
}

func TestRetriageTicket(t *testing.T) {
	f := newTicketFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha) // enqueued once on create
	_ = f.tickets.SetTriageStatus(ctx, ticket.ID, model.TriageFailed)

	if _, err := f.svc.RetriageTicket(ctx, f.asha, ticket.ID); !errors.Is(err, service.ErrForbidden) {
		t.Fatalf("customer re-triage: expected ErrForbidden, got %v", err)
	}

	got, err := f.svc.RetriageTicket(ctx, f.staff, ticket.ID)
	if err != nil {
		t.Fatalf("RetriageTicket: %v", err)
	}
	if got.TriageStatus != model.TriagePending {
		t.Fatalf("expected pending, got %s", got.TriageStatus)
	}
	if len(f.triage.IDs) != 2 || f.triage.IDs[1] != ticket.ID {
		t.Fatalf("expected ticket enqueued again, got %v", f.triage.IDs)
	}

	// Already processing: conflict.
	_ = f.tickets.SetTriageStatus(ctx, ticket.ID, model.TriageProcessing)
	if _, err := f.svc.RetriageTicket(ctx, f.staff, ticket.ID); !errors.Is(err, service.ErrTriageInProgress) {
		t.Fatalf("expected ErrTriageInProgress, got %v", err)
	}

	// Queue full: error, ticket stays pending for later.
	_ = f.tickets.SetTriageStatus(ctx, ticket.ID, model.TriageDone)
	f.triage.Reject = true
	if _, err := f.svc.RetriageTicket(ctx, f.admin, ticket.ID); !errors.Is(err, service.ErrTriageQueueFull) {
		t.Fatalf("expected ErrTriageQueueFull, got %v", err)
	}
	if tk, _ := f.tickets.FindByID(ctx, ticket.ID); tk.TriageStatus != model.TriagePending {
		t.Fatalf("ticket should stay pending when queue is full, got %s", tk.TriageStatus)
	}

	// Closed tickets can't be re-triaged; missing tickets are 404.
	f.triage.Reject = false
	_, _ = f.svc.CloseTicket(ctx, f.staff, ticket.ID)
	if _, err := f.svc.RetriageTicket(ctx, f.staff, ticket.ID); !errors.Is(err, service.ErrTicketClosed) {
		t.Fatalf("closed ticket: expected ErrTicketClosed, got %v", err)
	}
	if _, err := f.svc.RetriageTicket(ctx, f.staff, 9999); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("missing ticket: expected ErrTicketNotFound, got %v", err)
	}
}
