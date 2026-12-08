// Package testutil provides in-memory fakes of the repositories for service and handler tests.
// It is imported only from _test.go files.
package testutil

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"helpdesk/internal/model"
	"helpdesk/internal/repository"
)

// MemUserStore is an in-memory user repository.
type MemUserStore struct {
	mu     sync.Mutex
	users  map[uint]*model.User
	byMail map[string]uint
	nextID uint
}

func NewMemUserStore() *MemUserStore {
	return &MemUserStore{users: map[uint]*model.User{}, byMail: map[string]uint{}, nextID: 1}
}

// Add inserts a user directly (no hashing) and returns the stored copy.
func (s *MemUserStore) Add(name, email string, role model.UserRole) *model.User {
	u := &model.User{Name: name, Email: email, PasswordHash: "x", Role: role}
	_ = s.Create(context.Background(), u)
	return u
}

func (s *MemUserStore) Create(_ context.Context, user *model.User) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byMail[user.Email]; ok {
		return repository.ErrConflict
	}
	u := *user
	u.ID = s.nextID
	u.CreatedAt = time.Now().UTC()
	s.nextID++
	s.users[u.ID] = &u
	s.byMail[u.Email] = u.ID
	*user = u
	return nil
}

func (s *MemUserStore) FindByEmail(_ context.Context, email string) (*model.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byMail[email]
	if !ok {
		return nil, repository.ErrNotFound
	}
	u := *s.users[id]
	return &u, nil
}

func (s *MemUserStore) FindByID(_ context.Context, id uint) (*model.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	c := *u
	return &c, nil
}

func (s *MemUserStore) List(_ context.Context) ([]model.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *MemUserStore) UpdateRole(_ context.Context, id uint, role model.UserRole) (*model.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	u.Role = role
	c := *u
	return &c, nil
}

// MemTicketStore is an in-memory ticket repository. If Users is set, FindByID/List
// populate the Customer and Assignee associations like the real repository's Preload.
type MemTicketStore struct {
	mu      sync.Mutex
	tickets map[uint]*model.Ticket
	nextID  uint
	Users   *MemUserStore
}

func NewMemTicketStore(users *MemUserStore) *MemTicketStore {
	return &MemTicketStore{tickets: map[uint]*model.Ticket{}, nextID: 1, Users: users}
}

func (s *MemTicketStore) Create(_ context.Context, t *model.Ticket) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *t
	c.ID = s.nextID
	now := time.Now().UTC()
	c.CreatedAt, c.UpdatedAt = now, now
	s.nextID++
	s.tickets[c.ID] = &c
	*t = c
	return nil
}

func (s *MemTicketStore) FindByID(ctx context.Context, id uint) (*model.Ticket, error) {
	s.mu.Lock()
	t, ok := s.tickets[id]
	var c model.Ticket
	if ok {
		c = *t
	}
	s.mu.Unlock()
	if !ok {
		return nil, repository.ErrNotFound
	}
	s.preload(ctx, &c)
	return &c, nil
}

func (s *MemTicketStore) List(ctx context.Context, f repository.TicketFilter) ([]model.Ticket, int64, error) {
	s.mu.Lock()
	var matched []model.Ticket
	for _, t := range s.tickets {
		if f.CustomerID != nil && t.CustomerID != *f.CustomerID {
			continue
		}
		if f.AssigneeID != nil && (t.AssigneeID == nil || *t.AssigneeID != *f.AssigneeID) {
			continue
		}
		if f.Status != "" && t.Status != f.Status {
			continue
		}
		if f.Priority != "" && t.Priority != f.Priority {
			continue
		}
		if f.Category != "" && t.Category != f.Category {
			continue
		}
		matched = append(matched, *t)
	}
	s.mu.Unlock()

	// Newest first, matching the real repository (IDs increase with creation time).
	sort.Slice(matched, func(i, j int) bool { return matched[i].ID > matched[j].ID })
	total := int64(len(matched))

	start := min(f.Offset, len(matched))
	end := len(matched)
	if f.Limit > 0 {
		end = min(start+f.Limit, len(matched))
	}
	page := matched[start:end]
	for i := range page {
		s.preload(ctx, &page[i])
	}
	return page, total, nil
}

func (s *MemTicketStore) Update(_ context.Context, id uint, fields map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[id]
	if !ok {
		return repository.ErrNotFound
	}
	for k, v := range fields {
		switch k {
		case "status":
			t.Status = v.(model.TicketStatus)
		case "priority":
			t.Priority = v.(model.TicketPriority)
		case "category":
			t.Category = v.(model.TicketCategory)
		case "assignee_id":
			t.AssigneeID = v.(*uint)
		case "triage_status":
			t.TriageStatus = v.(model.TriageStatus)
		case "updated_at":
			t.UpdatedAt = v.(time.Time)
		case "resolved_at":
			t.ResolvedAt = timePtr(v)
		case "first_reply_at":
			t.FirstReplyAt = timePtr(v)
		default:
			panic("MemTicketStore.Update: unsupported field " + k)
		}
	}
	return nil
}

func (s *MemTicketStore) MarkTriagePending(_ context.Context, id uint) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[id]
	if !ok || t.TriageStatus == model.TriageProcessing {
		return false, nil
	}
	t.TriageStatus = model.TriagePending
	return true, nil
}

func (s *MemTicketStore) ClaimForTriage(_ context.Context, id uint) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[id]
	if !ok || t.TriageStatus != model.TriagePending {
		return false, nil
	}
	t.TriageStatus = model.TriageProcessing
	return true, nil
}

func (s *MemTicketStore) SetTriageStatus(_ context.Context, id uint, status model.TriageStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[id]
	if !ok {
		return repository.ErrNotFound
	}
	t.TriageStatus = status
	return nil
}

func (s *MemTicketStore) ResetStuckTriage(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, t := range s.tickets {
		if t.TriageStatus == model.TriageProcessing {
			t.TriageStatus = model.TriagePending
			n++
		}
	}
	return n, nil
}

func (s *MemTicketStore) ListPendingTriage(_ context.Context, limit int) ([]uint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []uint
	for id, t := range s.tickets {
		if t.TriageStatus == model.TriagePending {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

// FindSimilarResolved is a simplified stand-in for full-text search: resolved tickets sharing
// any word of 4+ letters with text (case-insensitive), newest first.
func (s *MemTicketStore) FindSimilarResolved(_ context.Context, text string, excludeID uint, limit int) ([]model.Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var words []string
	for _, w := range strings.Fields(strings.ToLower(text)) {
		if len(w) >= 4 {
			words = append(words, w)
		}
	}
	out := []model.Ticket{}
	for _, t := range s.tickets {
		if t.ID == excludeID || t.ResolvedAt == nil {
			continue
		}
		doc := strings.ToLower(t.Subject + " " + t.Body)
		for _, w := range words {
			if strings.Contains(doc, w) {
				out = append(out, *t)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemTicketStore) preload(ctx context.Context, t *model.Ticket) {
	if s.Users == nil {
		return
	}
	if u, err := s.Users.FindByID(ctx, t.CustomerID); err == nil {
		t.Customer = *u
	}
	t.Assignee = nil
	if t.AssigneeID != nil {
		if u, err := s.Users.FindByID(ctx, *t.AssigneeID); err == nil {
			t.Assignee = u
		}
	}
}

func timePtr(v any) *time.Time {
	switch tv := v.(type) {
	case nil:
		return nil
	case time.Time:
		return &tv
	case *time.Time:
		return tv
	default:
		panic("unsupported time value")
	}
}

// MemMessageStore is an in-memory message repository. It applies TicketEffects to Tickets
// with the same conditional semantics as the SQL implementation.
type MemMessageStore struct {
	mu       sync.Mutex
	messages []model.Message
	nextID   uint
	Tickets  *MemTicketStore
	Users    *MemUserStore
}

func NewMemMessageStore(tickets *MemTicketStore, users *MemUserStore) *MemMessageStore {
	return &MemMessageStore{nextID: 1, Tickets: tickets, Users: users}
}

func (s *MemMessageStore) Create(_ context.Context, msg *model.Message, effects repository.TicketEffects) error {
	s.Tickets.mu.Lock()
	t, ok := s.Tickets.tickets[msg.TicketID]
	if !ok {
		s.Tickets.mu.Unlock()
		return repository.ErrNotFound
	}
	created := msg.CreatedAt
	t.UpdatedAt = created
	if effects.MarkFirstReply && t.FirstReplyAt == nil {
		t.FirstReplyAt = &created
	}
	if effects.ReopenIfResolved && t.Status == model.TicketStatusResolved {
		t.Status = model.TicketStatusOpen
		t.ResolvedAt = nil
	}
	s.Tickets.mu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	c := *msg
	c.ID = s.nextID
	s.nextID++
	s.messages = append(s.messages, c)
	*msg = c
	return nil
}

func (s *MemMessageStore) ListByTicket(ctx context.Context, ticketID uint, includeInternal bool) ([]model.Message, error) {
	s.mu.Lock()
	out := []model.Message{}
	for _, m := range s.messages {
		if m.TicketID == ticketID && (includeInternal || !m.Internal) {
			out = append(out, m)
		}
	}
	s.mu.Unlock()
	for i := range out {
		s.loadAuthor(ctx, &out[i])
	}
	return out, nil
}

func (s *MemMessageStore) FindByID(ctx context.Context, id uint) (*model.Message, error) {
	s.mu.Lock()
	var found *model.Message
	for _, m := range s.messages {
		if m.ID == id {
			c := m
			found = &c
			break
		}
	}
	s.mu.Unlock()
	if found == nil {
		return nil, repository.ErrNotFound
	}
	s.loadAuthor(ctx, found)
	return found, nil
}

func (s *MemMessageStore) LatestStaffReply(ctx context.Context, ticketID uint) (*model.Message, error) {
	s.mu.Lock()
	candidates := append([]model.Message{}, s.messages...)
	s.mu.Unlock()
	for i := len(candidates) - 1; i >= 0; i-- {
		m := candidates[i]
		if m.TicketID != ticketID || m.Internal {
			continue
		}
		s.loadAuthor(ctx, &m)
		if m.Author.Role == model.RoleStaff || m.Author.Role == model.RoleAdmin {
			return &m, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (s *MemMessageStore) loadAuthor(ctx context.Context, m *model.Message) {
	if s.Users == nil {
		return
	}
	if u, err := s.Users.FindByID(ctx, m.AuthorID); err == nil {
		m.Author = *u
	}
}

// MemKBStore is an in-memory knowledge-base repository. Search is a simplified stand-in
// for PostgreSQL full-text search: every query word must appear (case-insensitive) in the
// title or body. Real FTS semantics are covered by the repository integration tests.
type MemKBStore struct {
	mu       sync.Mutex
	articles map[uint]*model.KBArticle
	nextID   uint
}

func NewMemKBStore() *MemKBStore {
	return &MemKBStore{articles: map[uint]*model.KBArticle{}, nextID: 1}
}

func (s *MemKBStore) Create(_ context.Context, a *model.KBArticle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *a
	c.ID = s.nextID
	s.nextID++
	s.articles[c.ID] = &c
	*a = c
	return nil
}

func (s *MemKBStore) FindByID(_ context.Context, id uint) (*model.KBArticle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.articles[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	c := *a
	return &c, nil
}

func (s *MemKBStore) Search(_ context.Context, q repository.KBSearch) ([]model.KBArticle, int64, error) {
	s.mu.Lock()
	words := strings.Fields(strings.ToLower(q.Query))
	var matched []model.KBArticle
	for _, a := range s.articles {
		text := strings.ToLower(a.Title + " " + a.Body)
		if matchWords(text, words, q.MatchAny) {
			matched = append(matched, *a)
		}
	}
	s.mu.Unlock()

	sort.Slice(matched, func(i, j int) bool { return matched[i].ID > matched[j].ID })
	total := int64(len(matched))
	start := min(q.Offset, len(matched))
	end := len(matched)
	if q.Limit > 0 {
		end = min(start+q.Limit, len(matched))
	}
	out := append([]model.KBArticle{}, matched[start:end]...)
	return out, total, nil
}

// matchWords reports whether text contains all words, or (any=true) at least one word of
// 4+ letters, a rough stand-in for the stop-word-free OR query used in PostgreSQL.
func matchWords(text string, words []string, any bool) bool {
	if !any {
		for _, w := range words {
			if !strings.Contains(text, w) {
				return false
			}
		}
		return true
	}
	for _, w := range words {
		if len(w) >= 4 && strings.Contains(text, w) {
			return true
		}
	}
	return false
}

func (s *MemKBStore) Update(_ context.Context, a *model.KBArticle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.articles[a.ID]
	if !ok {
		return repository.ErrNotFound
	}
	existing.Title, existing.Body, existing.UpdatedAt = a.Title, a.Body, a.UpdatedAt
	return nil
}

func (s *MemKBStore) Delete(_ context.Context, id uint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.articles[id]; !ok {
		return repository.ErrNotFound
	}
	delete(s.articles, id)
	return nil
}

// MemDraftStore is an in-memory AI draft repository.
type MemDraftStore struct {
	mu       sync.Mutex
	drafts   []model.AIDraft
	nextID   uint
	Tickets  *MemTicketStore
	Messages *MemMessageStore
}

func NewMemDraftStore(tickets *MemTicketStore, messages *MemMessageStore) *MemDraftStore {
	return &MemDraftStore{nextID: 1, Tickets: tickets, Messages: messages}
}

func (s *MemDraftStore) ListByTicket(ctx context.Context, ticketID uint) ([]model.AIDraft, error) {
	out := []model.AIDraft{}
	all := s.All()
	for i := len(all) - 1; i >= 0; i-- { // newest first
		if all[i].TicketID == ticketID {
			s.loadReviewer(ctx, &all[i])
			out = append(out, all[i])
		}
	}
	return out, nil
}

func (s *MemDraftStore) FindByID(ctx context.Context, id uint) (*model.AIDraft, error) {
	for _, d := range s.All() {
		if d.ID == id {
			s.loadReviewer(ctx, &d)
			return &d, nil
		}
	}
	return nil, repository.ErrNotFound
}

// Approve mirrors the SQL transaction: approve once, post the reviewer's public message
// (MarkFirstReply), apply the suggested category/priority.
func (s *MemDraftStore) Approve(ctx context.Context, a repository.DraftApproval) (uint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.reviewLocked(a.DraftID, a.ReviewerID, model.DraftApproved)
	if err != nil {
		return 0, err
	}
	msg := &model.Message{TicketID: d.TicketID, AuthorID: a.ReviewerID, Body: a.Reply, CreatedAt: a.At}
	if err := s.Messages.Create(ctx, msg, repository.TicketEffects{MarkFirstReply: true}); err != nil {
		return 0, err
	}
	err = s.Tickets.Update(ctx, d.TicketID, map[string]any{
		"category": d.SuggestedCategory, "priority": d.SuggestedPriority,
	})
	return msg.ID, err
}

func (s *MemDraftStore) Reject(_ context.Context, draftID, reviewerID uint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.reviewLocked(draftID, reviewerID, model.DraftRejected)
	return err
}

func (s *MemDraftStore) reviewLocked(draftID, reviewerID uint, status model.DraftStatus) (*model.AIDraft, error) {
	for i := range s.drafts {
		if s.drafts[i].ID != draftID {
			continue
		}
		if s.drafts[i].Status != model.DraftPendingReview {
			return nil, repository.ErrConflict
		}
		s.drafts[i].Status = status
		r := reviewerID
		s.drafts[i].ReviewedBy = &r
		c := s.drafts[i]
		return &c, nil
	}
	return nil, repository.ErrNotFound
}

func (s *MemDraftStore) loadReviewer(ctx context.Context, d *model.AIDraft) {
	if d.ReviewedBy == nil || s.Tickets == nil || s.Tickets.Users == nil {
		return
	}
	if u, err := s.Tickets.Users.FindByID(ctx, *d.ReviewedBy); err == nil {
		d.Reviewer = u
	}
}

// SaveTriageDraft mirrors the SQL transaction: supersede pending drafts, insert, mark ticket done.
func (s *MemDraftStore) SaveTriageDraft(ctx context.Context, d *model.AIDraft) error {
	if err := s.Tickets.SetTriageStatus(ctx, d.TicketID, model.TriageDone); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.drafts {
		if s.drafts[i].TicketID == d.TicketID && s.drafts[i].Status == model.DraftPendingReview {
			s.drafts[i].Status = model.DraftRejected
		}
	}
	c := *d
	c.ID = s.nextID
	c.Status = model.DraftPendingReview
	c.CreatedAt = time.Now().UTC()
	s.nextID++
	s.drafts = append(s.drafts, c)
	*d = c
	return nil
}

// All returns a copy of every stored draft, oldest first.
func (s *MemDraftStore) All() []model.AIDraft {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]model.AIDraft{}, s.drafts...)
}

// RecordingEnqueuer records ticket IDs passed to Enqueue. Set Reject to simulate a full queue.
type RecordingEnqueuer struct {
	mu     sync.Mutex
	IDs    []uint
	Reject bool
}

func (e *RecordingEnqueuer) Enqueue(ticketID uint) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Reject {
		return false
	}
	e.IDs = append(e.IDs, ticketID)
	return true
}
