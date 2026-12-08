-- Initial Helpdesk AI schema. Must stay in sync with internal/model/models.go.

CREATE TABLE users (
    id            BIGSERIAL    PRIMARY KEY,
    name          VARCHAR(120) NOT NULL,
    email         VARCHAR(255) NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    role          VARCHAR(20)  NOT NULL DEFAULT 'customer',
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT now(),
    CONSTRAINT uq_users_email UNIQUE (email),
    CONSTRAINT chk_users_role CHECK (role IN ('customer', 'staff', 'admin'))
);
CREATE INDEX idx_users_role ON users (role);

CREATE TABLE tickets (
    id             BIGSERIAL    PRIMARY KEY,
    subject        VARCHAR(255) NOT NULL,
    body           TEXT         NOT NULL,
    status         VARCHAR(20)  NOT NULL DEFAULT 'open',
    priority       VARCHAR(20)  NOT NULL DEFAULT 'medium',
    category       VARCHAR(20)  NOT NULL DEFAULT 'other',
    customer_id    BIGINT       NOT NULL REFERENCES users (id) ON UPDATE CASCADE ON DELETE RESTRICT,
    assignee_id    BIGINT       NULL     REFERENCES users (id) ON UPDATE CASCADE ON DELETE SET NULL,
    triage_status  VARCHAR(20)  NOT NULL DEFAULT 'pending',
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT now(),
    first_reply_at TIMESTAMPTZ  NULL,
    resolved_at    TIMESTAMPTZ  NULL,
    CONSTRAINT chk_tickets_status        CHECK (status IN ('open', 'in_progress', 'resolved', 'closed')),
    CONSTRAINT chk_tickets_priority      CHECK (priority IN ('low', 'medium', 'high')),
    CONSTRAINT chk_tickets_category      CHECK (category IN ('account', 'billing', 'technical', 'other')),
    CONSTRAINT chk_tickets_triage_status CHECK (triage_status IN ('pending', 'processing', 'done', 'failed'))
);
CREATE INDEX idx_tickets_customer_id   ON tickets (customer_id);
CREATE INDEX idx_tickets_assignee_id   ON tickets (assignee_id);
CREATE INDEX idx_tickets_status        ON tickets (status);
CREATE INDEX idx_tickets_priority      ON tickets (priority);
CREATE INDEX idx_tickets_category      ON tickets (category);
CREATE INDEX idx_tickets_triage_status ON tickets (triage_status);
CREATE INDEX idx_tickets_created_at    ON tickets (created_at);
-- Full-text search over tickets (used to find similar resolved tickets during triage).
CREATE INDEX idx_tickets_fts ON tickets
    USING GIN (to_tsvector('english', coalesce(subject, '') || ' ' || coalesce(body, '')));

CREATE TABLE messages (
    id         BIGSERIAL   PRIMARY KEY,
    ticket_id  BIGINT      NOT NULL REFERENCES tickets (id) ON UPDATE CASCADE ON DELETE CASCADE,
    author_id  BIGINT      NOT NULL REFERENCES users (id)   ON UPDATE CASCADE ON DELETE RESTRICT,
    body       TEXT        NOT NULL,
    internal   BOOLEAN     NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_messages_ticket_created ON messages (ticket_id, created_at);
CREATE INDEX idx_messages_author_id      ON messages (author_id);

CREATE TABLE kb_articles (
    id         BIGSERIAL    PRIMARY KEY,
    title      VARCHAR(255) NOT NULL,
    body       TEXT         NOT NULL,
    updated_at TIMESTAMPTZ  NOT NULL DEFAULT now()
);
-- Full-text search over knowledge-base articles.
CREATE INDEX idx_kb_articles_fts ON kb_articles
    USING GIN (to_tsvector('english', coalesce(title, '') || ' ' || coalesce(body, '')));

CREATE TABLE ai_drafts (
    id                 BIGSERIAL    PRIMARY KEY,
    ticket_id          BIGINT       NOT NULL REFERENCES tickets (id) ON UPDATE CASCADE ON DELETE CASCADE,
    suggested_category VARCHAR(20)  NOT NULL,
    suggested_priority VARCHAR(20)  NOT NULL,
    reply              TEXT         NOT NULL,
    summary            TEXT         NOT NULL,
    status             VARCHAR(20)  NOT NULL DEFAULT 'pending_review',
    reviewed_by        BIGINT       NULL REFERENCES users (id) ON UPDATE CASCADE ON DELETE SET NULL,
    model              VARCHAR(100) NOT NULL,
    steps              JSONB        NOT NULL DEFAULT '[]',
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT now(),
    CONSTRAINT chk_ai_drafts_category CHECK (suggested_category IN ('account', 'billing', 'technical', 'other')),
    CONSTRAINT chk_ai_drafts_priority CHECK (suggested_priority IN ('low', 'medium', 'high')),
    CONSTRAINT chk_ai_drafts_status   CHECK (status IN ('pending_review', 'approved', 'rejected'))
);
CREATE INDEX idx_ai_drafts_ticket_id   ON ai_drafts (ticket_id);
CREATE INDEX idx_ai_drafts_status      ON ai_drafts (status);
CREATE INDEX idx_ai_drafts_reviewed_by ON ai_drafts (reviewed_by);
-- At most one draft awaiting review per ticket (re-triage rejects the previous pending draft).
CREATE UNIQUE INDEX uq_ai_drafts_one_pending_per_ticket ON ai_drafts (ticket_id) WHERE status = 'pending_review';
