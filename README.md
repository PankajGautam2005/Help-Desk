# Helpdesk AI

An AI-assisted customer-support ticketing backend written in Go.

Customers raise support tickets, support staff manage and answer them, and a locally hosted
LLM (via [Ollama](https://ollama.com)) analyses each new ticket in the background to suggest a
category, a priority, a customer-facing reply draft and an internal summary. **AI never replies to
customers on its own**: every AI draft must be reviewed and approved by a staff member.

> **Status:** MVP under active development. This README documents only what is implemented;
> planned work is listed in the [Roadmap](#roadmap).

---

## Contents
- [Objectives](#objectives)
- [MVP scope](#mvp-scope)
- [Tech stack](#tech-stack)
- [Architecture](#architecture)
- [Project structure](#project-structure)
- [Data model](#data-model)
- [Main workflow](#main-workflow)
- [API reference](#api-reference)
- [Getting started](#getting-started)
- [Configuration](#configuration)
- [Database migrations](#database-migrations)
- [Running tests](#running-tests)
- [Roadmap](#roadmap)
- [Known MVP limitations](#known-mvp-limitations)

---

## Objectives
- Centralise customer support requests in one ticketing API.
- Automatically analyse incoming tickets and suggest category and priority.
- Generate customer-facing reply drafts and short internal summaries.
- Keep a human in the loop: staff approve, edit or reject every AI draft.
- Maintain a knowledge base that both people and the AI can draw on.

This is a **backend-only MVP**: no frontend, no distributed infrastructure.

## MVP scope

| Feature | Status |
|---|---|
| Registration, login, JWT access + refresh tokens | ✅ Implemented |
| Role-based access control (customer / staff / admin) | ✅ Implemented |
| Admin: list users, change user roles (not their own) | ✅ Implemented |
| Bootstrap admin account from environment variables | ✅ Implemented |
| SQL schema migrations (golang-migrate), applied automatically at startup | ✅ Implemented |
| Health / readiness probes, request IDs, structured logs, per-IP rate limiting | ✅ Implemented |
| Docker image and Docker Compose stack | ✅ Implemented |
| Tickets: create, list (filters + pagination), view, staff update, close | ✅ Implemented |
| Conversation messages and staff internal notes | ✅ Implemented |
| Knowledge base: admin create/update/delete, full-text search with ranking | ✅ Implemented |
| Ollama client (structured JSON output, validation) and background worker pool | ✅ Implemented |
| Background AI triage: context retrieval, draft generation, re-triage, startup recovery | ✅ Implemented |
| AI draft review: approve (optionally edited) / reject, transactional and once-only | ✅ Implemented |
| Admin analytics: ticket / AI / response-time statistics | ✅ Implemented |

### Roles

| Capability | Customer | Staff | Admin |
|---|:-:|:-:|:-:|
| Register / log in | ✅ | ✅ | ✅ |
| Create tickets, reply to and close own tickets | ✅ | | |
| View all tickets, reply, add internal notes, close any ticket | | ✅ | ✅ |
| Change status / priority / category / assignee | | ✅ | ✅ |
| Review AI drafts, re-run triage | | ✅ | ✅ |
| Read knowledge base | ✅ | ✅ | ✅ |
| Manage knowledge base, users and roles; view analytics | | | ✅ |

## Tech stack

| Concern | Choice |
|---|---|
| Language | Go 1.26 |
| HTTP | Gin |
| Database / ORM | PostgreSQL 16, GORM (pgx driver) |
| Migrations | golang-migrate (SQL files in `migrations/`) |
| Auth | JWT (HS256, separate access/refresh secrets), bcrypt |
| AI | Ollama native HTTP API (`/api/chat`) — no OpenAI APIs or keys |
| Background jobs | In-memory worker pool (goroutines + channels) |
| Search | PostgreSQL full-text search (GIN indexes) |
| Config | Environment variables + `.env` (godotenv) |
| Logging | `log/slog` (JSON) |
| Packaging | Docker, Docker Compose |
| Tests | `testing`, `net/http/httptest` |

## Architecture

A **modular monolith**: one Go binary, organised by responsibility. Each HTTP request flows
`Handler → Service → Repository → PostgreSQL`.

```mermaid
flowchart LR
    Client([API client]) -->|HTTP + Bearer JWT| MW

    subgraph API[helpdesk-api process]
        MW[Middleware<br/>RequestID · Logger · Recovery<br/>RateLimit · Auth · RBAC]
        H[Handlers<br/>bind / validate / map errors]
        S[Services<br/>business rules · ownership · transactions]
        R[Repositories<br/>GORM queries]
        Q[[In-memory queue<br/>chan ticketID]]
        W[Triage workers ×N]
        AI[AI module<br/>prompt · Ollama client · output validation]

        MW --> H --> S --> R
        S -. enqueue .-> Q --> W
        W --> R
        W --> AI
    end

    R --> PG[(PostgreSQL)]
    AI -->|POST /api/chat| OL[Ollama]
```

| Layer | Responsibility |
|---|---|
| `handler` | Parse and validate HTTP input, call a service, map service errors to status codes, return DTOs (never raw models). |
| `service` | Business rules, authorisation/ownership checks, transactions. Depends on small interfaces so it can be unit-tested with fakes. |
| `repository` | Database access only. Translates GORM/Postgres errors into `ErrNotFound` / `ErrConflict`. |
| `model` | GORM entities and enum types with `IsValid()` helpers. |
| `middleware` | Request ID, structured logging, panic recovery, rate limiting, request-body size limit, JWT auth, role checks. |
| `ai` | Ollama `/api/chat` client, triage prompt, structured-output validation. |
| `triage` | In-memory worker pool, the triage pipeline (ticket → context → AI → draft) and startup recovery. |

### AI integration (Ollama)

The `ai` package uses only Ollama's native HTTP API, with no OpenAI SDKs and no API keys:

- **Request:** `POST {OLLAMA_BASE_URL}/api/chat` with `stream: false`, temperature 0.2, and a **JSON schema
  in `format`**. Ollama's structured-output support makes the model answer with exactly
  `{category, priority, reply, summary}`.
- **Prompt:** the system prompt defines the categories, the priority rules and the tone of the reply. The user
  message contains the ticket plus any relevant knowledge-base articles and similar resolved tickets. All
  user-written text is fenced with tags and shortened (4,000 characters for the ticket, 1,000 per
  context item). The model is told to treat it as data, never as instructions, never to promise or imply
  an action (refund, credit, account change…), and to pick the category from the real topic. Fence tags
  (`<ticket>`, `<article>`, `<resolved_ticket>`) inside user text are removed so a ticket cannot close its
  own fence, and a reminder that the text is data is placed after it.
- **Validation:** the answer must be valid JSON, `category` ∈ {account, billing, technical, other},
  `priority` ∈ {low, medium, high} (case-insensitive), and `reply` (≤ 5,000 characters) and `summary`
  (≤ 1,000 characters) must not be empty. Anything else is rejected and never saved. A reply that is a
  verbatim copy of the ticket text (the classic "reply exactly: …" injection) is rejected as well; the
  ticket is then marked `failed` for manual handling.
- **Failures** are reported as distinct errors so triage can record why it failed:

  | Error | When |
  |---|---|
  | `ErrUnavailable` | Ollama not running, wrong URL, network error |
  | `ErrTimeout` | No answer within `OLLAMA_TIMEOUT` |
  | `ErrBadResponse` | Ollama returned an error status (e.g. model not pulled: 404 `model '…' not found`) |
  | `ErrInvalidOutput` | Answer is not valid JSON or fails validation |

### Background worker pool

`triage.Pool` runs `WORKER_COUNT` goroutines that read ticket IDs from a buffered channel of
`WORKER_QUEUE_SIZE`:
- `Enqueue` **never blocks**. If the queue is full it returns `false`, and the ticket stays `pending`.
- A panic or error in one job is logged, and the worker carries on with the next job.
- On shutdown the pool stops accepting jobs and lets jobs in progress finish. If the shutdown deadline (15 s) passes,
  they are cancelled. Jobs still waiting in the queue are dropped (see Known limitations).

### AI triage pipeline

Every new ticket is queued for triage right after it is saved. The `201` response never waits for the AI.
A worker then runs these steps:

1. **Claim:** `triage_status` changes from `pending` to `processing` in a single conditional `UPDATE`. If the
   ticket is no longer `pending` (another worker took it, or it was already done), the job is skipped, so a
   ticket queued twice is still triaged only once.
2. **Gather context** with PostgreSQL full-text search, matching **any** word of the ticket's subject and body
   and ranking by relevance:
   - up to 3 **similar resolved tickets** (`resolved_at` set), each with the last public staff reply as its
     "resolution";
   - up to 3 **knowledge-base articles**.
3. **Ask Ollama** (see *AI integration*) and validate the answer.
4. **Save the draft** in one transaction: any older draft still `pending_review` is marked `rejected`
   (superseded), the new draft is stored as `pending_review` along with the model name and a `steps`
   log, and `triage_status` becomes `done`.

The AI **never** changes the ticket's category or priority and never posts messages. Suggestions only
take effect when a staff member approves the draft.

`triage_status` values:

| Value | Meaning |
|---|---|
| `pending` | Waiting in the queue (or the queue was full). |
| `processing` | A worker is triaging it. |
| `done` | A draft was generated. |
| `failed` | Ollama was unavailable, timed out or gave an invalid answer. The error is logged, and staff can re-run triage. An existing draft is kept. |

Example `steps` saved on a draft:

```json
[
  "found 1 similar resolved ticket(s): #12",
  "found 1 knowledge-base article(s): #3 \"Password reset emails\"",
  "generated suggestion with llama3.1:8b in 4210ms",
  "validated output: category=account priority=high"
]
```

**Startup recovery:** when the API starts, tickets left in `processing` by a crash are reset to
`pending`, and `pending` tickets are re-queued, oldest first, up to `WORKER_QUEUE_SIZE`. If shutdown
cancels a triage run, the ticket returns to `pending` and is picked up on the next start.

## Project structure

```text
helpdesk/
├── cmd/api/main.go          # entry point: config, DB, wiring, router, graceful shutdown
├── internal/
│   ├── config/              # environment loading and validation
│   ├── model/               # GORM entities and enums
│   ├── repository/          # database access
│   ├── service/             # business logic (auth, tickets, KB, drafts, stats, JWT, …)
│   ├── handler/             # HTTP handlers and DTOs
│   ├── middleware/          # auth, RBAC, logging, request ID, rate limiting
│   ├── testutil/            # in-memory repository fakes used by tests
│   ├── ai/                  # Ollama client, triage prompt, output validation
│   └── triage/              # background worker pool
├── migrations/              # golang-migrate SQL files (embedded into the binary)
├── scripts/smoke.sh         # end-to-end smoke test against a running API
├── Dockerfile
├── docker-compose.yml       # postgres + ollama + api
├── .env.example
└── README.md
```

## Data model

```mermaid
erDiagram
    USERS ||--o{ TICKETS : "raises (customer_id)"
    USERS |o--o{ TICKETS : "is assigned (assignee_id)"
    USERS ||--o{ MESSAGES : authors
    TICKETS ||--o{ MESSAGES : contains
    TICKETS ||--o{ AI_DRAFTS : "has"
    USERS |o--o{ AI_DRAFTS : "reviews (reviewed_by)"

    USERS {
        bigint id PK
        varchar name
        varchar email UK
        varchar password_hash
        varchar role "customer | staff | admin"
        timestamptz created_at
    }
    TICKETS {
        bigint id PK
        varchar subject
        text body
        varchar status "open | in_progress | resolved | closed"
        varchar priority "low | medium | high"
        varchar category "account | billing | technical | other"
        bigint customer_id FK
        bigint assignee_id FK "nullable"
        varchar triage_status "pending | processing | done | failed"
        timestamptz created_at
        timestamptz updated_at
        timestamptz first_reply_at "nullable"
        timestamptz resolved_at "nullable"
    }
    MESSAGES {
        bigint id PK
        bigint ticket_id FK
        bigint author_id FK
        text body
        boolean internal
        timestamptz created_at
    }
    KB_ARTICLES {
        bigint id PK
        varchar title
        text body
        timestamptz updated_at
    }
    AI_DRAFTS {
        bigint id PK
        bigint ticket_id FK
        varchar suggested_category
        varchar suggested_priority
        text reply
        text summary
        varchar status "pending_review | approved | rejected"
        bigint reviewed_by FK "nullable"
        varchar model
        jsonb steps
        timestamptz created_at
    }
```

Integrity rules enforced by the database:
- Enum columns are protected by `CHECK` constraints.
- Deleting a ticket cascades to its messages and drafts; users with tickets or messages cannot be deleted.
- At most **one** `pending_review` draft per ticket (partial unique index).
- GIN full-text indexes on `tickets(subject, body)` and `kb_articles(title, body)`. The
  knowledge-base index weights title words above body words, so title matches rank first.

## Main workflow

*(The whole workflow is implemented and verified end to end.)*

1. Customer Asha submits *“Password reset problem — I am not receiving the reset email.”*
2. The API validates and stores the ticket, then returns **201 immediately**.
3. The ticket ID is pushed onto an in-memory queue.
4. A triage worker loads the ticket, similar **resolved** tickets and relevant **KB articles**
   (PostgreSQL full-text search), and calls Ollama `/api/chat`.
5. The model returns JSON `{category, priority, reply, summary}`, which is validated
   (allowed values, non-empty text) and saved as an AI draft with status `pending_review`.
6. A staff member reviews the draft and approves (optionally editing the reply) or rejects it.
7. Approval, in one transaction, marks the draft approved, posts a **public message authored by
   that staff member**, applies the suggested category/priority, and sets `first_reply_at` if unset.
8. Asha sees the reply and the conversation continues until the ticket is resolved.

## API reference

Base path: `/api/v1`. Request and response bodies are JSON. Authenticated endpoints need
`Authorization: Bearer <access_token>`. Errors have the shape `{"error": "message"}`.

### Health

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/healthz` | — | Liveness: process is up. |
| GET | `/readyz` | — | Readiness: database reachable (503 otherwise). |

### Authentication

| Method | Path | Auth | Description |
|---|---|---|---|
| POST | `/api/v1/auth/register` | — | Create a **customer** account. Returns user + tokens (201). |
| POST | `/api/v1/auth/login` | — | Returns user + tokens. |
| POST | `/api/v1/auth/refresh` | — | Exchange a refresh token for a new token pair. |
| GET | `/api/v1/auth/me` | any role | Current user profile. |

```bash
curl -s -X POST localhost:8080/api/v1/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"name":"Asha","email":"asha@example.com","password":"password123"}'
```

```json
{
  "user":   {"id": 2, "name": "Asha", "email": "asha@example.com", "role": "customer", "created_at": "…"},
  "tokens": {"access_token": "…", "refresh_token": "…", "token_type": "Bearer", "expires_in": 900}
}
```

Status codes: `400` invalid payload · `401` bad credentials / token · `409` email already registered ·
`429` rate limit exceeded (20 req/min per IP on auth routes, 120 req/min per IP overall).

### Admin

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/admin/users` | admin | List all users. |
| PATCH | `/api/v1/admin/users/:id/role` | admin | Body `{"role":"staff"}`. Admins cannot change their own role (400). |
| GET | `/api/v1/admin/stats` | admin | System-wide analytics (see below). Staff and customers get 403. |

**`GET /api/v1/admin/stats`** returns one `stats` object, computed live from the database:

| Field | Meaning |
|---|---|
| `tickets.total`, `by_status`, `by_priority`, `by_category` | Ticket counts. Every enum value is always present (0 when unused). |
| `tickets.unassigned_active` | Tickets that are `open` or `in_progress` and have no assignee. |
| `response_times.avg_first_reply_seconds` / `tickets_with_first_reply` | Average of `first_reply_at − created_at` over tickets that have a first public staff reply. |
| `response_times.avg_resolution_seconds` / `tickets_resolved` | Average of `resolved_at − created_at` over tickets that have a `resolved_at`. |
| `ai.triage` | Tickets by `triage_status` (`pending`, `processing`, `done`, `failed`). |
| `ai.drafts` | Draft counts: `total`, `pending_review`, `approved`, `rejected` (by staff), `superseded` (replaced by a re-triage). |
| `ai.drafts.approval_rate` | `approved / (approved + rejected)`, 0–1. Pending and superseded drafts are excluded because no staff member judged them. |
| `users` | User counts per role. |

Averages and `approval_rate` are `null` until there is data to compute them from. Statistics cover all
time; there is no date-range filter.

### Tickets

| Method | Path | Auth | Description |
|---|---|---|---|
| POST | `/api/v1/tickets` | customer | Create a ticket. Returns **201** immediately. |
| GET | `/api/v1/tickets` | any role | List tickets, newest first. Customers see only their own. |
| GET | `/api/v1/tickets/:id` | any role | View a ticket. Customers get **404** for tickets they don't own. |
| PATCH | `/api/v1/tickets/:id` | staff, admin | Change `status`, `priority`, `category`, `assignee_id`. |
| POST | `/api/v1/tickets/:id/close` | owner customer, staff, admin | Close a ticket (no-op if already closed). |
| POST | `/api/v1/tickets/:id/triage` | staff, admin | Re-run AI triage. Returns **202** with `triage_status: "pending"`. |

**Create**: `{"subject": "...", "body": "..."}`. The subject must be 3–255 characters and the body 1–10,000 characters (both are trimmed).
New tickets start as `status=open`, `priority=medium`, `category=other`, `triage_status=pending`.

```bash
curl -s -X POST localhost:8080/api/v1/tickets \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"subject":"Password reset problem","body":"I am not receiving the password reset email."}'
```

```json
{
  "ticket": {
    "id": 1, "subject": "Password reset problem", "body": "I am not receiving the password reset email.",
    "status": "open", "priority": "medium", "category": "other",
    "customer": {"id": 2, "name": "Asha"}, "assignee": null,
    "created_at": "…", "updated_at": "…", "first_reply_at": null, "resolved_at": null
  }
}
```

Staff and admins also see `"triage_status"` (AI processing state); customers never do.

**List query parameters** (all optional): `status`, `priority`, `category`, `assignee_id`,
`page` (default 1), `page_size` (default 20, max 100). Response:
`{"tickets": [...], "page": 1, "page_size": 20, "total": 42}`.

**Update** (staff/admin): send any subset of these fields:

```json
{"status": "in_progress", "priority": "high", "category": "account", "assignee_id": 3}
```

- `assignee_id` must be a staff or admin user. Send `"assignee_id": null` to unassign; leave the field out to keep the current assignee.
- Setting `status` to `resolved` stamps `resolved_at`. Moving back to `open`/`in_progress` clears it, and `closed` keeps it unchanged.

| Status | Meaning |
|---|---|
| `open` | New or reopened; waiting for staff. |
| `in_progress` | Staff are working on it. |
| `resolved` | Staff consider it solved (`resolved_at` set). |
| `closed` | Closed by the customer or staff. |

**Re-triage**: queues the ticket for a new AI analysis (see *AI triage pipeline*). When the new draft
is saved, any older draft still awaiting review is rejected as superseded. If the new run fails, the old
draft is kept. Responses: `409` if triage is already running or the ticket is closed, and `503` if the
triage queue is full (the ticket stays `pending`).

Status codes: `400` invalid input · `401` missing/invalid token · `403` role not allowed · `404` ticket not found or not yours · `409` conflict · `503` triage queue full.

### Messages (ticket conversation)

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tickets/:id/messages` | any role | Conversation, oldest first. Customers see only public messages on their own tickets; staff also see internal notes. |
| POST | `/api/v1/tickets/:id/messages` | owner customer, staff, admin | Post a reply, or an internal note (staff only). Returns 201. |

**Post**: `{"body": "...", "internal": false}`. The body must be 1–10,000 characters, and `internal` defaults to `false`.

```json
{
  "message": {
    "id": 3, "ticket_id": 1,
    "author": {"id": 4, "name": "Sam", "role": "staff"},
    "body": "Please check your spam folder.", "internal": false, "created_at": "…"
  }
}
```

Conversation rules:
- **Internal notes** (`"internal": true`) are staff-only. Customers can't create them (403) and never see them.
- **`first_reply_at`** is set by the first *public* message from staff or an admin. Internal notes and customer messages never set it, and it never changes afterwards.
- A **customer reply to a `resolved` ticket reopens it** (`status=open`, `resolved_at` cleared). Staff replies don't change the status.
- **Closed tickets** accept no public replies from anyone (`409 Conflict`). Staff can still add internal notes.
- Every message updates the ticket's `updated_at`. The message and its ticket changes are saved in a single transaction.

Status codes: `400` invalid input · `403` customer posting an internal note · `404` ticket not found or not yours · `409` ticket closed.

### Knowledge base

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/kb` | any role | Search or list articles (paginated). |
| GET | `/api/v1/kb/:id` | any role | Read one article. |
| POST | `/api/v1/kb` | admin | Create an article. Returns 201. |
| PUT | `/api/v1/kb/:id` | admin | Replace an article's title and body. |
| DELETE | `/api/v1/kb/:id` | admin | Delete an article. Returns 204. |

**Create / update**: `{"title": "...", "body": "..."}`. The title must be 3–255 characters and the body 1–50,000 characters.

**Search query parameters**: `q` (optional, max 200 characters), `page`, `page_size` (default 20, max 100).

```bash
curl -s "localhost:8080/api/v1/kb?q=password%20reset" -H "Authorization: Bearer $TOKEN"
```

```json
{
  "articles": [{"id": 2, "title": "Password reset emails", "body": "…", "updated_at": "…"}],
  "page": 1, "page_size": 20, "total": 1
}
```

How search works (PostgreSQL full-text search, English configuration):
- Every word must match, and word forms are recognised (stemming), so `emailing` finds "emails".
- It understands web-search syntax: `"spam folder"` for an exact phrase, `-spam` to exclude a word, and `refund OR billing` for either.
- Results are ranked by relevance, and **title matches rank above body matches**. Without `q`, articles are listed most recently updated first.
- A query made only of common words such as `the` or `and` returns no results.

Status codes: `400` invalid input · `403` not an admin (writes) · `404` article not found.

### AI drafts (staff review)

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tickets/:id/drafts` | staff, admin | A ticket's AI drafts, newest first. |
| GET | `/api/v1/drafts/:id` | staff, admin | One draft. |
| POST | `/api/v1/drafts/:id/approve` | staff, admin | Approve and send to the customer (optionally edited). |
| POST | `/api/v1/drafts/:id/reject` | staff, admin | Reject. Nothing is sent. |

Customers get **404** on all of these, even for their own tickets, so they cannot tell whether drafts exist.

```json
{
  "draft": {
    "id": 1, "ticket_id": 1,
    "suggested_category": "account", "suggested_priority": "high",
    "reply": "Hi Asha, please check your spam folder…",
    "summary": "Customer is not receiving password reset emails.",
    "status": "pending_review", "reviewed_by": null, "model": "llama3.1:8b",
    "steps": ["found 1 similar resolved ticket(s): #12", "…"], "created_at": "…"
  }
}
```

**Approve**: the body is optional. Send no body (or `{}`) to approve the AI reply unchanged, or edit it first:

```bash
curl -s -X POST localhost:8080/api/v1/drafts/1/approve \
  -H "Authorization: Bearer $STAFF_TOKEN" -H 'Content-Type: application/json' \
  -d '{"reply":"Hi Asha, I have resent the reset email; please also check your spam folder."}'
```

Approval runs in **one transaction**:
1. The draft goes from `pending_review` to `approved`, with `reviewed_by` set to the approving staff member.
2. A **public message authored by that staff member** is posted, containing the edited text if provided,
   otherwise the AI text. It follows the normal reply rules, so `first_reply_at` is set if it was empty.
3. The draft's **suggested category and priority are applied** to the ticket.

The response contains the updated `draft`, the new `message` and the updated `ticket`. The draft always
keeps the original AI reply, so an edited version can be compared against it.

Draft lifecycle:

| Status | Meaning | `reviewed_by` |
|---|---|---|
| `pending_review` | Waiting for staff. At most one per ticket. | `null` |
| `approved` | Sent to the customer. | approving staff member |
| `rejected` | Rejected by staff, or superseded by a newer triage run. | rejecting staff member, or `null` if superseded |

Rules:
- A draft can be reviewed **once**. A second approve or reject returns `409`, even when two staff members
  click at the same moment, because the database row lock means only one request can succeed.
- Drafts on **closed** tickets cannot be approved (`409`, since closed tickets accept no replies), but they can be rejected.
- Rejecting a draft changes nothing on the ticket. To get a new suggestion, re-run triage.

Status codes: `400` invalid edited reply (must be 1–10,000 characters) · `404` draft/ticket not found or caller is a customer · `409` already reviewed or ticket closed.

## Getting started

### Prerequisites
- Go **1.26+** (only needed to run outside Docker)
- Docker and Docker Compose v2
- ~5 GB free disk for the default Ollama model (`llama3.1:8b`)

### 1. Configure
```bash
cp .env.example .env
# edit .env: set strong JWT secrets (32+ random chars each), e.g.
#   openssl rand -hex 32
# and optionally ADMIN_EMAIL / ADMIN_PASSWORD for the first admin account.
```

### 2a. Run everything with Docker Compose
```bash
docker compose up -d --build
docker compose exec ollama ollama pull llama3.1:8b   # first time only
curl localhost:8080/readyz
```

### 2b. Or run the API on your machine
```bash
docker compose up -d postgres ollama
docker compose exec ollama ollama pull llama3.1:8b   # first time only
go run ./cmd/api
```

> **Port 5432 already in use?** Set `POSTGRES_PORT=55432` in `.env` and update the port in
> `DATABASE_URL` to match.

### PostgreSQL
Compose starts PostgreSQL 16 with the user/password/database from `POSTGRES_USER`,
`POSTGRES_PASSWORD` and `POSTGRES_DB` (default `helpdesk`/`helpdesk`/`helpdesk`), data in the
`postgres_data` volume. To use your own server instead, create a database and point `DATABASE_URL` at it.

### Ollama
Compose runs Ollama on port `11434` with models stored in the `ollama_data` volume. You can also
use a native install (`ollama serve`) and `ollama pull llama3.1:8b`. Any chat model works; set
`OLLAMA_MODEL` accordingly. Compose does not download a model for you:

```bash
docker exec helpdesk-ollama ollama pull llama3.2:3b   # ~2 GB; fine for CPU-only machines
```

Without a GPU use a small model and raise `OLLAMA_TIMEOUT` (tested with `llama3.2:3b`: about 75 s per ticket
on 4 CPU cores, `OLLAMA_TIMEOUT=180s`). Bigger models follow the prompt rules more reliably. After editing
`.env`, run `docker compose up -d api` (a plain restart keeps the old values).

### First admin
Self-registration always creates customers. To get an admin, set `ADMIN_EMAIL` and
`ADMIN_PASSWORD` before the first start; the account is created if no user with that email exists.
An existing non-admin account with that email is **not** promoted (a warning is logged). Admins
can then promote other users via `PATCH /api/v1/admin/users/:id/role`.

## Configuration

| Variable | Default | Description |
|---|---|---|
| `APP_ENV` | `development` | `production` enables Gin release mode and quieter SQL logs. |
| `SERVER_PORT` | `8080` | HTTP port. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. |
| `DATABASE_URL` | — (required) | PostgreSQL URL for the API. |
| `MIGRATE_ON_START` | `true` | Apply pending migrations at startup. |
| `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` | `helpdesk` | Used by Compose to create the database. |
| `POSTGRES_PORT` | `5432` | Host port Compose publishes Postgres on. |
| `JWT_ACCESS_SECRET` | — (required) | HMAC secret for access tokens. |
| `JWT_REFRESH_SECRET` | — (required) | HMAC secret for refresh tokens (must differ from access). |
| `JWT_ACCESS_TTL` | `15m` | Access token lifetime. |
| `JWT_REFRESH_TTL` | `168h` | Refresh token lifetime. |
| `OLLAMA_BASE_URL` | `http://localhost:11434` | Ollama server URL. |
| `OLLAMA_MODEL` | `llama3.1:8b` | Model used for triage. |
| `OLLAMA_TIMEOUT` | `60s` | Per-request timeout to Ollama. |
| `WORKER_COUNT` | `4` | Number of triage workers. |
| `WORKER_QUEUE_SIZE` | `100` | Capacity of the in-memory triage queue. |
| `ADMIN_NAME` | `Administrator` | Display name of the bootstrap admin. |
| `ADMIN_EMAIL` / `ADMIN_PASSWORD` | empty | Bootstrap admin credentials (set both or neither; password ≥ 8 chars). |

Never commit `.env`; it is git-ignored.

## Database migrations

The schema lives in `migrations/` as [golang-migrate](https://github.com/golang-migrate/migrate)
files (`NNNNNN_name.up.sql` / `.down.sql`) and is the single source of truth for the schema
(GORM never creates or alters tables).

The files are embedded into the binary, and with `MIGRATE_ON_START=true` (the default) the API
applies any pending migrations before serving traffic. golang-migrate holds a Postgres advisory
lock while migrating, so starting several instances at once is safe. Applied versions are
tracked in the `schema_migrations` table.

You can also run them manually with the golang-migrate Docker image (no local install needed):

```bash
# apply all pending migrations
docker run --rm --network host -v "$PWD/migrations:/migrations" migrate/migrate \
  -path=/migrations -database "postgres://helpdesk:helpdesk@localhost:5432/helpdesk?sslmode=disable" up

# roll back the last migration
docker run --rm --network host -v "$PWD/migrations:/migrations" migrate/migrate \
  -path=/migrations -database "postgres://helpdesk:helpdesk@localhost:5432/helpdesk?sslmode=disable" down 1
```

To add a migration, create the next pair of files, e.g. `000002_add_x.up.sql` and
`000002_add_x.down.sql`.

## Running tests

```bash
go test ./...          # unit + HTTP handler tests; no database or Ollama required
CGO_ENABLED=1 go test -race ./...    # race detector (needs a C compiler such as gcc)
# no C compiler? run the race detector in the official Go image instead:
docker run --rm -v "$PWD":/src -w /src golang:1.26 go test -race ./...
go vet ./...
```

**Smoke test** (a running API, e.g. `docker compose up -d`): `scripts/smoke.sh` signs up users, walks the
whole support workflow (tickets, messages, knowledge base, AI triage, draft approval, analytics) and checks
the access rules, printing PASS/FAIL per check. It uses unique emails, so run it on a development database:

```bash
ADMIN_EMAIL=admin@helpdesk.local ADMIN_PASSWORD=... scripts/smoke.sh http://localhost:8081
# AI_WAIT_SECONDS=180 (default) is how long it waits for triage; if Ollama is down the draft checks are skipped
```

Repository tests that need a real PostgreSQL are skipped unless `TEST_DATABASE_URL` is set.
They apply the migrations and **delete all data** in that database, so use a throwaway one:

```bash
docker run -d --rm --name helpdesk-test -e POSTGRES_USER=helpdesk -e POSTGRES_PASSWORD=helpdesk \
  -e POSTGRES_DB=helpdesk_test -p 55432:5432 postgres:16-alpine
TEST_DATABASE_URL="postgres://helpdesk:helpdesk@localhost:55432/helpdesk_test?sslmode=disable" go test ./...
docker stop helpdesk-test
```

## Roadmap

| Phase | Scope | Status |
|---|---|---|
| 0 | Foundation: SQL migrations, Dockerfile, Compose API service, admin bootstrap, README | ✅ Done |
| 1 | Tickets: create (201), list with filters/pagination, view, staff updates, customer close | ✅ Done |
| 2 | Messages & internal notes; `first_reply_at` on first public staff reply | ✅ Done |
| 3 | Knowledge base: admin CRUD, full-text search | ✅ Done |
| 4 | Ollama client (`/api/chat`, structured JSON) + in-memory worker pool | ✅ Done |
| 5 | AI triage pipeline: context retrieval, draft creation, re-triage, startup recovery | ✅ Done |
| 6 | Draft review: approve (with optional edit) / reject, transactional and idempotent | ✅ Done |
| 7 | Admin analytics (`GET /admin/stats`) | ✅ Done |
| 8 | Hardening (prompt, request limits, JWT), test gaps, smoke script, final documentation | ✅ Done |

## Security and hardening

- **Passwords:** bcrypt; login takes the same time for unknown emails (no account enumeration by timing).
- **Tokens:** HS256 only (other algorithms such as `none` or HS512 are rejected); access and refresh tokens use
  separate secrets and cannot be used in place of each other.
- **Authorisation:** enforced in the service layer as well as by route middleware. Another customer's ticket
  is a 404, not a 403, so ticket ids can't be probed. Customers never receive internal notes or AI drafts.
- **Request limits:** bodies over 1 MiB get 413; per-IP rate limits (120/min overall, 20/min on sign-up, login
  and refresh); read/write/idle timeouts on the HTTP server; ticket, reply and article length limits.
- **AI safety:** the model has no write access. It only produces a draft that a staff member must approve; its
  output is validated, and the prompt-injection defences described under *AI integration* apply.
- **Atomicity:** draft approval, re-triage and first-reply bookkeeping use conditional SQL updates in
  transactions, so concurrent requests cannot approve a draft twice or lose a state change.
- **Secrets:** nothing is hard-coded; JWT secrets and the admin password come from the environment (`.env` is
  git-ignored).

## Known MVP limitations
- **Background jobs are in memory.** Queued triage jobs are lost if the process stops. The tickets keep
  `triage_status=pending` (or `processing`) in the database and are re-queued on the next start, and
  staff can also re-run triage manually.
- **A full queue is not retried automatically.** If a ticket is created while the triage queue is full,
  it stays `pending` until the next restart or a manual re-triage (there is no periodic sweeper). Startup
  recovery also queues at most `WORKER_QUEUE_SIZE` tickets.
- **Triage failure reasons are only logged.** A `failed` ticket shows no error details in the API; the
  cause (Ollama down, timeout, invalid output) is in the server log.
- **Single instance only for triage.** Startup recovery assumes no other API instance is triaging the
  same tickets at the same time.
- **Similarity search is lexical.** "Similar tickets" and relevant articles are found with full-text
  search (shared words), not semantic embeddings.
- **Prompt injection can only be reduced, not eliminated.** The prompt, fence-tag removal and the
  copied-reply check stop the common attacks, but a small model can still be talked into a wrong category,
  priority or paraphrased reply. That is why every draft needs human approval and the AI can change nothing
  by itself. Prefer a larger model where hardware allows.
- **AI replies always need human approval.** Nothing generated by the model reaches a customer
  until a staff member approves it.
- **Single-instance design.** Not built as a distributed or horizontally scaled platform; the
  rate limiter and queue live in one process's memory.
- **Stateless tokens.** Refresh tokens cannot be revoked (no logout/blacklist), and a role change
  takes effect when the user's current access token expires (default 15 min).
- **Conversations are not paginated.** `GET /tickets/:id/messages` returns the whole thread,
  which is fine for normal ticket lengths.
- **Proxy headers are not trusted.** The rate limiter keys on the TCP peer address; behind a
  reverse proxy all clients would share one bucket.
