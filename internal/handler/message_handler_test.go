package handler

import (
	"fmt"
	"net/http"
	"testing"
)

func TestMessageEndpoints(t *testing.T) {
	api := newTicketAPI(t) // registers ticket + message routes
	id := api.createTicket("asha")
	msgs := fmt.Sprintf("/api/v1/tickets/%d/messages", id)

	// Customer reply
	rec, out := api.do("asha", http.MethodPost, msgs, `{"body":"Any update?"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("customer reply: %d %s", rec.Code, rec.Body.String())
	}
	m := out["message"].(map[string]any)
	author := m["author"].(map[string]any)
	if m["internal"] != false || author["name"] != "asha" || author["role"] != "customer" {
		t.Fatalf("unexpected message: %v", m)
	}

	// Staff internal note and public reply
	if rec, _ := api.do("staff", http.MethodPost, msgs, `{"body":"Checking logs","internal":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("internal note: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := api.do("staff", http.MethodPost, msgs, `{"body":"Check spam folder"}`); rec.Code != http.StatusCreated {
		t.Fatalf("staff reply: %d", rec.Code)
	}

	// first_reply_at is now set on the ticket
	_, out = api.do("asha", http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d", id), "")
	if out["ticket"].(map[string]any)["first_reply_at"] == nil {
		t.Fatal("expected first_reply_at after staff reply")
	}

	// Customer sees 2 public messages, staff sees 3
	_, out = api.do("asha", http.MethodGet, msgs, "")
	if n := len(out["messages"].([]any)); n != 2 {
		t.Fatalf("customer should see 2 messages, got %d", n)
	}
	_, out = api.do("staff", http.MethodGet, msgs, "")
	if n := len(out["messages"].([]any)); n != 3 {
		t.Fatalf("staff should see 3 messages, got %d", n)
	}

	// Access and validation errors
	cases := []struct {
		who, method, path, body string
		want                    int
	}{
		{"bob", http.MethodGet, msgs, "", http.StatusNotFound},
		{"bob", http.MethodPost, msgs, `{"body":"hi"}`, http.StatusNotFound},
		{"asha", http.MethodPost, msgs, `{"body":"x","internal":true}`, http.StatusForbidden},
		{"asha", http.MethodPost, msgs, `{}`, http.StatusBadRequest},
		{"asha", http.MethodPost, msgs, `{"body":"   "}`, http.StatusBadRequest},
		{"asha", http.MethodGet, "/api/v1/tickets/abc/messages", "", http.StatusBadRequest},
		{"", http.MethodGet, msgs, "", http.StatusUnauthorized},
	}
	for _, tc := range cases {
		if rec, _ := api.do(tc.who, tc.method, tc.path, tc.body); rec.Code != tc.want {
			t.Errorf("%s %s %s as %q: expected %d, got %d", tc.method, tc.path, tc.body, tc.who, tc.want, rec.Code)
		}
	}

	// Closed ticket: public reply 409, internal note still allowed
	api.do("asha", http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/close", id), "")
	if rec, _ := api.do("asha", http.MethodPost, msgs, `{"body":"one more"}`); rec.Code != http.StatusConflict {
		t.Fatalf("reply on closed ticket: expected 409, got %d", rec.Code)
	}
	if rec, _ := api.do("staff", http.MethodPost, msgs, `{"body":"wrap-up","internal":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("internal note on closed ticket: expected 201, got %d", rec.Code)
	}
}

func TestCustomerReplyReopensResolvedTicket(t *testing.T) {
	api := newTicketAPI(t)
	id := api.createTicket("asha")
	ticketPath := fmt.Sprintf("/api/v1/tickets/%d", id)

	api.do("staff", http.MethodPatch, ticketPath, `{"status":"resolved"}`)
	api.do("asha", http.MethodPost, ticketPath+"/messages", `{"body":"Still broken"}`)

	_, out := api.do("asha", http.MethodGet, ticketPath, "")
	ticket := out["ticket"].(map[string]any)
	if ticket["status"] != "open" || ticket["resolved_at"] != nil {
		t.Fatalf("expected reopened ticket, got status=%v resolved_at=%v", ticket["status"], ticket["resolved_at"])
	}
}
