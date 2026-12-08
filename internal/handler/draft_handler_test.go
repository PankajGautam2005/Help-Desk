package handler

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"helpdesk/internal/model"
)

func (a *ticketAPI) seedDraft(ticketID uint, reply string) uint {
	a.t.Helper()
	d := &model.AIDraft{
		TicketID: ticketID, SuggestedCategory: model.CategoryAccount, SuggestedPriority: model.PriorityHigh,
		Reply: reply, Summary: "Reset email missing", Model: "llama3.1:8b",
		Steps: model.StringSlice{"found 0 similar resolved ticket(s)"},
	}
	if err := a.drafts.SaveTriageDraft(context.Background(), d); err != nil {
		a.t.Fatalf("seed draft: %v", err)
	}
	return d.ID
}

func TestDraftReviewEndpoints(t *testing.T) {
	api := newTicketAPI(t)
	ticketID := api.createTicket("asha")
	draftID := api.seedDraft(ticketID, "Hi Asha, please check your spam folder.")
	list := fmt.Sprintf("/api/v1/tickets/%d/drafts", ticketID)
	draft := fmt.Sprintf("/api/v1/drafts/%d", draftID)

	// Customers get 404 everywhere, even on their own ticket.
	for _, req := range [][2]string{
		{http.MethodGet, list}, {http.MethodGet, draft},
		{http.MethodPost, draft + "/approve"}, {http.MethodPost, draft + "/reject"},
	} {
		if rec, _ := api.do("asha", req[0], req[1], ""); rec.Code != http.StatusNotFound {
			t.Errorf("customer %s %s: expected 404, got %d", req[0], req[1], rec.Code)
		}
	}

	// Staff can list and read drafts.
	rec, out := api.do("staff", http.MethodGet, list, "")
	if rec.Code != http.StatusOK || len(out["drafts"].([]any)) != 1 {
		t.Fatalf("staff list: %d %s", rec.Code, rec.Body.String())
	}
	d := out["drafts"].([]any)[0].(map[string]any)
	if d["status"] != "pending_review" || d["model"] != "llama3.1:8b" || d["reviewed_by"] != nil || len(d["steps"].([]any)) != 1 {
		t.Fatalf("unexpected draft DTO: %v", d)
	}
	if rec, _ := api.do("staff", http.MethodGet, draft, ""); rec.Code != http.StatusOK {
		t.Fatalf("staff get: %d", rec.Code)
	}

	// Approve with an edited reply.
	rec, out = api.do("staff", http.MethodPost, draft+"/approve", `{"reply":"Hi Asha, I resent the email."}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	approved := out["draft"].(map[string]any)
	msg := out["message"].(map[string]any)
	tk := out["ticket"].(map[string]any)
	if approved["status"] != "approved" || approved["reviewed_by"].(map[string]any)["name"] != "staff" {
		t.Fatalf("unexpected approved draft: %v", approved)
	}
	if approved["reply"] != "Hi Asha, please check your spam folder." {
		t.Fatal("draft must keep the original AI reply")
	}
	if msg["body"] != "Hi Asha, I resent the email." || msg["internal"] != false || msg["author"].(map[string]any)["role"] != "staff" {
		t.Fatalf("unexpected message: %v", msg)
	}
	if tk["category"] != "account" || tk["priority"] != "high" || tk["first_reply_at"] == nil {
		t.Fatalf("unexpected ticket: %v", tk)
	}

	// The customer now sees the reply in the conversation.
	_, out = api.do("asha", http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d/messages", ticketID), "")
	if msgs := out["messages"].([]any); len(msgs) != 1 || msgs[0].(map[string]any)["body"] != "Hi Asha, I resent the email." {
		t.Fatalf("customer should see the approved reply: %v", out)
	}

	// Second approval / rejection: 409.
	if rec, _ := api.do("admin", http.MethodPost, draft+"/approve", ""); rec.Code != http.StatusConflict {
		t.Fatalf("second approve: expected 409, got %d", rec.Code)
	}
	if rec, _ := api.do("admin", http.MethodPost, draft+"/reject", ""); rec.Code != http.StatusConflict {
		t.Fatalf("reject after approve: expected 409, got %d", rec.Code)
	}
}

func TestDraftApproveWithoutBodyAndReject(t *testing.T) {
	api := newTicketAPI(t)
	ticketID := api.createTicket("asha")

	// No body: the AI reply is sent unchanged.
	first := api.seedDraft(ticketID, "AI reply text")
	rec, out := api.do("admin", http.MethodPost, fmt.Sprintf("/api/v1/drafts/%d/approve", first), "")
	if rec.Code != http.StatusOK || out["message"].(map[string]any)["body"] != "AI reply text" {
		t.Fatalf("approve without body: %d %s", rec.Code, rec.Body.String())
	}

	// Reject
	second := api.seedDraft(ticketID, "Another reply")
	rec, out = api.do("staff", http.MethodPost, fmt.Sprintf("/api/v1/drafts/%d/reject", second), "")
	if rec.Code != http.StatusOK || out["draft"].(map[string]any)["status"] != "rejected" {
		t.Fatalf("reject: %d %s", rec.Code, rec.Body.String())
	}

	// Errors
	third := api.seedDraft(ticketID, "Third")
	cases := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPost, fmt.Sprintf("/api/v1/drafts/%d/approve", third), `{"reply":"  "}`, http.StatusBadRequest},
		{http.MethodPost, fmt.Sprintf("/api/v1/drafts/%d/approve", third), `{"reply":`, http.StatusBadRequest},
		{http.MethodPost, fmt.Sprintf("/api/v1/drafts/%d/approve", third), `{"reply":42}`, http.StatusBadRequest},
		{http.MethodPost, "/api/v1/drafts/9999/approve", "", http.StatusNotFound},
		{http.MethodGet, "/api/v1/drafts/abc", "", http.StatusBadRequest},
		{http.MethodGet, "/api/v1/tickets/9999/drafts", "", http.StatusNotFound},
	}
	for _, tc := range cases {
		if rec, _ := api.do("staff", tc.method, tc.path, tc.body); rec.Code != tc.want {
			t.Errorf("%s %s %s: expected %d, got %d", tc.method, tc.path, tc.body, tc.want, rec.Code)
		}
	}

	// Closed ticket: approval is a conflict (no public replies on closed tickets).
	api.do("asha", http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/close", ticketID), "")
	if rec, _ := api.do("staff", http.MethodPost, fmt.Sprintf("/api/v1/drafts/%d/approve", third), ""); rec.Code != http.StatusConflict {
		t.Fatalf("approve on closed ticket: expected 409, got %d", rec.Code)
	}
	if rec, _ := api.do("", http.MethodGet, fmt.Sprintf("/api/v1/drafts/%d", third), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: expected 401, got %d", rec.Code)
	}
}
