package repository

import (
	"context"
	"errors"
	"fmt"

	"helpdesk/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// kbDocument is the weighted full-text document for an article (title = A, body = B).
// It must match the expression of idx_kb_articles_fts (migration 000002) exactly,
// otherwise PostgreSQL cannot use the GIN index.
const kbDocument = `(setweight(to_tsvector('english', coalesce(title, '')), 'A') || ` +
	`setweight(to_tsvector('english', coalesce(body, '')), 'B'))`

// KBSearch selects knowledge-base articles. An empty Query lists all articles.
type KBSearch struct {
	// Query uses web-search syntax: words are ANDed, "quoted phrases", -excluded, OR.
	Query string
	// MatchAny treats Query as free text and matches articles containing ANY of its words
	// (ranked by relevance). Used to find context for a whole ticket, where requiring every
	// word would almost never match.
	MatchAny bool
	Limit    int
	Offset   int
}

// anyWordsTSQuery turns free text into an OR tsquery: plainto_tsquery yields 'a' & 'b' & 'c',
// which becomes 'a' | 'b' | 'c'. Stop words are dropped; text with no searchable words gives
// an empty query that matches nothing.
const anyWordsTSQuery = `replace(plainto_tsquery('english', ?)::text, '&', '|')::tsquery`

const webSearchTSQuery = `websearch_to_tsquery('english', ?)`

// KBRepository handles knowledge-base articles.
type KBRepository struct {
	db *gorm.DB
}

func NewKBRepository(db *gorm.DB) *KBRepository {
	return &KBRepository{db: db}
}

func (r *KBRepository) Create(ctx context.Context, a *model.KBArticle) error {
	if err := r.db.WithContext(ctx).Create(a).Error; err != nil {
		return fmt.Errorf("create kb article: %w", err)
	}
	return nil
}

func (r *KBRepository) FindByID(ctx context.Context, id uint) (*model.KBArticle, error) {
	var a model.KBArticle
	if err := r.db.WithContext(ctx).First(&a, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("find kb article: %w", err)
	}
	return &a, nil
}

// Search returns one page of articles and the total number of matches.
// With a query, results are ordered by relevance; otherwise by most recently updated.
func (r *KBRepository) Search(ctx context.Context, s KBSearch) ([]model.KBArticle, int64, error) {
	tsquery := webSearchTSQuery
	if s.MatchAny {
		tsquery = anyWordsTSQuery
	}
	filtered := func() *gorm.DB {
		q := r.db.WithContext(ctx).Model(&model.KBArticle{})
		if s.Query != "" {
			q = q.Where(kbDocument+" @@ "+tsquery, s.Query)
		}
		return q
	}

	var total int64
	if err := filtered().Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count kb articles: %w", err)
	}
	articles := []model.KBArticle{}
	if total == 0 {
		return articles, 0, nil
	}

	q := filtered()
	if s.Query != "" {
		q = q.Order(clause.OrderBy{Expression: clause.Expr{
			SQL:                "ts_rank(" + kbDocument + ", " + tsquery + ") DESC",
			Vars:               []any{s.Query},
			WithoutParentheses: true,
		}})
	}
	err := q.Order("updated_at DESC, id DESC").Limit(s.Limit).Offset(s.Offset).Find(&articles).Error
	if err != nil {
		return nil, 0, fmt.Errorf("search kb articles: %w", err)
	}
	return articles, total, nil
}

// Update replaces an article's title and body and bumps updated_at.
func (r *KBRepository) Update(ctx context.Context, a *model.KBArticle) error {
	res := r.db.WithContext(ctx).Model(&model.KBArticle{}).Where("id = ?", a.ID).
		Updates(map[string]any{"title": a.Title, "body": a.Body, "updated_at": a.UpdatedAt})
	if res.Error != nil {
		return fmt.Errorf("update kb article: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *KBRepository) Delete(ctx context.Context, id uint) error {
	res := r.db.WithContext(ctx).Delete(&model.KBArticle{}, id)
	if res.Error != nil {
		return fmt.Errorf("delete kb article: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}
