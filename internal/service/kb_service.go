package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"helpdesk/internal/model"
	"helpdesk/internal/repository"
)

var ErrArticleNotFound = errors.New("knowledge-base article not found")

const (
	minArticleTitleLength = 3
	maxArticleTitleLength = 255
	maxArticleBodyLength  = 50000
	maxSearchQueryLength  = 200
)

// KBStore defines the persistence operations required by KBService.
type KBStore interface {
	Create(ctx context.Context, a *model.KBArticle) error
	FindByID(ctx context.Context, id uint) (*model.KBArticle, error)
	Search(ctx context.Context, s repository.KBSearch) ([]model.KBArticle, int64, error)
	Update(ctx context.Context, a *model.KBArticle) error
	Delete(ctx context.Context, id uint) error
}

// KBService manages knowledge-base articles. Everyone can read; only admins can write.
type KBService struct {
	articles KBStore
	now      func() time.Time
}

func NewKBService(articles KBStore) *KBService {
	return &KBService{articles: articles, now: func() time.Time { return time.Now().UTC() }}
}

// ArticlePage is one page of knowledge-base results.
type ArticlePage struct {
	Articles []model.KBArticle
	Total    int64
	Page     int
	PageSize int
}

// SearchArticles runs a full-text search (or lists all articles when query is empty).
func (s *KBService) SearchArticles(ctx context.Context, query string, page, pageSize int) (*ArticlePage, error) {
	query = strings.TrimSpace(query)
	if utf8.RuneCountInString(query) > maxSearchQueryLength {
		return nil, fmt.Errorf("%w: search query must be at most %d characters", ErrInvalidInput, maxSearchQueryLength)
	}
	page, pageSize, offset := normalizePage(page, pageSize)

	articles, total, err := s.articles.Search(ctx, repository.KBSearch{Query: query, Limit: pageSize, Offset: offset})
	if err != nil {
		return nil, err
	}
	return &ArticlePage{Articles: articles, Total: total, Page: page, PageSize: pageSize}, nil
}

func (s *KBService) GetArticle(ctx context.Context, id uint) (*model.KBArticle, error) {
	a, err := s.articles.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrArticleNotFound
		}
		return nil, err
	}
	return a, nil
}

func (s *KBService) CreateArticle(ctx context.Context, actor Actor, title, body string) (*model.KBArticle, error) {
	if actor.Role != model.RoleAdmin {
		return nil, ErrForbidden
	}
	title, body, err := validateArticle(title, body)
	if err != nil {
		return nil, err
	}

	a := &model.KBArticle{Title: title, Body: body, UpdatedAt: s.now()}
	if err := s.articles.Create(ctx, a); err != nil {
		return nil, err
	}
	return a, nil
}

// UpdateArticle replaces an article's title and body.
func (s *KBService) UpdateArticle(ctx context.Context, actor Actor, id uint, title, body string) (*model.KBArticle, error) {
	if actor.Role != model.RoleAdmin {
		return nil, ErrForbidden
	}
	title, body, err := validateArticle(title, body)
	if err != nil {
		return nil, err
	}

	a := &model.KBArticle{ID: id, Title: title, Body: body, UpdatedAt: s.now()}
	if err := s.articles.Update(ctx, a); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrArticleNotFound
		}
		return nil, err
	}
	return a, nil
}

func (s *KBService) DeleteArticle(ctx context.Context, actor Actor, id uint) error {
	if actor.Role != model.RoleAdmin {
		return ErrForbidden
	}
	if err := s.articles.Delete(ctx, id); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return ErrArticleNotFound
		}
		return err
	}
	return nil
}

func validateArticle(title, body string) (string, string, error) {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if n := utf8.RuneCountInString(title); n < minArticleTitleLength || n > maxArticleTitleLength {
		return "", "", fmt.Errorf("%w: title must be %d-%d characters", ErrInvalidInput, minArticleTitleLength, maxArticleTitleLength)
	}
	if n := utf8.RuneCountInString(body); n == 0 || n > maxArticleBodyLength {
		return "", "", fmt.Errorf("%w: body must be 1-%d characters", ErrInvalidInput, maxArticleBodyLength)
	}
	return title, body, nil
}
