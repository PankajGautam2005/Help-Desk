package triage_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"helpdesk/internal/ai"
	"helpdesk/internal/model"
	"helpdesk/internal/repository"
	"helpdesk/internal/testutil"
	"helpdesk/internal/triage"
)

var emptyEffects = repository.TicketEffects{}

type fakeAI struct {
	result *ai.TriageResult
	err    error
	block  bool // wait for ctx cancellation, like a slow model during shutdown
	calls  int
	last   ai.TriageInput
}

func (f *fakeAI) Model() string { return "fake-model:1b" }

func (f *fakeAI) Triage(ctx context.Context, in ai.TriageInput) (*ai.TriageResult, error) {
	f.calls++
	f.last = in
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.result, nil
}

type fixture struct {
	users    *testutil.MemUserStore
	tickets  *testutil.MemTicketStore
	messages *testutil.MemMessageStore
	kb       *testutil.MemKBStore
	drafts   *testutil.MemDraftStore
	ai       *fakeAI
	proc     *triage.Processor
	asha     *model.User
	staff    *model.User
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	users := testutil.NewMemUserStore()
	tickets := testutil.NewMemTicketStore(users)
	messages := testutil.NewMemMessageStore(tickets, users)
	f := &fixture{
		users:    users,
		tickets:  tickets,
		messages: messages,
		kb:       testutil.NewMemKBStore(),
		drafts:   testutil.NewMemDraftStore(tickets, messages),
		ai: &fakeAI{result: &ai.TriageResult{
			Category: model.CategoryAccount, Priority: model.PriorityHigh,
			Reply: "Hi Asha, please check your spam folder.", Summary: "Reset email not received.",
		}},
		asha:  users.Add("Asha", "asha@example.com", model.RoleCustomer),
		staff: users.Add("Sam", "sam@example.com", model.RoleStaff),
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.proc = triage.NewProcessor(f.tickets, f.messages, f.kb, f.drafts, f.ai, logger)
	return f
}

func (f *fixture) ticket(t *testing.T, subject, body string, status model.TriageStatus) *model.Ticket {
	t.Helper()
	tk := &model.Ticket{
		Subject: subject, Body: body, CustomerID: f.asha.ID,
		Status: model.TicketStatusOpen, Priority: model.PriorityMedium, Category: model.CategoryOther,
		TriageStatus: status,
	}
	if err := f.tickets.Create(context.Background(), tk); err != nil {
		t.Fatalf("create ticket: %v", err)
	}
	return tk
}

func (f *fixture) triageStatus(t *testing.T, id uint) model.TriageStatus {
	t.Helper()
	tk, err := f.tickets.FindByID(context.Background(), id)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	return tk.TriageStatus
}

func TestProcessCreatesDraftWithContext(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// Context: a resolved similar ticket with a staff resolution, and a KB article.
	old := f.ticket(t, "Password reset email missing", "Never received the reset email", model.TriageDone)
	now := time.Now().UTC()
	_ = f.tickets.Update(ctx, old.ID, map[string]any{"status": model.TicketStatusResolved, "resolved_at": now})
	_ = f.messages.Create(ctx, &model.Message{TicketID: old.ID, AuthorID: f.staff.ID, Body: "It was in the spam folder.", CreatedAt: now}, emptyEffects)
	_ = f.kb.Create(ctx, &model.KBArticle{Title: "Password reset emails", Body: "Allow 10 minutes.", UpdatedAt: now})
	_ = f.kb.Create(ctx, &model.KBArticle{Title: "Refund policy", Body: "30 days.", UpdatedAt: now})

	tk := f.ticket(t, "Password reset problem", "I am not receiving the password reset email.", model.TriagePending)
	if err := f.proc.Process(ctx, tk.ID); err != nil {
		t.Fatalf("Process: %v", err)
	}

	// The AI saw the ticket, the customer's name and the context.
	in := f.ai.last
	if in.CustomerName != "Asha" || in.Subject != "Password reset problem" {
		t.Fatalf("unexpected AI input: %+v", in)
	}
	if len(in.SimilarTickets) != 1 || in.SimilarTickets[0].Resolution != "It was in the spam folder." {
		t.Fatalf("expected similar ticket with resolution, got %+v", in.SimilarTickets)
	}
	if len(in.Articles) != 1 || in.Articles[0].Title != "Password reset emails" {
		t.Fatalf("expected the password article only, got %+v", in.Articles)
	}

	drafts := f.drafts.All()
	if len(drafts) != 1 {
		t.Fatalf("expected 1 draft, got %d", len(drafts))
	}
	d := drafts[0]
	if d.TicketID != tk.ID || d.Status != model.DraftPendingReview || d.SuggestedCategory != model.CategoryAccount ||
		d.SuggestedPriority != model.PriorityHigh || d.Model != "fake-model:1b" || !strings.HasPrefix(d.Reply, "Hi Asha") {
		t.Fatalf("unexpected draft: %+v", d)
	}
	if len(d.Steps) != 4 || !strings.Contains(d.Steps[0], "1 similar") || !strings.Contains(d.Steps[1], "Password reset emails") {
		t.Fatalf("unexpected steps: %q", d.Steps)
	}
	if got := f.triageStatus(t, tk.ID); got != model.TriageDone {
		t.Fatalf("expected triage done, got %s", got)
	}

	// AI suggestions are NOT applied to the ticket and nothing is sent to the customer.
	stored, _ := f.tickets.FindByID(ctx, tk.ID)
	if stored.Category != model.CategoryOther || stored.Priority != model.PriorityMedium {
		t.Fatalf("triage must not change the ticket's category/priority: %+v", stored)
	}
	if msgs, _ := f.messages.ListByTicket(ctx, tk.ID, true); len(msgs) != 0 {
		t.Fatalf("triage must not post messages, got %d", len(msgs))
	}
}

func TestProcessSkipsTicketsThatAreNotPending(t *testing.T) {
	f := newFixture(t)
	for _, status := range []model.TriageStatus{model.TriageProcessing, model.TriageDone, model.TriageFailed} {
		tk := f.ticket(t, "Subject", "Body", status)
		if err := f.proc.Process(context.Background(), tk.ID); err != nil {
			t.Fatalf("%s: unexpected error %v", status, err)
		}
		if got := f.triageStatus(t, tk.ID); got != status {
			t.Fatalf("%s: status changed to %s", status, got)
		}
	}
	if err := f.proc.Process(context.Background(), 9999); err != nil {
		t.Fatalf("missing ticket: unexpected error %v", err)
	}
	if f.ai.calls != 0 {
		t.Fatalf("AI must not be called for skipped tickets, got %d calls", f.ai.calls)
	}
}

func TestProcessFailureMarksFailedAndKeepsPreviousDraft(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tk := f.ticket(t, "Password reset problem", "No email", model.TriagePending)

	if err := f.proc.Process(ctx, tk.ID); err != nil {
		t.Fatalf("first triage: %v", err)
	}

	// Re-triage fails: the earlier draft must stay pending_review.
	_ = f.tickets.SetTriageStatus(ctx, tk.ID, model.TriagePending)
	f.ai.err = ai.ErrUnavailable
	err := f.proc.Process(ctx, tk.ID)
	if !errors.Is(err, ai.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
	if got := f.triageStatus(t, tk.ID); got != model.TriageFailed {
		t.Fatalf("expected failed, got %s", got)
	}
	drafts := f.drafts.All()
	if len(drafts) != 1 || drafts[0].Status != model.DraftPendingReview {
		t.Fatalf("previous draft must survive a failed re-triage: %+v", drafts)
	}
}

func TestRetriageSupersedesPendingDraft(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tk := f.ticket(t, "Billing question", "Charged twice", model.TriagePending)

	_ = f.proc.Process(ctx, tk.ID)
	_ = f.tickets.SetTriageStatus(ctx, tk.ID, model.TriagePending)
	f.ai.result = &ai.TriageResult{Category: model.CategoryBilling, Priority: model.PriorityMedium, Reply: "New reply", Summary: "s"}
	if err := f.proc.Process(ctx, tk.ID); err != nil {
		t.Fatalf("re-triage: %v", err)
	}

	drafts := f.drafts.All()
	if len(drafts) != 2 || drafts[0].Status != model.DraftRejected ||
		drafts[1].Status != model.DraftPendingReview || drafts[1].Reply != "New reply" {
		t.Fatalf("expected old draft rejected and new one pending: %+v", drafts)
	}
}

func TestProcessCanceledReturnsTicketToPending(t *testing.T) {
	f := newFixture(t)
	f.ai.block = true
	tk := f.ticket(t, "Slow model", "Body", model.TriagePending)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	if err := f.proc.Process(ctx, tk.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if got := f.triageStatus(t, tk.ID); got != model.TriagePending {
		t.Fatalf("canceled triage must go back to pending, got %s", got)
	}
}

func TestRecover(t *testing.T) {
	f := newFixture(t)
	stuck := f.ticket(t, "Stuck", "Body", model.TriageProcessing)
	pending := f.ticket(t, "Pending", "Body", model.TriagePending)
	f.ticket(t, "Done", "Body", model.TriageDone)
	f.ticket(t, "Failed", "Body", model.TriageFailed)

	queue := &testutil.RecordingEnqueuer{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := triage.Recover(context.Background(), f.tickets, queue, 10, logger); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if got := f.triageStatus(t, stuck.ID); got != model.TriagePending {
		t.Fatalf("stuck ticket should be pending, got %s", got)
	}
	if len(queue.IDs) != 2 || queue.IDs[0] != stuck.ID || queue.IDs[1] != pending.ID {
		t.Fatalf("expected stuck+pending re-queued oldest first, got %v", queue.IDs)
	}

	// Capacity limits how many are queued.
	queue = &testutil.RecordingEnqueuer{}
	_ = triage.Recover(context.Background(), f.tickets, queue, 1, logger)
	if len(queue.IDs) != 1 {
		t.Fatalf("expected 1 ticket queued with capacity 1, got %v", queue.IDs)
	}
}
