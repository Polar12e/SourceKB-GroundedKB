// Package store manages single-PostgreSQL persistence (documents, pages, chunks/pgvector, jobs, and traces).
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"grounded-kb.local/internal/platform/kbscope"
)

//go:embed schema.sql
var schemaSQL string

var ErrDocumentIDUnavailable = errors.New("document ID is unavailable")

// Document mirrors contracts/schemas/document.schema.json plus enterprise governance fields.
type Document struct {
	DocumentID      string     `json:"document_id"`
	KnowledgeBaseID string     `json:"knowledge_base_id,omitempty"`
	Source          string     `json:"source"`
	Title           string     `json:"title"`
	Company         string     `json:"company,omitempty"`
	Year            int        `json:"year,omitempty"`
	DocType         string     `json:"doc_type,omitempty"`
	Category        string     `json:"category,omitempty"`
	Visibility      string     `json:"visibility,omitempty"`
	LifecycleStatus string     `json:"lifecycle_status,omitempty"`
	EffectiveDate   string     `json:"effective_date,omitempty"`
	SourceURL       string     `json:"source_url,omitempty"`
	SHA256          string     `json:"sha256"`
	PageCount       int        `json:"page_count"`
	Status          string     `json:"status"`
	IndexStatus     string     `json:"index_status"`
	IndexAttempts   int        `json:"index_attempts,omitempty"`
	IndexError      string     `json:"index_error,omitempty"`
	IndexedAt       *time.Time `json:"indexed_at,omitempty"`
}

// SourceAnchor maps a canonical 1-based page line back to character offsets and normalized PDF bbox.
type SourceAnchor struct {
	Line      int       `json:"line"`
	CharStart int       `json:"char_start"`
	CharEnd   int       `json:"char_end"`
	BBox      []float64 `json:"bbox,omitempty"`
}

// PageRecord represents one extracted document page.
type PageRecord struct {
	Page          int            `json:"page"`
	Text          string         `json:"text"`
	SourceAnchors []SourceAnchor `json:"source_anchors,omitempty"`
}

// ChunkRecord represents one line-aware indexed chunk.
type ChunkRecord struct {
	ChunkID   string      `json:"chunk_id"`
	Page      int         `json:"page"`
	Index     int         `json:"index"`
	LineStart int         `json:"line_start"`
	LineEnd   int         `json:"line_end"`
	CharStart int         `json:"char_start,omitempty"`
	CharEnd   int         `json:"char_end,omitempty"`
	Section   string      `json:"section"`
	Text      string      `json:"text"`
	IndexText string      `json:"index_text"`
	BBoxes    [][]float64 `json:"bboxes,omitempty"`
}

// AgentTrace captures internal /ask execution telemetry.
type AgentTrace struct {
	TraceID          string
	Question         string
	Outcome          string
	Status           string
	FallbackReason   string
	Steps            int
	Tools            []string
	PromptTokens     int
	CompletionTokens int
	RetrievalMS      int64
	LLMMS            int64
	TotalMS          int64
	CitationsCount   int
}

// Store wraps a PostgreSQL connection pool.
type Store struct {
	db *sql.DB
}

// Open connects to PostgreSQL, verifies connectivity, and applies idempotent DDL migrations.
func Open(ctx context.Context, dsn string) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("DATABASE_URL must not be empty")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("store is nil")
	}
	return s.db.PingContext(ctx)
}

func scanDocument(scanner interface{ Scan(dest ...any) error }, extra ...any) (Document, error) {
	var doc Document
	dest := []any{
		&doc.DocumentID,
		&doc.KnowledgeBaseID,
		&doc.Source,
		&doc.Title,
		&doc.Company,
		&doc.Year,
		&doc.DocType,
		&doc.Category,
		&doc.Visibility,
		&doc.LifecycleStatus,
		&doc.EffectiveDate,
		&doc.SourceURL,
		&doc.SHA256,
		&doc.PageCount,
		&doc.Status, &doc.IndexStatus, &doc.IndexAttempts, &doc.IndexError, &doc.IndexedAt,
	}
	err := scanner.Scan(append(dest, extra...)...)
	return doc, err
}

const documentSelectCols = `
	document_id, knowledge_base_id, source, title, company, year, doc_type,
	category, visibility, lifecycle_status, effective_date,
	source_url, sha256, page_count, status, index_status, index_attempts, index_error, indexed_at`

func (s *Store) FindDocumentBySHA256(ctx context.Context, sha256 string) (*Document, bool, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT`+documentSelectCols+` FROM documents WHERE sha256 = $1 AND knowledge_base_id = $2 AND status <> 'failed'
		 ORDER BY created_at DESC LIMIT 1`,
		sha256, kbscope.FromContext(ctx).KnowledgeBaseID,
	)
	doc, err := scanDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &doc, true, nil
}

func (s *Store) GetDocument(ctx context.Context, documentID string) (*Document, bool, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT`+documentSelectCols+` FROM documents WHERE document_id = $1 AND knowledge_base_id = $2`,
		documentID, kbscope.FromContext(ctx).KnowledgeBaseID,
	)
	doc, err := scanDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &doc, true, nil
}

func (s *Store) GetDocumentFile(ctx context.Context, documentID string) (*Document, string, bool, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT`+documentSelectCols+`, source_file FROM documents WHERE document_id = $1 AND knowledge_base_id = $2`,
		documentID, kbscope.FromContext(ctx).KnowledgeBaseID,
	)
	var sourceFile string
	doc, err := scanDocument(row, &sourceFile)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	return &doc, sourceFile, true, nil
}

func (s *Store) GetDocumentPage(ctx context.Context, documentID string, page int) (*PageRecord, bool, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT p.page, p.text, p.source_anchors FROM document_pages p
		 JOIN documents d USING (document_id)
		 WHERE p.document_id = $1 AND p.page = $2 AND d.knowledge_base_id = $3`,
		documentID, page, kbscope.FromContext(ctx).KnowledgeBaseID,
	)
	var rec PageRecord
	var rawAnchors []byte
	err := row.Scan(&rec.Page, &rec.Text, &rawAnchors)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(rawAnchors) > 0 {
		_ = json.Unmarshal(rawAnchors, &rec.SourceAnchors)
	}
	return &rec, true, nil
}

func (s *Store) ListDocuments(ctx context.Context) ([]Document, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT`+documentSelectCols+` FROM documents WHERE knowledge_base_id = $1 ORDER BY created_at DESC, document_id ASC`,
		kbscope.FromContext(ctx).KnowledgeBaseID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	docs := make([]Document, 0)
	for rows.Next() {
		doc, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return docs, rows.Err()
}

func (s *Store) CreateQueuedDocument(ctx context.Context, doc Document, sourceFile, jobID, requestID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(
		ctx,
		`INSERT INTO documents (
			document_id, source, title, company, year, doc_type,
			category, visibility, lifecycle_status, effective_date,
			source_file, source_url, sha256, page_count, status, knowledge_base_id, current_job_id
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT (document_id) DO UPDATE SET
			source = EXCLUDED.source,
			title = EXCLUDED.title,
			company = EXCLUDED.company,
			year = EXCLUDED.year,
			doc_type = EXCLUDED.doc_type,
			category = EXCLUDED.category,
			visibility = EXCLUDED.visibility,
			lifecycle_status = EXCLUDED.lifecycle_status,
			effective_date = EXCLUDED.effective_date,
			source_file = EXCLUDED.source_file,
			source_url = EXCLUDED.source_url,
			sha256 = EXCLUDED.sha256,
			page_count = EXCLUDED.page_count,
			status = EXCLUDED.status,
			current_job_id = EXCLUDED.current_job_id,
			index_status = 'pending', index_error = '', index_attempts = 0, indexed_at = NULL,
			error_message = '',
			updated_at = now()
		WHERE documents.knowledge_base_id = EXCLUDED.knowledge_base_id`,
		doc.DocumentID, doc.Source, doc.Title, doc.Company, doc.Year, doc.DocType,
		doc.Category, doc.Visibility, doc.LifecycleStatus, doc.EffectiveDate,
		sourceFile, doc.SourceURL, doc.SHA256, doc.PageCount, doc.Status, kbscope.FromContext(ctx).KnowledgeBaseID, jobID,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrDocumentIDUnavailable
	}

	// Retire earlier unfinished attempts when the same ID is replaced.
	if _, err := tx.ExecContext(ctx, `UPDATE ingest_jobs SET status='superseded',
		lease_until=NULL, updated_at=now() WHERE document_id=$1
		AND status IN ('queued','parsing','indexing')`, doc.DocumentID); err != nil {
		return err
	}
	_, err = tx.ExecContext(
		ctx,
		`INSERT INTO ingest_jobs (job_id, document_id, sha256, status, request_id) VALUES ($1, $2, $3, $4, $5)`,
		jobID, doc.DocumentID, doc.SHA256, doc.Status, requestID,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// IngestJob identifies both an upload and the worker attempt that owns it.
type IngestJob struct {
	JobID, FilePath, RequestID string
	Document                   Document
	Attempt                    int
}

// ClaimIngestJob is an internal worker operation. Scope comes from the persisted
// document, never from a client or a stored bearer token.
func (s *Store) ClaimIngestJob(ctx context.Context, lease time.Duration) (*IngestJob, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var j IngestJob
	err = tx.QueryRowContext(ctx, `
        SELECT j.job_id, j.request_id, j.attempt + 1, d.document_id, d.knowledge_base_id,
               d.source_file, d.sha256, d.category, d.doc_type
        FROM ingest_jobs j JOIN documents d ON d.current_job_id = j.job_id
            AND j.document_id = d.document_id AND j.sha256 = d.sha256
        WHERE j.status IN ('queued','parsing','indexing')
          AND d.status IN ('queued','parsing','indexing')
          AND (j.lease_until IS NULL OR j.lease_until <= now())
        ORDER BY j.created_at, j.job_id LIMIT 1 FOR UPDATE OF d,j SKIP LOCKED`).
		Scan(&j.JobID, &j.RequestID, &j.Attempt, &j.Document.DocumentID, &j.Document.KnowledgeBaseID,
			&j.FilePath, &j.Document.SHA256, &j.Document.Category, &j.Document.DocType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ingest_jobs SET status='parsing',attempt=$2,
        lease_until=now()+$3 * interval '1 millisecond',updated_at=now() WHERE job_id=$1`,
		j.JobID, j.Attempt, lease.Milliseconds()); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE documents SET status='parsing',updated_at=now()
        WHERE document_id=$1`, j.Document.DocumentID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *Store) UpdateJobStatus(ctx context.Context, job IngestJob, status, errMsg string) error {
	jobID, documentID := job.JobID, job.Document.DocumentID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := lockJobDocument(ctx, tx, job); err != nil {
		return err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE documents SET status = $2, error_message = $3, updated_at = now() WHERE document_id = $1`,
		documentID, status, errMsg,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE ingest_jobs SET status = $2, lease_until = CASE WHEN $2 = 'failed' THEN NULL ELSE lease_until END, error_message = $3, updated_at = now() WHERE job_id = $1`,
		jobID, status, errMsg,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CompleteIngest(ctx context.Context, job IngestJob, pages []PageRecord, chunks []ChunkRecord) error {
	jobID, documentID := job.JobID, job.Document.DocumentID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := lockJobDocument(ctx, tx, job); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM document_chunks WHERE document_id = $1`, documentID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM document_pages WHERE document_id = $1`, documentID); err != nil {
		return err
	}

	for _, page := range pages {
		anchorsJSON, err := json.Marshal(page.SourceAnchors)
		if err != nil || len(page.SourceAnchors) == 0 {
			anchorsJSON = []byte("[]")
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO document_pages (document_id, page, text, source_anchors) VALUES ($1, $2, $3, $4::jsonb)`,
			documentID, page.Page, page.Text, string(anchorsJSON),
		); err != nil {
			return err
		}
	}

	for _, chunk := range chunks {
		chunkID := chunk.ChunkID
		if chunkID == "" {
			chunkID = fmt.Sprintf("%s:p%d:c%d", documentID, chunk.Page, chunk.Index)
		}
		bboxesJSON, err := json.Marshal(chunk.BBoxes)
		if err != nil || len(chunk.BBoxes) == 0 {
			bboxesJSON = []byte("[]")
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO document_chunks (
				chunk_id, document_id, page, chunk_index, line_start, line_end,
				char_start, char_end, section, text, index_text, bboxes
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb)`,
			chunkID, documentID, chunk.Page, chunk.Index, chunk.LineStart, chunk.LineEnd,
			chunk.CharStart, chunk.CharEnd, chunk.Section, chunk.Text, chunk.IndexText, string(bboxesJSON),
		); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE documents SET page_count = $2, status = 'ready', index_status = 'pending', error_message = '', updated_at = now() WHERE document_id = $1`,
		documentID, len(pages),
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE ingest_jobs SET status = 'ready', lease_until = NULL, error_message = '', updated_at = now() WHERE job_id = $1`,
		jobID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func lockJobDocument(ctx context.Context, tx *sql.Tx, job IngestJob) error {
	var document string
	return tx.QueryRowContext(ctx, `
		SELECT d.document_id FROM documents d
		JOIN ingest_jobs j ON j.document_id = d.document_id
		WHERE j.job_id = $1 AND d.document_id = $2 AND d.knowledge_base_id = $3
		  AND d.current_job_id = j.job_id AND j.sha256 = d.sha256 AND j.attempt = $4
		  AND j.status IN ('parsing', 'indexing') AND d.status = j.status
		FOR UPDATE OF d,j`, job.JobID, job.Document.DocumentID, kbscope.FromContext(ctx).KnowledgeBaseID, job.Attempt).Scan(&document)
}

func (s *Store) RecordAgentTrace(ctx context.Context, trace AgentTrace) error {
	if s == nil || s.db == nil {
		return nil
	}
	toolsJSON, err := json.Marshal(trace.Tools)
	if err != nil {
		toolsJSON = []byte("[]")
	}
	_, err = s.db.ExecContext(
		ctx,
		`INSERT INTO agent_traces (
			trace_id, question, outcome, status, fallback_reason,
			steps, tools, prompt_tokens, completion_tokens,
			retrieval_ms, llm_ms, total_ms, citations_count
		) VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (trace_id) DO NOTHING`,
		trace.TraceID, trace.Question, trace.Outcome, trace.Status, trace.FallbackReason,
		trace.Steps, string(toolsJSON), trace.PromptTokens, trace.CompletionTokens,
		trace.RetrievalMS, trace.LLMMS, trace.TotalMS, trace.CitationsCount,
	)
	return err
}
