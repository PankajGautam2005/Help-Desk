package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"helpdesk/internal/model"
	"helpdesk/migrations"

	"gorm.io/gorm"
)

// testDB connects to TEST_DATABASE_URL, applies migrations and empties all tables.
// Tests using it are skipped when the variable is unset, so `go test ./...` needs no database.
// WARNING: the target database is wiped; never point it at real data.
func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}

	if _, err := RunMigrations(migrations.FS, url); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	db, err := OpenPostgres(context.Background(), url, false)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	if err := db.Exec("TRUNCATE ai_drafts, messages, kb_articles, tickets, users RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return db
}

func mustCreateUser(t *testing.T, repo *UserRepository, name string, role model.UserRole) *model.User {
	t.Helper()
	u := &model.User{Name: name, Email: name + "@example.com", PasswordHash: "x", Role: role}
	if err := repo.Create(context.Background(), u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u
}

func TestTicketRepositoryPostgres(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewUserRepository(db)
	tickets := NewTicketRepository(db)

	asha := mustCreateUser(t, users, "asha", model.RoleCustomer)
	bob := mustCreateUser(t, users, "bob", model.RoleCustomer)
	staff := mustCreateUser(t, users, "sam", model.RoleStaff)

	newTicket := func(customer *model.User, subject string) *model.Ticket {
		tk := &model.Ticket{
			Subject: subject, Body: "body", CustomerID: customer.ID,
			Status: model.TicketStatusOpen, Priority: model.PriorityMedium,
			Category: model.CategoryOther, TriageStatus: model.TriagePending,
			Customer: *customer, // must NOT be re-inserted (Omit associations)
		}
		if err := tickets.Create(ctx, tk); err != nil {
			t.Fatalf("create ticket: %v", err)
		}
		return tk
	}
	t1 := newTicket(asha, "first")
	newTicket(asha, "second")
	t3 := newTicket(bob, "third")

	got, err := tickets.FindByID(ctx, t1.ID)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if got.Customer.Name != "asha" || got.Assignee != nil || got.CreatedAt.IsZero() {
		t.Fatalf("unexpected ticket: %+v", got)
	}
	if _, err := tickets.FindByID(ctx, 9999); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Update with a map, including assignment and timestamps.
	now := time.Now().UTC().Truncate(time.Microsecond)
	err = tickets.Update(ctx, t3.ID, map[string]any{
		"status": model.TicketStatusResolved, "priority": model.PriorityHigh,
		"assignee_id": &staff.ID, "resolved_at": now, "updated_at": now,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, _ = tickets.FindByID(ctx, t3.ID)
	if got.Status != model.TicketStatusResolved || got.Assignee == nil || got.Assignee.Name != "sam" ||
		got.ResolvedAt == nil || !got.ResolvedAt.Equal(now) {
		t.Fatalf("update not persisted: %+v", got)
	}

	// Clearing nullable columns with nil.
	if err := tickets.Update(ctx, t3.ID, map[string]any{"assignee_id": (*uint)(nil), "resolved_at": nil}); err != nil {
		t.Fatalf("Update to NULL: %v", err)
	}
	got, _ = tickets.FindByID(ctx, t3.ID)
	if got.AssigneeID != nil || got.ResolvedAt != nil {
		t.Fatalf("expected NULLs, got assignee=%v resolved=%v", got.AssigneeID, got.ResolvedAt)
	}
	if err := tickets.Update(ctx, 9999, map[string]any{"priority": model.PriorityLow}); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound on missing ticket, got %v", err)
	}

	// The database rejects invalid enum values.
	if err := tickets.Update(ctx, t1.ID, map[string]any{"status": "archived"}); err == nil {
		t.Fatal("expected CHECK constraint violation")
	}

	// Listing: filter, count, order (newest first), pagination.
	list, total, err := tickets.List(ctx, TicketFilter{CustomerID: &asha.ID, Limit: 1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if total != 2 || len(list) != 1 || list[0].Subject != "second" || list[0].Customer.Name != "asha" {
		t.Fatalf("unexpected list: total=%d items=%+v", total, list)
	}
	list, total, _ = tickets.List(ctx, TicketFilter{CustomerID: &asha.ID, Limit: 1, Offset: 1})
	if total != 2 || len(list) != 1 || list[0].Subject != "first" {
		t.Fatalf("unexpected second page: total=%d items=%+v", total, list)
	}
	_, total, _ = tickets.List(ctx, TicketFilter{Priority: model.PriorityHigh, Limit: 10})
	if total != 1 {
		t.Fatalf("expected 1 high-priority ticket, got %d", total)
	}
	list, total, _ = tickets.List(ctx, TicketFilter{Status: model.TicketStatusClosed, Limit: 10})
	if total != 0 || list == nil || len(list) != 0 {
		t.Fatalf("expected empty non-nil list, got %v (total %d)", list, total)
	}

	// The user count proves Create didn't duplicate the associated customer.
	assertUserCount(t, db, 3)
}

func assertUserCount(t *testing.T, db *gorm.DB, want int64) {
	t.Helper()
	var n int64
	db.Model(&model.User{}).Count(&n)
	if n != want {
		t.Fatalf("expected %d users, got %d", want, n)
	}
}

func TestMessageRepositoryPostgres(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewUserRepository(db)
	tickets := NewTicketRepository(db)
	messages := NewMessageRepository(db)

	asha := mustCreateUser(t, users, "asha", model.RoleCustomer)
	staff := mustCreateUser(t, users, "sam", model.RoleStaff)
	tk := &model.Ticket{
		Subject: "s", Body: "b", CustomerID: asha.ID, Status: model.TicketStatusResolved,
		Priority: model.PriorityMedium, Category: model.CategoryOther, TriageStatus: model.TriagePending,
	}
	if err := tickets.Create(ctx, tk); err != nil {
		t.Fatalf("create ticket: %v", err)
	}
	resolvedAt := time.Now().UTC()
	_ = tickets.Update(ctx, tk.ID, map[string]any{"resolved_at": resolvedAt})

	post := func(author *model.User, body string, internal bool, eff TicketEffects) *model.Message {
		t.Helper()
		m := &model.Message{
			TicketID: tk.ID, AuthorID: author.ID, Body: body, Internal: internal,
			CreatedAt: time.Now().UTC().Truncate(time.Microsecond),
			Author:    *author, // must NOT be re-inserted
		}
		if err := messages.Create(ctx, m, eff); err != nil {
			t.Fatalf("create message: %v", err)
		}
		return m
	}

	// Internal note: no effects.
	post(staff, "note", true, TicketEffects{})
	got, _ := tickets.FindByID(ctx, tk.ID)
	if got.FirstReplyAt != nil || got.Status != model.TicketStatusResolved {
		t.Fatalf("internal note must not change ticket: %+v", got)
	}

	// First public staff reply sets first_reply_at; a later one doesn't move it.
	first := post(staff, "reply 1", false, TicketEffects{MarkFirstReply: true})
	time.Sleep(2 * time.Millisecond)
	second := post(staff, "reply 2", false, TicketEffects{MarkFirstReply: true})
	got, _ = tickets.FindByID(ctx, tk.ID)
	if got.FirstReplyAt == nil || !got.FirstReplyAt.Equal(first.CreatedAt) {
		t.Fatalf("expected first_reply_at=%v, got %v", first.CreatedAt, got.FirstReplyAt)
	}
	if !got.UpdatedAt.Equal(second.CreatedAt) {
		t.Fatalf("expected updated_at bumped to latest message %v, got %v", second.CreatedAt, got.UpdatedAt)
	}

	// Customer reply reopens a resolved ticket.
	post(asha, "still broken", false, TicketEffects{ReopenIfResolved: true})
	got, _ = tickets.FindByID(ctx, tk.ID)
	if got.Status != model.TicketStatusOpen || got.ResolvedAt != nil {
		t.Fatalf("expected reopened ticket, got status=%s resolved_at=%v", got.Status, got.ResolvedAt)
	}

	// ReopenIfResolved is a no-op on non-resolved tickets.
	_ = tickets.Update(ctx, tk.ID, map[string]any{"status": model.TicketStatusClosed})
	post(asha, "late", false, TicketEffects{ReopenIfResolved: true})
	got, _ = tickets.FindByID(ctx, tk.ID)
	if got.Status != model.TicketStatusClosed {
		t.Fatalf("closed ticket must not be reopened, got %s", got.Status)
	}

	public, err := messages.ListByTicket(ctx, tk.ID, false)
	if err != nil {
		t.Fatalf("ListByTicket: %v", err)
	}
	if len(public) != 4 || public[0].Body != "reply 1" || public[0].Author.Name != "sam" {
		t.Fatalf("unexpected public messages: %+v", public)
	}
	all, _ := messages.ListByTicket(ctx, tk.ID, true)
	if len(all) != 5 || all[0].Body != "note" {
		t.Fatalf("expected 5 messages oldest first, got %d", len(all))
	}

	// Message for a missing ticket fails the FK and rolls back.
	bad := &model.Message{TicketID: 9999, AuthorID: asha.ID, Body: "x", CreatedAt: time.Now().UTC()}
	if err := messages.Create(ctx, bad, TicketEffects{MarkFirstReply: true}); err == nil {
		t.Fatal("expected foreign key error")
	}
	assertUserCount(t, db, 2)
}

func TestKBRepositoryPostgres(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	kb := NewKBRepository(db)

	seed := func(title, body string) *model.KBArticle {
		t.Helper()
		a := &model.KBArticle{Title: title, Body: body, UpdatedAt: time.Now().UTC()}
		if err := kb.Create(ctx, a); err != nil {
			t.Fatalf("create article: %v", err)
		}
		return a
	}
	bodyMatch := seed("Account security tips", "Never share your password reset links with anyone.")
	titleMatch := seed("Password reset emails", "Allow up to ten minutes and check your spam folder.")
	refunds := seed("Refund policy", "Refunds are issued within 30 days of purchase.")

	search := func(q string) ([]model.KBArticle, int64) {
		t.Helper()
		items, total, err := kb.Search(ctx, KBSearch{Query: q, Limit: 10})
		if err != nil {
			t.Fatalf("Search(%q): %v", q, err)
		}
		return items, total
	}

	// Title matches rank above body-only matches.
	items, total := search("password reset")
	if total != 2 || items[0].ID != titleMatch.ID || items[1].ID != bodyMatch.ID {
		t.Fatalf("expected title match first, got total=%d %+v", total, items)
	}

	// Stemming: "emailing" matches "emails"; "refunded" matches "Refunds".
	if _, total := search("emailing"); total != 1 {
		t.Fatalf("stemming: expected 1 match for 'emailing', got %d", total)
	}
	if items, _ := search("refunded"); len(items) != 1 || items[0].ID != refunds.ID {
		t.Fatalf("stemming: expected refund article, got %+v", items)
	}

	// Web-search syntax: exclusion, OR, and phrases.
	if items, _ := search("password -spam"); len(items) != 1 || items[0].ID != bodyMatch.ID {
		t.Fatalf("exclusion: expected only body match, got %+v", items)
	}
	if _, total := search("refund OR spam"); total != 2 {
		t.Fatalf("OR: expected 2 matches, got %d", total)
	}
	if _, total := search(`"spam folder"`); total != 1 {
		t.Fatalf("phrase: expected 1 match, got %d", total)
	}

	// Stop-words only / no matches: empty result, no error.
	if items, total := search("the and of"); total != 0 || items == nil {
		t.Fatalf("stop words: expected empty non-nil result, got %v (%d)", items, total)
	}

	// Empty query lists everything, most recently updated first.
	time.Sleep(2 * time.Millisecond)
	refunds.Title, refunds.UpdatedAt = "Refund policy (2026)", time.Now().UTC()
	if err := kb.Update(ctx, refunds); err != nil {
		t.Fatalf("Update: %v", err)
	}
	items, total = search("")
	if total != 3 || items[0].ID != refunds.ID || items[0].Title != "Refund policy (2026)" {
		t.Fatalf("list: expected updated article first, got total=%d %+v", total, items)
	}

	// Pagination
	page, total, _ := kb.Search(ctx, KBSearch{Limit: 1, Offset: 2})
	if total != 3 || len(page) != 1 {
		t.Fatalf("pagination: total=%d len=%d", total, len(page))
	}

	// Not-found handling
	if err := kb.Update(ctx, &model.KBArticle{ID: 9999, Title: "x", Body: "y", UpdatedAt: time.Now()}); err != ErrNotFound {
		t.Fatalf("update missing: expected ErrNotFound, got %v", err)
	}
	if err := kb.Delete(ctx, refunds.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := kb.Delete(ctx, refunds.ID); err != ErrNotFound {
		t.Fatalf("delete twice: expected ErrNotFound, got %v", err)
	}
	if _, err := kb.FindByID(ctx, refunds.ID); err != ErrNotFound {
		t.Fatalf("find deleted: expected ErrNotFound, got %v", err)
	}

	// The search expression must match the GIN index expression (migration 000002).
	var plan []string
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
			return err
		}
		return tx.Raw("EXPLAIN SELECT id FROM kb_articles WHERE "+kbDocument+" @@ websearch_to_tsquery('english', ?)", "password").
			Scan(&plan).Error
	})
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "idx_kb_articles_fts") {
		t.Fatalf("search does not use idx_kb_articles_fts; plan:\n%s", strings.Join(plan, "\n"))
	}
}

func TestTriageRepositoryPostgres(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewUserRepository(db)
	tickets := NewTicketRepository(db)
	messages := NewMessageRepository(db)
	kb := NewKBRepository(db)
	drafts := NewDraftRepository(db)

	asha := mustCreateUser(t, users, "asha", model.RoleCustomer)
	staff := mustCreateUser(t, users, "sam", model.RoleStaff)
	now := time.Now().UTC().Truncate(time.Microsecond)

	mk := func(subject, body string, resolved bool, triage model.TriageStatus) *model.Ticket {
		t.Helper()
		tk := &model.Ticket{Subject: subject, Body: body, CustomerID: asha.ID, Status: model.TicketStatusOpen,
			Priority: model.PriorityMedium, Category: model.CategoryOther, TriageStatus: triage}
		if err := tickets.Create(ctx, tk); err != nil {
			t.Fatalf("create: %v", err)
		}
		if resolved {
			_ = tickets.Update(ctx, tk.ID, map[string]any{"status": model.TicketStatusResolved, "resolved_at": now})
		}
		return tk
	}
	resolvedReset := mk("Password reset email never arrives", "The reset link email is missing", true, model.TriageDone)
	resolvedBilling := mk("Charged twice", "My card was billed two times this month", true, model.TriageDone)
	mk("Password reset again", "Still no email", false, model.TriageDone) // unresolved: never returned
	current := mk("Password reset problem", "I am not receiving the password reset email.", false, model.TriagePending)

	// --- FindSimilarResolved: ANY word matches, only resolved tickets, never the ticket itself.
	similar, err := tickets.FindSimilarResolved(ctx, current.Subject+" "+current.Body, current.ID, 3)
	if err != nil {
		t.Fatalf("FindSimilarResolved: %v", err)
	}
	if len(similar) != 1 || similar[0].ID != resolvedReset.ID {
		t.Fatalf("expected only the resolved reset ticket, got %+v", similar)
	}
	if got, _ := tickets.FindSimilarResolved(ctx, "billed twice card", 0, 3); len(got) != 1 || got[0].ID != resolvedBilling.ID {
		t.Fatalf("expected billing ticket, got %+v", got)
	}
	if got, err := tickets.FindSimilarResolved(ctx, "the and of", 0, 3); err != nil || len(got) != 0 {
		t.Fatalf("stop words only: expected no results, got %v err=%v", got, err)
	}
	if got, err := tickets.FindSimilarResolved(ctx, "a&b | c ! (d) 'e' :*", 0, 3); err != nil {
		t.Fatalf("tsquery syntax characters must be safe, got %v (%v)", err, got)
	}

	// --- KB MatchAny vs default AND search.
	_ = kb.Create(ctx, &model.KBArticle{Title: "Password reset emails", Body: "Allow ten minutes.", UpdatedAt: now})
	ticketText := "Password reset problem I am not receiving the password reset email."
	if _, total, _ := kb.Search(ctx, KBSearch{Query: ticketText, Limit: 3}); total != 0 {
		t.Fatalf("AND search with full ticket text should not match, got %d", total)
	}
	if items, total, err := kb.Search(ctx, KBSearch{Query: ticketText, MatchAny: true, Limit: 3}); err != nil || total != 1 || items[0].Title != "Password reset emails" {
		t.Fatalf("MatchAny search: total=%d err=%v", total, err)
	}

	// --- LatestStaffReply ignores customer messages and internal notes.
	post := func(author *model.User, body string, internal bool) {
		t.Helper()
		m := &model.Message{TicketID: resolvedReset.ID, AuthorID: author.ID, Body: body, Internal: internal, CreatedAt: time.Now().UTC()}
		if err := messages.Create(ctx, m, TicketEffects{}); err != nil {
			t.Fatalf("message: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := messages.LatestStaffReply(ctx, resolvedReset.ID); err != ErrNotFound {
		t.Fatalf("no replies yet: expected ErrNotFound, got %v", err)
	}
	post(staff, "Check your spam folder.", false)
	post(staff, "internal: was spam filter", true)
	post(asha, "Found it, thanks!", false)
	reply, err := messages.LatestStaffReply(ctx, resolvedReset.ID)
	if err != nil || reply.Body != "Check your spam folder." {
		t.Fatalf("expected staff public reply, got %+v err=%v", reply, err)
	}

	// --- Claim / status transitions.
	if ok, _ := tickets.ClaimForTriage(ctx, current.ID); !ok {
		t.Fatal("first claim should succeed")
	}
	if ok, _ := tickets.ClaimForTriage(ctx, current.ID); ok {
		t.Fatal("second claim must fail (already processing)")
	}
	if ok, _ := tickets.MarkTriagePending(ctx, current.ID); ok {
		t.Fatal("MarkTriagePending must not touch a processing ticket")
	}
	if n, _ := tickets.ResetStuckTriage(ctx); n != 1 {
		t.Fatalf("expected 1 stuck ticket reset, got %d", n)
	}
	if ids, _ := tickets.ListPendingTriage(ctx, 10); len(ids) != 1 || ids[0] != current.ID {
		t.Fatalf("expected current ticket pending, got %v", ids)
	}
	if err := tickets.SetTriageStatus(ctx, 9999, model.TriageFailed); err != ErrNotFound {
		t.Fatalf("SetTriageStatus missing: expected ErrNotFound, got %v", err)
	}
	before, _ := tickets.FindByID(ctx, current.ID)

	// --- SaveTriageDraft: supersedes the pending draft and marks the ticket done, atomically.
	save := func(reply string) *model.AIDraft {
		t.Helper()
		d := &model.AIDraft{TicketID: current.ID, SuggestedCategory: model.CategoryAccount, SuggestedPriority: model.PriorityHigh,
			Reply: reply, Summary: "s", Model: "llama3.1:8b", Steps: model.StringSlice{"step 1", "step 2"}}
		if err := drafts.SaveTriageDraft(ctx, d); err != nil {
			t.Fatalf("SaveTriageDraft: %v", err)
		}
		return d
	}
	first := save("first")
	second := save("second")

	var stored []model.AIDraft
	db.Order("id").Find(&stored)
	if len(stored) != 2 || stored[0].ID != first.ID || stored[0].Status != model.DraftRejected || stored[0].ReviewedBy != nil ||
		stored[1].ID != second.ID || stored[1].Status != model.DraftPendingReview {
		t.Fatalf("unexpected drafts: %+v", stored)
	}
	if len(stored[1].Steps) != 2 || stored[1].Steps[1] != "step 2" || stored[1].Model != "llama3.1:8b" {
		t.Fatalf("steps/model not persisted: %+v", stored[1])
	}
	after, _ := tickets.FindByID(ctx, current.ID)
	if after.TriageStatus != model.TriageDone {
		t.Fatalf("expected triage done, got %s", after.TriageStatus)
	}
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("triage must not bump the ticket's updated_at")
	}

	// Invalid AI values are rejected by the database and roll back the whole transaction.
	bad := &model.AIDraft{TicketID: current.ID, SuggestedCategory: "sales", SuggestedPriority: model.PriorityHigh, Reply: "r", Summary: "s", Model: "m"}
	if err := drafts.SaveTriageDraft(ctx, bad); err == nil {
		t.Fatal("expected CHECK violation")
	}
	var pending int64
	db.Model(&model.AIDraft{}).Where("status = ?", model.DraftPendingReview).Count(&pending)
	if pending != 1 {
		t.Fatalf("rollback failed: expected the second draft still pending, got %d pending", pending)
	}

	// The ticket similarity query uses idx_tickets_fts.
	var plan []string
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
			return err
		}
		return tx.Raw("EXPLAIN SELECT id FROM tickets WHERE "+ticketDocument+" @@ "+anyWordsTSQuery, "password reset").Scan(&plan).Error
	})
	if err != nil || !strings.Contains(strings.Join(plan, "\n"), "idx_tickets_fts") {
		t.Fatalf("similar-ticket search does not use idx_tickets_fts (err=%v):\n%s", err, strings.Join(plan, "\n"))
	}
}

func TestDraftReviewPostgres(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewUserRepository(db)
	tickets := NewTicketRepository(db)
	messages := NewMessageRepository(db)
	drafts := NewDraftRepository(db)

	asha := mustCreateUser(t, users, "asha", model.RoleCustomer)
	staff := mustCreateUser(t, users, "sam", model.RoleStaff)
	tk := &model.Ticket{Subject: "Password reset", Body: "No email", CustomerID: asha.ID, Status: model.TicketStatusOpen,
		Priority: model.PriorityMedium, Category: model.CategoryOther, TriageStatus: model.TriagePending}
	if err := tickets.Create(ctx, tk); err != nil {
		t.Fatalf("create ticket: %v", err)
	}
	newDraft := func(reply string) *model.AIDraft {
		t.Helper()
		d := &model.AIDraft{TicketID: tk.ID, SuggestedCategory: model.CategoryAccount, SuggestedPriority: model.PriorityHigh,
			Reply: reply, Summary: "s", Model: "llama3.1:8b"}
		if err := drafts.SaveTriageDraft(ctx, d); err != nil {
			t.Fatalf("SaveTriageDraft: %v", err)
		}
		return d
	}
	countMessages := func() int64 {
		var n int64
		db.Model(&model.Message{}).Where("ticket_id = ?", tk.ID).Count(&n)
		return n
	}

	// A failing step rolls back the whole approval: a reviewer that doesn't exist violates the
	// message author FK after the draft row was already updated inside the transaction.
	d1 := newDraft("first")
	if _, err := drafts.Approve(ctx, DraftApproval{DraftID: d1.ID, ReviewerID: 9999, Reply: "x", At: time.Now().UTC()}); err == nil {
		t.Fatal("expected FK error")
	}
	got, _ := drafts.FindByID(ctx, d1.ID)
	if got.Status != model.DraftPendingReview || got.ReviewedBy != nil || countMessages() != 0 {
		t.Fatalf("approval must be all-or-nothing: draft=%+v messages=%d", got, countMessages())
	}

	// Concurrent approvals of the same draft: exactly one wins, exactly one message is sent.
	const n = 10
	results := make(chan error, n)
	for i := range n {
		go func() {
			_, err := drafts.Approve(ctx, DraftApproval{
				DraftID: d1.ID, ReviewerID: staff.ID, Reply: fmt.Sprintf("reply %d", i), At: time.Now().UTC(),
			})
			results <- err
		}()
	}
	wins, conflicts := 0, 0
	for range n {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if wins != 1 || conflicts != n-1 || countMessages() != 1 {
		t.Fatalf("expected 1 win, %d conflicts, 1 message; got %d, %d, %d", n-1, wins, conflicts, countMessages())
	}

	got, _ = drafts.FindByID(ctx, d1.ID)
	if got.Status != model.DraftApproved || got.ReviewedBy == nil || *got.ReviewedBy != staff.ID || got.Reviewer.Name != "sam" || got.Reply != "first" {
		t.Fatalf("unexpected approved draft: %+v", got)
	}
	ticket, _ := tickets.FindByID(ctx, tk.ID)
	msg, _ := messages.LatestStaffReply(ctx, tk.ID)
	if ticket.Category != model.CategoryAccount || ticket.Priority != model.PriorityHigh ||
		ticket.FirstReplyAt == nil || !ticket.FirstReplyAt.Equal(msg.CreatedAt) || msg.AuthorID != staff.ID || msg.Internal {
		t.Fatalf("approval effects missing: ticket=%+v msg=%+v", ticket, msg)
	}

	// Reject: no message, reviewer recorded; then conflict on re-review.
	d2 := newDraft("second")
	if err := drafts.Reject(ctx, d2.ID, staff.ID); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	got, _ = drafts.FindByID(ctx, d2.ID)
	if got.Status != model.DraftRejected || got.ReviewedBy == nil || countMessages() != 1 {
		t.Fatalf("unexpected rejected draft: %+v (messages %d)", got, countMessages())
	}
	if err := drafts.Reject(ctx, d2.ID, staff.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("re-reject: expected ErrConflict, got %v", err)
	}
	if _, err := drafts.Approve(ctx, DraftApproval{DraftID: 9999, ReviewerID: staff.ID, Reply: "x", At: time.Now()}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing draft: expected ErrNotFound, got %v", err)
	}

	list, err := drafts.ListByTicket(ctx, tk.ID)
	if err != nil || len(list) != 2 || list[0].ID != d2.ID || list[1].Reviewer == nil {
		t.Fatalf("ListByTicket: %+v %v", list, err)
	}
}

func TestStatsSnapshotPostgres(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewUserRepository(db)
	tickets := NewTicketRepository(db)
	stats := NewStatsRepository(db)

	// Empty database: no rows, averages are NULL.
	empty, err := stats.Snapshot(ctx)
	if err != nil {
		t.Fatalf("empty snapshot: %v", err)
	}
	if empty.AvgFirstReplySeconds != nil || empty.AvgResolutionSeconds != nil || len(empty.TicketsByStatus) != 0 {
		t.Fatalf("expected empty snapshot, got %+v", empty)
	}

	asha := mustCreateUser(t, users, "asha", model.RoleCustomer)
	mustCreateUser(t, users, "bob", model.RoleCustomer)
	staff := mustCreateUser(t, users, "sam", model.RoleStaff)
	mustCreateUser(t, users, "root", model.RoleAdmin)

	base := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	add := func(status model.TicketStatus, prio model.TicketPriority, cat model.TicketCategory,
		triage model.TriageStatus, assignee *uint, firstReply, resolved time.Duration) *model.Ticket {
		tk := &model.Ticket{
			Subject: "s", Body: "b", CustomerID: asha.ID, Status: status, Priority: prio, Category: cat,
			TriageStatus: triage, AssigneeID: assignee, CreatedAt: base,
		}
		if firstReply > 0 {
			ts := base.Add(firstReply)
			tk.FirstReplyAt = &ts
		}
		if resolved > 0 {
			ts := base.Add(resolved)
			tk.ResolvedAt = &ts
		}
		if err := tickets.Create(ctx, tk); err != nil {
			t.Fatalf("create ticket: %v", err)
		}
		return tk
	}
	t1 := add(model.TicketStatusOpen, model.PriorityHigh, model.CategoryAccount, model.TriageDone, nil, 0, 0)
	add(model.TicketStatusOpen, model.PriorityMedium, model.CategoryBilling, model.TriageFailed, &staff.ID, 0, 0)
	add(model.TicketStatusInProgress, model.PriorityMedium, model.CategoryBilling, model.TriagePending, nil, 60*time.Second, 0)
	add(model.TicketStatusResolved, model.PriorityLow, model.CategoryOther, model.TriageDone, &staff.ID, 180*time.Second, 3600*time.Second)
	add(model.TicketStatusClosed, model.PriorityLow, model.CategoryOther, model.TriageDone, nil, 0, 7200*time.Second)

	// Drafts: 1 pending, 2 approved, 1 rejected by staff, 1 superseded (rejected, no reviewer).
	draft := func(status model.DraftStatus, reviewer *uint) {
		d := &model.AIDraft{
			TicketID: t1.ID, SuggestedCategory: model.CategoryAccount, SuggestedPriority: model.PriorityHigh,
			Reply: "r", Summary: "s", Status: status, ReviewedBy: reviewer, Model: "m", Steps: model.StringSlice{},
		}
		if err := db.WithContext(ctx).Create(d).Error; err != nil {
			t.Fatalf("create draft: %v", err)
		}
	}
	draft(model.DraftApproved, &staff.ID)
	draft(model.DraftApproved, &staff.ID)
	draft(model.DraftRejected, &staff.ID)
	draft(model.DraftRejected, nil)
	draft(model.DraftPendingReview, nil)

	s, err := stats.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	eq := func(name string, got map[string]int64, want map[string]int64) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
			return
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: got %v, want %v", name, got, want)
				return
			}
		}
	}
	eq("status", s.TicketsByStatus, map[string]int64{"open": 2, "in_progress": 1, "resolved": 1, "closed": 1})
	eq("priority", s.TicketsByPriority, map[string]int64{"high": 1, "medium": 2, "low": 2})
	eq("category", s.TicketsByCategory, map[string]int64{"account": 1, "billing": 2, "other": 2})
	eq("triage", s.TriageByStatus, map[string]int64{"done": 3, "failed": 1, "pending": 1})
	eq("users", s.UsersByRole, map[string]int64{"customer": 2, "staff": 1, "admin": 1})
	eq("drafts", s.DraftsByState, map[string]int64{"approved": 2, "rejected": 1, "superseded": 1, "pending_review": 1})

	// Unassigned open/in_progress: t1 and the in_progress one (closed/resolved don't count).
	if s.UnassignedActive != 2 {
		t.Errorf("unassigned active: got %d, want 2", s.UnassignedActive)
	}
	// First replies: 60s and 180s -> avg 120s over 2 tickets.
	if s.TicketsWithFirstReply != 2 || s.AvgFirstReplySeconds == nil || *s.AvgFirstReplySeconds != 120 {
		t.Errorf("first reply: got %d / %v, want 2 / 120", s.TicketsWithFirstReply, s.AvgFirstReplySeconds)
	}
	// Resolutions: 3600s and 7200s -> avg 5400s over 2 tickets.
	if s.TicketsResolved != 2 || s.AvgResolutionSeconds == nil || *s.AvgResolutionSeconds != 5400 {
		t.Errorf("resolution: got %d / %v, want 2 / 5400", s.TicketsResolved, s.AvgResolutionSeconds)
	}
}
