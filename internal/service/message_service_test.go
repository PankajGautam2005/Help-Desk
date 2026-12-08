package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"helpdesk/internal/model"
	"helpdesk/internal/service"
	"helpdesk/internal/testutil"
)

type messageFixture struct {
	*ticketFixture
	msgs     *service.MessageService
	messages *testutil.MemMessageStore
}

func newMessageFixture(t *testing.T) *messageFixture {
	t.Helper()
	tf := newTicketFixture(t)
	store := testutil.NewMemMessageStore(tf.tickets, tf.users)
	return &messageFixture{
		ticketFixture: tf,
		msgs:          service.NewMessageService(tf.svc, store),
		messages:      store,
	}
}

func (f *messageFixture) post(t *testing.T, actor service.Actor, ticketID uint, body string, internal bool) *model.Message {
	t.Helper()
	msg, err := f.msgs.PostMessage(context.Background(), actor, ticketID, body, internal)
	if err != nil {
		t.Fatalf("PostMessage(%q): %v", body, err)
	}
	return msg
}

func (f *messageFixture) ticket(t *testing.T, id uint) *model.Ticket {
	t.Helper()
	tk, err := f.svc.GetTicket(context.Background(), f.staff, id)
	if err != nil {
		t.Fatalf("GetTicket: %v", err)
	}
	return tk
}

func TestFirstReplyAtOnlyOnFirstPublicStaffReply(t *testing.T) {
	f := newMessageFixture(t)
	ticket := f.create(t, f.asha)

	// Customer follow-ups and internal notes never count as a first reply.
	f.post(t, f.asha, ticket.ID, "Any update?", false)
	note := f.post(t, f.staff, ticket.ID, "Checking mail logs", true)
	if !note.Internal || note.Author.Name != "Sam" {
		t.Fatalf("unexpected note: %+v", note)
	}
	if got := f.ticket(t, ticket.ID).FirstReplyAt; got != nil {
		t.Fatalf("first_reply_at must stay nil after customer message and internal note, got %v", got)
	}

	reply := f.post(t, f.staff, ticket.ID, "Please check your spam folder.", false)
	first := f.ticket(t, ticket.ID).FirstReplyAt
	if first == nil || !first.Equal(reply.CreatedAt) {
		t.Fatalf("expected first_reply_at = %v, got %v", reply.CreatedAt, first)
	}

	time.Sleep(time.Millisecond)
	f.post(t, f.admin, ticket.ID, "Following up.", false)
	if again := f.ticket(t, ticket.ID).FirstReplyAt; !again.Equal(*first) {
		t.Fatalf("first_reply_at must not change on later replies: %v -> %v", first, again)
	}
}

func TestCustomersNeverSeeInternalNotes(t *testing.T) {
	f := newMessageFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha)

	f.post(t, f.asha, ticket.ID, "Hello", false)
	f.post(t, f.staff, ticket.ID, "Internal: likely spam filter", true)
	f.post(t, f.staff, ticket.ID, "Check your spam folder", false)

	customerView, err := f.msgs.ListMessages(ctx, f.asha, ticket.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(customerView) != 2 {
		t.Fatalf("customer should see 2 public messages, got %d", len(customerView))
	}
	for _, m := range customerView {
		if m.Internal {
			t.Fatalf("customer saw internal note: %+v", m)
		}
	}

	staffView, _ := f.msgs.ListMessages(ctx, f.staff, ticket.ID)
	if len(staffView) != 3 {
		t.Fatalf("staff should see all 3 messages, got %d", len(staffView))
	}
	if staffView[0].Body != "Hello" || staffView[2].Body != "Check your spam folder" {
		t.Fatalf("messages must be oldest first: %q ... %q", staffView[0].Body, staffView[2].Body)
	}
}

func TestMessageAccessRules(t *testing.T) {
	f := newMessageFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha)

	if _, err := f.msgs.PostMessage(ctx, f.bob, ticket.ID, "hi", false); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("other customer posting: expected ErrTicketNotFound, got %v", err)
	}
	if _, err := f.msgs.ListMessages(ctx, f.bob, ticket.ID); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("other customer listing: expected ErrTicketNotFound, got %v", err)
	}
	if _, err := f.msgs.PostMessage(ctx, f.asha, ticket.ID, "sneaky", true); !errors.Is(err, service.ErrForbidden) {
		t.Fatalf("customer internal note: expected ErrForbidden, got %v", err)
	}
	if _, err := f.msgs.PostMessage(ctx, f.asha, ticket.ID, "   ", false); !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("blank body: expected ErrInvalidInput, got %v", err)
	}
	if _, err := f.msgs.PostMessage(ctx, f.asha, ticket.ID, strings.Repeat("x", 10001), false); !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("long body: expected ErrInvalidInput, got %v", err)
	}
	if _, err := f.msgs.PostMessage(ctx, f.staff, 9999, "hi", false); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("missing ticket: expected ErrTicketNotFound, got %v", err)
	}
}

func TestReplyStatusRules(t *testing.T) {
	f := newMessageFixture(t)
	ctx := context.Background()
	ticket := f.create(t, f.asha)

	// Staff reply on a resolved ticket does not reopen it.
	if _, err := f.svc.UpdateTicket(ctx, f.staff, ticket.ID, service.TicketUpdate{Status: ptr(model.TicketStatusResolved)}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	f.post(t, f.staff, ticket.ID, "Marked as resolved, let us know if not.", false)
	if got := f.ticket(t, ticket.ID); got.Status != model.TicketStatusResolved || got.ResolvedAt == nil {
		t.Fatalf("staff reply must not reopen: %s", got.Status)
	}

	// Customer reply on a resolved ticket reopens it.
	f.post(t, f.asha, ticket.ID, "Still not working.", false)
	if got := f.ticket(t, ticket.ID); got.Status != model.TicketStatusOpen || got.ResolvedAt != nil {
		t.Fatalf("customer reply should reopen: status=%s resolved_at=%v", got.Status, got.ResolvedAt)
	}

	// Closed tickets reject public replies from everyone, but accept internal notes.
	if _, err := f.svc.CloseTicket(ctx, f.asha, ticket.ID); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := f.msgs.PostMessage(ctx, f.asha, ticket.ID, "one more thing", false); !errors.Is(err, service.ErrTicketClosed) {
		t.Fatalf("customer reply on closed: expected ErrTicketClosed, got %v", err)
	}
	if _, err := f.msgs.PostMessage(ctx, f.staff, ticket.ID, "reply", false); !errors.Is(err, service.ErrTicketClosed) {
		t.Fatalf("staff reply on closed: expected ErrTicketClosed, got %v", err)
	}
	f.post(t, f.staff, ticket.ID, "Closing note for the team", true)
	if got := f.ticket(t, ticket.ID); got.Status != model.TicketStatusClosed {
		t.Fatalf("internal note must not change status, got %s", got.Status)
	}
}
