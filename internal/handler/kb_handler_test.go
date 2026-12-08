package handler

import (
	"fmt"
	"net/http"
	"testing"
)

func TestKBEndpoints(t *testing.T) {
	api := newTicketAPI(t) // registers ticket, message and KB routes

	// Only admins can create.
	for _, who := range []string{"asha", "staff"} {
		if rec, _ := api.do(who, http.MethodPost, "/api/v1/kb", `{"title":"Reset password","body":"Check spam."}`); rec.Code != http.StatusForbidden {
			t.Fatalf("%s create: expected 403, got %d", who, rec.Code)
		}
	}
	rec, out := api.do("admin", http.MethodPost, "/api/v1/kb", `{"title":"Reset password","body":"Check your spam folder."}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create: %d %s", rec.Code, rec.Body.String())
	}
	article := out["article"].(map[string]any)
	id := uint(article["id"].(float64))
	path := fmt.Sprintf("/api/v1/kb/%d", id)
	api.do("admin", http.MethodPost, "/api/v1/kb", `{"title":"Refund policy","body":"Refunds within 30 days."}`)

	// Everyone can read and search.
	for _, who := range []string{"asha", "staff", "admin"} {
		if rec, _ := api.do(who, http.MethodGet, path, ""); rec.Code != http.StatusOK {
			t.Fatalf("%s get: expected 200, got %d", who, rec.Code)
		}
	}
	rec, out = api.do("asha", http.MethodGet, "/api/v1/kb?q=spam", "")
	if rec.Code != http.StatusOK || out["total"].(float64) != 1 {
		t.Fatalf("search: %d %s", rec.Code, rec.Body.String())
	}
	_, out = api.do("asha", http.MethodGet, "/api/v1/kb?page_size=1", "")
	if out["total"].(float64) != 2 || len(out["articles"].([]any)) != 1 {
		t.Fatalf("list: unexpected %v", out)
	}

	// Update (admin only) replaces title and body.
	if rec, _ := api.do("staff", http.MethodPut, path, `{"title":"New title","body":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("staff update: expected 403, got %d", rec.Code)
	}
	rec, out = api.do("admin", http.MethodPut, path, `{"title":"Password reset emails","body":"Allow 10 minutes."}`)
	if rec.Code != http.StatusOK || out["article"].(map[string]any)["title"] != "Password reset emails" {
		t.Fatalf("admin update: %d %s", rec.Code, rec.Body.String())
	}

	// Errors
	cases := []struct {
		who, method, path, body string
		want                    int
	}{
		{"admin", http.MethodPost, "/api/v1/kb", `{"title":"ab","body":"x"}`, http.StatusBadRequest},
		{"admin", http.MethodPost, "/api/v1/kb", `{"title":"Valid"}`, http.StatusBadRequest},
		{"admin", http.MethodPut, "/api/v1/kb/9999", `{"title":"Valid","body":"x"}`, http.StatusNotFound},
		{"asha", http.MethodGet, "/api/v1/kb/9999", "", http.StatusNotFound},
		{"asha", http.MethodGet, "/api/v1/kb/abc", "", http.StatusBadRequest},
		{"asha", http.MethodGet, "/api/v1/kb?page=0", "", http.StatusBadRequest},
		{"", http.MethodGet, "/api/v1/kb", "", http.StatusUnauthorized},
		{"asha", http.MethodDelete, path, "", http.StatusForbidden},
	}
	for _, tc := range cases {
		if rec, _ := api.do(tc.who, tc.method, tc.path, tc.body); rec.Code != tc.want {
			t.Errorf("%s %s as %q: expected %d, got %d", tc.method, tc.path, tc.who, tc.want, rec.Code)
		}
	}

	// Delete returns 204, then the article is gone.
	if rec, _ := api.do("admin", http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: expected 204, got %d", rec.Code)
	}
	if rec, _ := api.do("admin", http.MethodDelete, path, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete again: expected 404, got %d", rec.Code)
	}
}
