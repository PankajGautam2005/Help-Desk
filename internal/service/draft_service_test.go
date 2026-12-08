package service_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"helpdesk/internal/model"
	"helpdesk/internal/service"
	"helpdesk/internal/testutil"
)

type draftFixture struct {
	*ticketFixture
	drafts   *service.DraftService
	store    *testutil.MemDraftStore
	messages *testutil.MemMessageStore
	ticket   *model.Ticket
	draft    *model.AIDraft
}

func newDraftFixture(t *testing.T) *draftFixture {
	t.Helper()
	tf := newTicketFixture(t)
	messages := testutil.NewMemMessageStore(tf.tickets, tf.users)
	store := testutil.NewMemDraftStore(tf.tickets, messages)
	f := &draftFixture{
		ticketFixture: tf,
		drafts:        service.NewDraftService(tf.svc, store, messages),
		store:         store,
		messages:      messages,
	}
	f.ticket = f.create(t, f.asha)
	f.draft = f.addDraft(t, "Hi Asha, please check your spam folder.")
	return f
}

func (f *draftFixture) addDraft(t *testing.T, reply string) *model.AIDraft {
	t.Helper()
	d := &model.AIDraft{
		TicketID: f.ticket.ID, SuggestedCategory: model.CategoryAccount, SuggestedPriority: model.PriorityHigh,
		Reply: reply, Summary: "Reset email missing", Model: "llama3.1:8b", Steps: model.StringSlice{"step"},
	}
	if err := f.store.SaveTriageDraft(context.Background(), d); err != nil {
		t.Fatalf("SaveTriageDraft: %v", err)
	}
	return d
}

func TestApproveDraftSendsReplyAndAppliesSuggestions(t *testing.T) {
	f := newDraftFixture(t)
	ctx := context.Background()

	res, err := f.drafts.ApproveDraft(ctx, f.staff, f.draft.ID, nil)
	if err != nil {
		t.Fatalf("ApproveDraft: %v", err)
	}

	// Draft approved by the staff member.
	if res.Draft.Status != model.DraftApproved || res.Draft.ReviewedBy == nil || *res.Draft.ReviewedBy != f.staff.ID ||
		res.Draft.Reviewer == nil || res.Draft.Reviewer.Name != "Sam" {
		t.Fatalf("unexpected draft: %+v", res.Draft)
	}
	// Public message authored by the approving staff member, with the AI text.
	if res.Message.AuthorID != f.staff.ID || res.Message.Internal || res.Message.Body != f.draft.Reply || res.Message.Author.Name != "Sam" {
		t.Fatalf("unexpected message: %+v", res.Message)
	}
	// Suggestions applied, first reply recorded.
	if res.Ticket.Category != model.CategoryAccount || res.Ticket.Priority != model.PriorityHigh {
		t.Fatalf("suggestions not applied: %s/%s", res.Ticket.Category, res.Ticket.Priority)
	}
	if res.Ticket.FirstReplyAt == nil || !res.Ticket.FirstReplyAt.Equal(res.Message.CreatedAt) {
		t.Fatalf("expected first_reply_at = message time, got %v", res.Ticket.FirstReplyAt)
	}

	// The customer sees the reply as a normal staff message.
	msgs, _ := service.NewMessageService(f.svc, f.messages).ListMessages(ctx, f.asha, f.ticket.ID)
	if len(msgs) != 1 || msgs[0].Body != f.draft.Reply || msgs[0].Author.Role != model.RoleStaff {
		t.Fatalf("customer should see the approved reply, got %+v", msgs)
	}

	// A draft can only be approved (or rejected) once.
	if _, err := f.drafts.ApproveDraft(ctx, f.admin, f.draft.ID, nil); !errors.Is(err, service.ErrDraftAlreadyReviewed) {
		t.Fatalf("second approve: expected ErrDraftAlreadyReviewed, got %v", err)
	}
	if _, err := f.drafts.RejectDraft(ctx, f.admin, f.draft.ID); !errors.Is(err, service.ErrDraftAlreadyReviewed) {
		t.Fatalf("reject after approve: expected ErrDraftAlreadyReviewed, got %v", err)
	}
	if all, _ := f.messages.ListByTicket(ctx, f.ticket.ID, true); len(all) != 1 {
		t.Fatalf("expected exactly one message, got %d", len(all))
	}
}

func TestApproveDraftWithEditedReply(t *testing.T) {
	f := newDraftFixture(t)
	ctx := context.Background()

	edited := "  Hi Asha, I've resent the reset email; please also check spam.  "
	res, err := f.drafts.ApproveDraft(ctx, f.staff, f.draft.ID, &edited)
	if err != nil {
		t.Fatalf("ApproveDraft: %v", err)
	}
	if res.Message.Body != strings.TrimSpace(edited) {
		t.Fatalf("message should contain the edited text, got %q", res.Message.Body)
	}
	if res.Draft.Reply != f.draft.Reply {
		t.Fatalf("draft must keep the original AI reply, got %q", res.Draft.Reply)
	}
}

func TestApproveDraftValidationAndState(t *testing.T) {
	f := newDraftFixture(t)
	ctx := context.Background()

	blank := "   "
	if _, err := f.drafts.ApproveDraft(ctx, f.staff, f.draft.ID, &blank); !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("blank edit: expected ErrInvalidInput, got %v", err)
	}
	long := strings.Repeat("x", 10001)
	if _, err := f.drafts.ApproveDraft(ctx, f.staff, f.draft.ID, &long); !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("long edit: expected ErrInvalidInput, got %v", err)
	}
	if _, err := f.drafts.ApproveDraft(ctx, f.staff, 9999, nil); !errors.Is(err, service.ErrDraftNotFound) {
		t.Fatalf("missing draft: expected ErrDraftNotFound, got %v", err)
	}

	// Superseded drafts can't be approved.
	newer := f.addDraft(t, "Newer reply")
	if _, err := f.drafts.ApproveDraft(ctx, f.staff, f.draft.ID, nil); !errors.Is(err, service.ErrDraftAlreadyReviewed) {
		t.Fatalf("superseded draft: expected ErrDraftAlreadyReviewed, got %v", err)
	}

	// Closed tickets accept no replies, so drafts can't be approved.
	if _, err := f.svc.CloseTicket(ctx, f.asha, f.ticket.ID); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := f.drafts.ApproveDraft(ctx, f.staff, newer.ID, nil); !errors.Is(err, service.ErrTicketClosed) {
		t.Fatalf("closed ticket: expected ErrTicketClosed, got %v", err)
	}
	// ...but they can still be rejected.
	if d, err := f.drafts.RejectDraft(ctx, f.staff, newer.ID); err != nil || d.Status != model.DraftRejected {
		t.Fatalf("reject on closed ticket: %+v %v", d, err)
	}
}

func TestRejectDraft(t *testing.T) {
	f := newDraftFixture(t)
	ctx := context.Background()

	d, err := f.drafts.RejectDraft(ctx, f.staff, f.draft.ID)
	if err != nil {
		t.Fatalf("RejectDraft: %v", err)
	}
	if d.Status != model.DraftRejected || d.ReviewedBy == nil || *d.ReviewedBy != f.staff.ID {
		t.Fatalf("unexpected draft: %+v", d)
	}

	// Nothing sent, ticket unchanged.
	if msgs, _ := f.messages.ListByTicket(ctx, f.ticket.ID, true); len(msgs) != 0 {
		t.Fatalf("reject must not create messages, got %d", len(msgs))
	}
	tk, _ := f.svc.GetTicket(ctx, f.staff, f.ticket.ID)
	if tk.Category != model.CategoryOther || tk.Priority != model.PriorityMedium || tk.FirstReplyAt != nil {
		t.Fatalf("reject must not change the ticket: %+v", tk)
	}
	if _, err := f.drafts.ApproveDraft(ctx, f.staff, f.draft.ID, nil); !errors.Is(err, service.ErrDraftAlreadyReviewed) {
		t.Fatalf("approve after reject: expected ErrDraftAlreadyReviewed, got %v", err)
	}
}

func TestCustomersCannotSeeOrReviewDrafts(t *testing.T) {
	f := newDraftFixture(t)
	ctx := context.Background()

	// Even on their own ticket, customers get "not found".
	if _, err := f.drafts.ListDrafts(ctx, f.asha, f.ticket.ID); !errors.Is(err, service.ErrTicketNotFound) {
		t.Fatalf("customer list: expected ErrTicketNotFound, got %v", err)
	}
	if _, err := f.drafts.GetDraft(ctx, f.asha, f.draft.ID); !errors.Is(err, service.ErrDraftNotFound) {
		t.Fatalf("customer get: expected ErrDraftNotFound, got %v", err)
	}
	if _, err := f.drafts.ApproveDraft(ctx, f.asha, f.draft.ID, nil); !errors.Is(err, service.ErrDraftNotFound) {
		t.Fatalf("customer approve: expected ErrDraftNotFound, got %v", err)
	}
	if _, err := f.drafts.RejectDraft(ctx, f.asha, f.draft.ID); !errors.Is(err, service.ErrDraftNotFound) {
		t.Fatalf("customer reject: expected ErrDraftNotFound, got %v", err)
	}

	// Staff can list: newest first.
	f.addDraft(t, "second")
	list, err := f.drafts.ListDrafts(ctx, f.staff, f.ticket.ID)
	if err != nil || len(list) != 2 || list[0].Reply != "second" || list[1].Status != model.DraftRejected {
		t.Fatalf("staff list: %+v %v", list, err)
	}
}

func TestConcurrentApprovalsSendOneReply(t *testing.T) {
	f := newDraftFixture(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, conflicts := 0, 0
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.drafts.ApproveDraft(ctx, f.staff, f.draft.ID, nil)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, service.ErrDraftAlreadyReviewed):
				conflicts++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || conflicts != 9 {
		t.Fatalf("expected 1 success and 9 conflicts, got %d/%d", ok, conflicts)
	}
	if msgs, _ := f.messages.ListByTicket(ctx, f.ticket.ID, true); len(msgs) != 1 {
		t.Fatalf("expected exactly one message, got %d", len(msgs))
	}
}
