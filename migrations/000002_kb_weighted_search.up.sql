-- Rank knowledge-base matches in the title above matches in the body.
-- The expression must stay identical to kbDocument in internal/repository/kb_repository.go
-- or PostgreSQL will not use this index.
DROP INDEX IF EXISTS idx_kb_articles_fts;

CREATE INDEX idx_kb_articles_fts ON kb_articles USING GIN ((
    setweight(to_tsvector('english', coalesce(title, '')), 'A') ||
    setweight(to_tsvector('english', coalesce(body, '')), 'B')
));
