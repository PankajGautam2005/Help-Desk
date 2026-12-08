package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/service"
	"helpdesk/internal/testutil"

	"github.com/gin-gonic/gin"
)

type ticketAPI struct {
	t      *testing.T
	router *gin.Engine
	tokens map[string]string // role name -> access token
	ids    map[string]uint
	drafts *testutil.MemDraftStore // to seed AI drafts directly
}

// newTicketAPI wires every ticket-related handler (tickets, messages, KB, drafts) onto one
// router, like main.go does, backed by in-memory stores.
func newTicketAPI(t *testing.T) *ticketAPI {
	t.Helper()
	gin.SetMode(gin.TestMode)

	users := testutil.NewMemUserStore()
	tickets := testutil.NewMemTicketStore(users)
	messages := testutil.NewMemMessageStore(tickets, users)
	drafts := testutil.NewMemDraftStore(tickets, messages)
	jwtMgr := service.NewJWTManager("access-secret", "refresh-secret", 15*time.Minute, time.Hour)
	ticketSvc := service.NewTicketService(tickets, users, &testutil.RecordingEnqueuer{})

	r := gin.New()
	v1 := r.Group("/api/v1")
	auth := middleware.Auth(jwtMgr)
	NewTicketHandler(ticketSvc).RegisterRoutes(v1, auth)
	NewMessageHandler(service.NewMessageService(ticketSvc, messages)).RegisterRoutes(v1, auth)
	NewKBHandler(service.NewKBService(testutil.NewMemKBStore())).RegisterRoutes(v1, auth)
	NewDraftHandler(service.NewDraftService(ticketSvc, drafts, messages)).RegisterRoutes(v1, auth)

	api := &ticketAPI{t: t, router: r, tokens: map[string]string{}, ids: map[string]uint{}, drafts: drafts}
	for name, role := range map[string]model.UserRole{
		"asha":  model.RoleCustomer,
		"bob":   model.RoleCustomer,
		"staff": model.RoleStaff,
		"admin": model.RoleAdmin,
	} {
		u := users.Add(name, name+"@example.com", role)
		pair, err := jwtMgr.GenerateTokenPair(u)
		if err != nil {
			t.Fatalf("token: %v", err)
		}
		api.tokens[name] = pair.AccessToken
		api.ids[name] = u.ID
	}
	return api
}

func (a *ticketAPI) do(who, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	a.t.Helper()
	var reader *bytes.Buffer
	if body != "" {
		reader = bytes.NewBufferString(body)
	} else {
		reader = &bytes.Buffer{}
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if who != "" {
		req.Header.Set("Authorization", "Bearer "+a.tokens[who])
	}
	rec := httptest.NewRecorder()
	a.router.ServeHTTP(rec, req)

	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func (a *ticketAPI) createTicket(who string) uint {
	a.t.Helper()
	rec, out := a.do(who, http.MethodPost, "/api/v1/tickets", `{"subject":"Password reset problem","body":"I am not receiving the reset email."}`)
	if rec.Code != http.StatusCreated {
		a.t.Fatalf("create: expected 201, got %d %s", rec.Code, rec.Body.String())
	}
	return uint(out["ticket"].(map[string]any)["id"].(float64))
}

func TestTicketCreateAndView(t *testing.T) {
	api := newTicketAPI(t)

	rec, out := api.do("asha", http.MethodPost, "/api/v1/tickets", `{"subject":"Password reset problem","body":"No email."}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d %s", rec.Code, rec.Body.String())
	}
	ticket := out["ticket"].(map[string]any)
	if ticket["status"] != "open" || ticket["priority"] != "medium" || ticket["category"] != "other" {
		t.Fatalf("unexpected defaults: %v", ticket)
	}
	if ticket["customer"].(map[string]any)["name"] != "asha" {
		t.Fatalf("expected customer summary, got %v", ticket["customer"])
	}
	if _, present := ticket["triage_status"]; present {
		t.Fatal("customers must not see triage_status")
	}
	id := uint(ticket["id"].(float64))
	path := fmt.Sprintf("/api/v1/tickets/%d", id)

	// Staff sees triage status.
	rec, out = api.do("staff", http.MethodGet, path, "")
	if rec.Code != http.StatusOK || out["ticket"].(map[string]any)["triage_status"] != "pending" {
		t.Fatalf("staff view: %d %s", rec.Code, rec.Body.String())
	}

	// Another customer gets 404, not 403.
	if rec, _ := api.do("bob", http.MethodGet, path, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for other customer's ticket, got %d", rec.Code)
	}

	// Staff cannot create tickets; missing fields and bad IDs are 400; no token is 401.
	if rec, _ := api.do("staff", http.MethodPost, "/api/v1/tickets", `{"subject":"abc","body":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for staff create, got %d", rec.Code)
	}
	if rec, _ := api.do("asha", http.MethodPost, "/api/v1/tickets", `{"subject":"abc"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing body, got %d", rec.Code)
	}
	if rec, _ := api.do("asha", http.MethodPost, "/api/v1/tickets", `{"subject":"ab","body":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for short subject, got %d", rec.Code)
	}
	if rec, _ := api.do("asha", http.MethodGet, "/api/v1/tickets/abc", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad id, got %d", rec.Code)
	}
	if rec, _ := api.do("", http.MethodGet, path, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}
}

func TestTicketList(t *testing.T) {
	api := newTicketAPI(t)
	for range 3 {
		api.createTicket("asha")
	}
	api.createTicket("bob")

	rec, out := api.do("asha", http.MethodGet, "/api/v1/tickets?page_size=2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	if out["total"].(float64) != 3 || len(out["tickets"].([]any)) != 2 || out["page_size"].(float64) != 2 {
		t.Fatalf("customer list: unexpected %v", out)
	}

	_, out = api.do("staff", http.MethodGet, "/api/v1/tickets", "")
	if out["total"].(float64) != 4 {
		t.Fatalf("staff should see all 4 tickets, got %v", out["total"])
	}

	for _, q := range []string{"status=bogus", "page=0", "page_size=x", "assignee_id=-1"} {
		if rec, _ := api.do("staff", http.MethodGet, "/api/v1/tickets?"+q, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", q, rec.Code)
		}
	}
}

func TestTicketUpdate(t *testing.T) {
	api := newTicketAPI(t)
	id := api.createTicket("asha")
	path := fmt.Sprintf("/api/v1/tickets/%d", id)

	// Customers cannot PATCH (role middleware).
	if rec, _ := api.do("asha", http.MethodPatch, path, `{"priority":"high"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for customer update, got %d", rec.Code)
	}

	body := fmt.Sprintf(`{"status":"in_progress","priority":"high","category":"account","assignee_id":%d}`, api.ids["staff"])
	rec, out := api.do("staff", http.MethodPatch, path, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	ticket := out["ticket"].(map[string]any)
	if ticket["status"] != "in_progress" || ticket["priority"] != "high" || ticket["category"] != "account" {
		t.Fatalf("update not applied: %v", ticket)
	}
	if ticket["assignee"].(map[string]any)["name"] != "staff" {
		t.Fatalf("expected assignee summary, got %v", ticket["assignee"])
	}

	// Omitting assignee_id keeps it; explicit null clears it.
	_, out = api.do("staff", http.MethodPatch, path, `{"priority":"low"}`)
	if out["ticket"].(map[string]any)["assignee"] == nil {
		t.Fatal("assignee must be kept when assignee_id is omitted")
	}
	_, out = api.do("admin", http.MethodPatch, path, `{"assignee_id":null}`)
	if out["ticket"].(map[string]any)["assignee"] != nil {
		t.Fatalf("expected assignee cleared, got %v", out["ticket"].(map[string]any)["assignee"])
	}

	// Resolve stamps resolved_at.
	_, out = api.do("staff", http.MethodPatch, path, `{"status":"resolved"}`)
	if out["ticket"].(map[string]any)["resolved_at"] == nil {
		t.Fatal("expected resolved_at after resolving")
	}

	bad := []string{
		`{}`,
		`{"status":"archived"}`,
		fmt.Sprintf(`{"assignee_id":%d}`, api.ids["bob"]), // customer as assignee
		`{"assignee_id":0}`,
		`{"assignee_id":"x"}`,
	}
	for _, b := range bad {
		if rec, _ := api.do("staff", http.MethodPatch, path, b); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", b, rec.Code)
		}
	}
	if rec, _ := api.do("staff", http.MethodPatch, "/api/v1/tickets/9999", `{"priority":"low"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing ticket, got %d", rec.Code)
	}
}

func TestTicketClose(t *testing.T) {
	api := newTicketAPI(t)
	id := api.createTicket("asha")
	path := fmt.Sprintf("/api/v1/tickets/%d/close", id)

	if rec, _ := api.do("bob", http.MethodPost, path, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for other customer, got %d", rec.Code)
	}
	rec, out := api.do("asha", http.MethodPost, path, "")
	if rec.Code != http.StatusOK || out["ticket"].(map[string]any)["status"] != "closed" {
		t.Fatalf("close: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := api.do("asha", http.MethodPost, path, ""); rec.Code != http.StatusOK {
		t.Fatalf("closing twice should be 200, got %d", rec.Code)
	}
}

func TestTicketRetriageEndpoint(t *testing.T) {
	api := newTicketAPI(t)
	id := api.createTicket("asha")
	path := fmt.Sprintf("/api/v1/tickets/%d/triage", id)

	if rec, _ := api.do("asha", http.MethodPost, path, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("customer: expected 403, got %d", rec.Code)
	}
	rec, out := api.do("staff", http.MethodPost, path, "")
	if rec.Code != http.StatusAccepted || out["ticket"].(map[string]any)["triage_status"] != "pending" {
		t.Fatalf("staff: expected 202 pending, got %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := api.do("staff", http.MethodPost, "/api/v1/tickets/9999/triage", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing: expected 404, got %d", rec.Code)
	}
	api.do("asha", http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/close", id), "")
	if rec, _ := api.do("staff", http.MethodPost, path, ""); rec.Code != http.StatusConflict {
		t.Fatalf("closed: expected 409, got %d", rec.Code)
	}
}
