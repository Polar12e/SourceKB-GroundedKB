CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS documents (
    document_id      TEXT PRIMARY KEY,
    source           TEXT NOT NULL,
    title            TEXT NOT NULL,
    company          TEXT NOT NULL DEFAULT '',
    year             INTEGER NOT NULL DEFAULT 0,
    doc_type         TEXT NOT NULL DEFAULT '',
    category         TEXT NOT NULL DEFAULT '',
    visibility       TEXT NOT NULL DEFAULT '',
    lifecycle_status TEXT NOT NULL DEFAULT 'active',
    effective_date   TEXT NOT NULL DEFAULT '',
    source_file      TEXT NOT NULL DEFAULT '',
    source_url       TEXT NOT NULL DEFAULT '',
    sha256           TEXT NOT NULL,
    page_count       INTEGER NOT NULL DEFAULT 0,
    status           TEXT NOT NULL,
    error_message    TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE documents ADD COLUMN IF NOT EXISTS source_url TEXT NOT NULL DEFAULT '';
ALTER TABLE documents ADD COLUMN IF NOT EXISTS knowledge_base_id TEXT NOT NULL DEFAULT 'default'
    CHECK (knowledge_base_id ~ '^[a-z0-9][a-z0-9_-]{0,62}$');

CREATE INDEX IF NOT EXISTS idx_documents_sha256 ON documents (sha256);
CREATE INDEX IF NOT EXISTS idx_documents_scope_sha ON documents (knowledge_base_id, sha256);
CREATE INDEX IF NOT EXISTS idx_documents_filters ON documents (category, visibility, lifecycle_status);

CREATE TABLE IF NOT EXISTS document_pages (
    document_id    TEXT NOT NULL REFERENCES documents (document_id) ON DELETE CASCADE,
    page           INTEGER NOT NULL,
    text           TEXT NOT NULL,
    source_anchors JSONB NOT NULL DEFAULT '[]'::jsonb,
    PRIMARY KEY (document_id, page)
);

ALTER TABLE document_pages ADD COLUMN IF NOT EXISTS source_anchors JSONB NOT NULL DEFAULT '[]'::jsonb;

CREATE TABLE IF NOT EXISTS document_chunks (
    chunk_id    TEXT PRIMARY KEY,
    document_id TEXT NOT NULL REFERENCES documents (document_id) ON DELETE CASCADE,
    page        INTEGER NOT NULL,
    chunk_index INTEGER NOT NULL,
    line_start  INTEGER NOT NULL,
    line_end    INTEGER NOT NULL,
    char_start  INTEGER NOT NULL DEFAULT 0,
    char_end    INTEGER NOT NULL DEFAULT 0,
    section     TEXT NOT NULL DEFAULT '',
    text        TEXT NOT NULL,
    index_text  TEXT NOT NULL,
    bboxes      JSONB NOT NULL DEFAULT '[]'::jsonb,
    embedding   vector
);

ALTER TABLE document_chunks ADD COLUMN IF NOT EXISTS char_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE document_chunks ADD COLUMN IF NOT EXISTS char_end INTEGER NOT NULL DEFAULT 0;
ALTER TABLE document_chunks ADD COLUMN IF NOT EXISTS bboxes JSONB NOT NULL DEFAULT '[]'::jsonb;

CREATE INDEX IF NOT EXISTS idx_document_chunks_doc_page ON document_chunks (document_id, page);

CREATE TABLE IF NOT EXISTS ingest_jobs (
    job_id        TEXT PRIMARY KEY,
    document_id   TEXT NOT NULL REFERENCES documents (document_id) ON DELETE CASCADE,
    sha256        TEXT NOT NULL,
    status        TEXT NOT NULL,
    error_message TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS agent_traces (
    trace_id          TEXT PRIMARY KEY,
    question          TEXT NOT NULL,
    outcome           TEXT NOT NULL,
    status            TEXT NOT NULL,
    fallback_reason   TEXT NOT NULL DEFAULT '',
    steps             INTEGER NOT NULL DEFAULT 0,
    tools             JSONB NOT NULL DEFAULT '[]'::jsonb,
    prompt_tokens     INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    retrieval_ms      BIGINT NOT NULL DEFAULT 0,
    llm_ms            BIGINT NOT NULL DEFAULT 0,
    total_ms          BIGINT NOT NULL DEFAULT 0,
    citations_count   INTEGER NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
