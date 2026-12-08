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

var (
	kbAdmin    = service.Actor{ID: 1, Role: model.RoleAdmin}
	kbStaff    = service.Actor{ID: 2, Role: model.RoleStaff}
	kbCustomer = service.Actor{ID: 3, Role: model.RoleCustomer}
)

func TestKBArticleLifecycle(t *testing.T) {
	ctx := context.Background()
	svc := service.NewKBService(testutil.NewMemKBStore())

	created, err := svc.CreateArticle(ctx, kbAdmin, "  Resetting your password ", " Check your spam folder. ")
	if err != nil {
		t.Fatalf("CreateArticle: %v", err)
	}
	if created.ID == 0 || created.Title != "Resetting your password" || created.Body != "Check your spam folder." || created.UpdatedAt.IsZero() {
		t.Fatalf("unexpected article: %+v", created)
	}

	got, err := svc.GetArticle(ctx, created.ID)
	if err != nil || got.Title != created.Title {
		t.Fatalf("GetArticle: %+v %v", got, err)
	}

	updated, err := svc.UpdateArticle(ctx, kbAdmin, created.ID, "Password reset emails", "Allow up to 10 minutes.")
	if err != nil || updated.Title != "Password reset emails" || updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Fatalf("UpdateArticle: %+v %v", updated, err)
	}
	got, _ = svc.GetArticle(ctx, created.ID)
	if got.Body != "Allow up to 10 minutes." {
		t.Fatalf("update not persisted: %+v", got)
	}

	if err := svc.DeleteArticle(ctx, kbAdmin, created.ID); err != nil {
		t.Fatalf("DeleteArticle: %v", err)
	}
	if _, err := svc.GetArticle(ctx, created.ID); !errors.Is(err, service.ErrArticleNotFound) {
		t.Fatalf("expected ErrArticleNotFound after delete, got %v", err)
	}
	if err := svc.DeleteArticle(ctx, kbAdmin, created.ID); !errors.Is(err, service.ErrArticleNotFound) {
		t.Fatalf("deleting twice: expected ErrArticleNotFound, got %v", err)
	}
	if _, err := svc.UpdateArticle(ctx, kbAdmin, 9999, "Valid title", "body"); !errors.Is(err, service.ErrArticleNotFound) {
		t.Fatalf("updating missing: expected ErrArticleNotFound, got %v", err)
	}
}

func TestKBWritesAreAdminOnly(t *testing.T) {
	ctx := context.Background()
	svc := service.NewKBService(testutil.NewMemKBStore())
	a, _ := svc.CreateArticle(ctx, kbAdmin, "Billing cycles", "Invoices are monthly.")

	for _, actor := range []service.Actor{kbStaff, kbCustomer} {
		if _, err := svc.CreateArticle(ctx, actor, "Some title", "body"); !errors.Is(err, service.ErrForbidden) {
			t.Errorf("%s create: expected ErrForbidden, got %v", actor.Role, err)
		}
		if _, err := svc.UpdateArticle(ctx, actor, a.ID, "Some title", "body"); !errors.Is(err, service.ErrForbidden) {
			t.Errorf("%s update: expected ErrForbidden, got %v", actor.Role, err)
		}
		if err := svc.DeleteArticle(ctx, actor, a.ID); !errors.Is(err, service.ErrForbidden) {
			t.Errorf("%s delete: expected ErrForbidden, got %v", actor.Role, err)
		}
	}
}

func TestKBValidation(t *testing.T) {
	ctx := context.Background()
	svc := service.NewKBService(testutil.NewMemKBStore())

	bad := map[string][2]string{
		"short title": {"ab", "body"},
		"long title":  {strings.Repeat("t", 256), "body"},
		"blank body":  {"Valid title", "  "},
		"long body":   {"Valid title", strings.Repeat("b", 50001)},
	}
	for name, in := range bad {
		if _, err := svc.CreateArticle(ctx, kbAdmin, in[0], in[1]); !errors.Is(err, service.ErrInvalidInput) {
			t.Errorf("%s: expected ErrInvalidInput, got %v", name, err)
		}
	}
	if _, err := svc.SearchArticles(ctx, strings.Repeat("q", 201), 0, 0); !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("long query: expected ErrInvalidInput, got %v", err)
	}
}

func TestKBSearchPagination(t *testing.T) {
	ctx := context.Background()
	svc := service.NewKBService(testutil.NewMemKBStore())
	for _, title := range []string{"Password reset", "Password policy", "Refund policy"} {
		if _, err := svc.CreateArticle(ctx, kbAdmin, title, "details"); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	all, err := svc.SearchArticles(ctx, "  ", 0, 0)
	if err != nil || all.Total != 3 || all.Page != 1 || all.PageSize != service.DefaultPageSize {
		t.Fatalf("empty query should list all with defaults: %+v %v", all, err)
	}

	pw, _ := svc.SearchArticles(ctx, "password", 2, 1)
	if pw.Total != 2 || len(pw.Articles) != 1 || pw.Page != 2 {
		t.Fatalf("unexpected page: total=%d len=%d page=%d", pw.Total, len(pw.Articles), pw.Page)
	}
}
