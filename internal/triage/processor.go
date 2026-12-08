package triage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"helpdesk/internal/ai"
	"helpdesk/internal/model"
	"helpdesk/internal/repository"
)

const (
	similarTicketLimit = 3
	articleLimit       = 3
	// searchTextChars bounds the ticket text used to build full-text queries.
	searchTextChars = 1000
)

// TicketStore is the ticket persistence the triage pipeline needs.
type TicketStore interface {
	FindByID(ctx context.Context, id uint) (*model.Ticket, error)
	ClaimForTriage(ctx context.Context, id uint) (bool, error)
	SetTriageStatus(ctx context.Context, id uint, status model.TriageStatus) error
	FindSimilarResolved(ctx context.Context, text string, excludeID uint, limit int) ([]model.Ticket, error)
}

// MessageStore provides the staff reply that resolved a similar ticket.
type MessageStore interface {
	LatestStaffReply(ctx context.Context, ticketID uint) (*model.Message, error)
}

// KBSearcher finds knowledge-base articles.
type KBSearcher interface {
	Search(ctx context.Context, s repository.KBSearch) ([]model.KBArticle, int64, error)
}

// DraftStore saves AI drafts (and marks the ticket triaged) atomically.
type DraftStore interface {
	SaveTriageDraft(ctx context.Context, draft *model.AIDraft) error
}

// AI generates triage suggestions.
type AI interface {
	Triage(ctx context.Context, in ai.TriageInput) (*ai.TriageResult, error)
	Model() string
}

// Processor runs the triage pipeline for one ticket. Its Process method is the pool Handler.
type Processor struct {
	tickets  TicketStore
	messages MessageStore
	kb       KBSearcher
	drafts   DraftStore
	ai       AI
	logger   *slog.Logger
}

func NewProcessor(tickets TicketStore, messages MessageStore, kb KBSearcher, drafts DraftStore, aiClient AI, logger *slog.Logger) *Processor {
	return &Processor{tickets: tickets, messages: messages, kb: kb, drafts: drafts, ai: aiClient, logger: logger}
}

// Process triages one ticket:
//
//	claim (pending → processing) → load ticket → gather context → ask the AI → save draft (→ done).
//
// On failure the ticket becomes failed (staff can re-run triage); if the job was canceled
// because the server is shutting down, it goes back to pending so it is retried on restart.
// A ticket that is not pending (already claimed or done) is skipped.
func (p *Processor) Process(ctx context.Context, ticketID uint) error {
	claimed, err := p.tickets.ClaimForTriage(ctx, ticketID)
	if err != nil {
		return err
	}
	if !claimed {
		p.logger.Debug("triage skipped: ticket not pending", "ticket_id", ticketID)
		return nil
	}

	started := time.Now()
	draft, err := p.run(ctx, ticketID)
	if err != nil {
		p.release(ticketID, err)
		return fmt.Errorf("triage ticket %d: %w", ticketID, err)
	}

	p.logger.Info("ticket triaged",
		"ticket_id", ticketID, "draft_id", draft.ID, "model", draft.Model,
		"category", draft.SuggestedCategory, "priority", draft.SuggestedPriority,
		"duration_ms", time.Since(started).Milliseconds())
	return nil
}

// run does the work after the ticket has been claimed.
func (p *Processor) run(ctx context.Context, ticketID uint) (*model.AIDraft, error) {
	ticket, err := p.tickets.FindByID(ctx, ticketID)
	if err != nil {
		return nil, fmt.Errorf("load ticket: %w", err)
	}

	var steps []string
	searchText := truncateRunes(ticket.Subject+" "+ticket.Body, searchTextChars)

	similar, err := p.tickets.FindSimilarResolved(ctx, searchText, ticket.ID, similarTicketLimit)
	if err != nil {
		return nil, err
	}
	similarInput := make([]ai.SimilarTicket, 0, len(similar))
	ids := make([]string, 0, len(similar))
	for _, s := range similar {
		item := ai.SimilarTicket{Subject: s.Subject, Body: s.Body}
		reply, err := p.messages.LatestStaffReply(ctx, s.ID)
		switch {
		case err == nil:
			item.Resolution = reply.Body
		case !errors.Is(err, repository.ErrNotFound):
			return nil, err
		}
		similarInput = append(similarInput, item)
		ids = append(ids, fmt.Sprintf("#%d", s.ID))
	}
	steps = append(steps, fmt.Sprintf("found %d similar resolved ticket(s)%s", len(similar), list(ids)))

	articles, _, err := p.kb.Search(ctx, repository.KBSearch{Query: searchText, MatchAny: true, Limit: articleLimit})
	if err != nil {
		return nil, err
	}
	articleInput := make([]ai.Article, 0, len(articles))
	titles := make([]string, 0, len(articles))
	for _, a := range articles {
		articleInput = append(articleInput, ai.Article{Title: a.Title, Body: a.Body})
		titles = append(titles, fmt.Sprintf("#%d %q", a.ID, a.Title))
	}
	steps = append(steps, fmt.Sprintf("found %d knowledge-base article(s)%s", len(articles), list(titles)))

	callStarted := time.Now()
	result, err := p.ai.Triage(ctx, ai.TriageInput{
		CustomerName:   ticket.Customer.Name,
		Subject:        ticket.Subject,
		Body:           ticket.Body,
		SimilarTickets: similarInput,
		Articles:       articleInput,
	})
	if err != nil {
		return nil, err
	}
	steps = append(steps,
		fmt.Sprintf("generated suggestion with %s in %dms", p.ai.Model(), time.Since(callStarted).Milliseconds()),
		fmt.Sprintf("validated output: category=%s priority=%s", result.Category, result.Priority))

	draft := &model.AIDraft{
		TicketID:          ticket.ID,
		SuggestedCategory: result.Category,
		SuggestedPriority: result.Priority,
		Reply:             result.Reply,
		Summary:           result.Summary,
		Model:             p.ai.Model(),
		Steps:             steps,
	}
	if err := p.drafts.SaveTriageDraft(ctx, draft); err != nil {
		return nil, fmt.Errorf("save draft: %w", err)
	}
	return draft, nil
}

// release records the outcome of a failed run. It uses a fresh context because ctx may
// already be canceled (shutdown) and the status must still be written.
func (p *Processor) release(ticketID uint, cause error) {
	status := model.TriageFailed
	if errors.Is(cause, context.Canceled) {
		status = model.TriagePending
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.tickets.SetTriageStatus(ctx, ticketID, status); err != nil {
		p.logger.Error("failed to record triage outcome", "ticket_id", ticketID, "status", status, "error", err)
	}
}

func list(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return ": " + strings.Join(items, ", ")
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
