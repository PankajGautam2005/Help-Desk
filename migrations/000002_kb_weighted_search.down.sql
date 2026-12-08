DROP INDEX IF EXISTS idx_kb_articles_fts;

CREATE INDEX idx_kb_articles_fts ON kb_articles
    USING GIN (to_tsvector('english', coalesce(title, '') || ' ' || coalesce(body, '')));
