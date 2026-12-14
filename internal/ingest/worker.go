package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/store"
)

const jobTimeout = 2 * time.Minute

type parseResponse struct {
	DocumentID string              `json:"document_id"`
	PageCount  int                 `json:"page_count"`
	Pages      []store.PageRecord  `json:"pages"`
	Chunks     []store.ChunkRecord `json:"chunks"`
}

// StartWorker drains PostgreSQL on startup, on local uploads and after lost
// wakeups. A lease outlives the job deadline and is fenced by the attempt ID.
func (h *Handler) StartWorker(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		job, err := h.store.ClaimIngestJob(ctx, jobTimeout+10*time.Second)
		if err != nil && ctx.Err() == nil {
			slog.Error("claim ingest job failed", "error", err)
		}
		if job != nil {
			scope := kbscope.Access{KnowledgeBaseID: job.Document.KnowledgeBaseID, Write: true}
			jobCtx, cancel := context.WithTimeout(kbscope.WithAccess(ctx, scope), jobTimeout)
			h.processJob(jobCtx, *job)
			cancel()
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-h.wake:
		case <-tick.C:
		}
	}
}

func (h *Handler) processJob(ctx context.Context, job store.IngestJob) {
	docID := job.Document.DocumentID
	fail := func(err error) {
		// Cancellation leaves the attempt recoverable after its lease expires.
		if ctx.Err() != nil {
			return
		}
		slog.Warn("ingest failed", "job_id", job.JobID, "document_id", docID, "error", err)
		if saveErr := h.store.UpdateJobStatus(ctx, job, "failed", truncateText(err.Error(), 500)); saveErr != nil {
			slog.Error("record ingest failure", "job_id", job.JobID, "error", saveErr)
		}
	}
	parsed, err := h.callParser(ctx, job)
	if err != nil {
		fail(err)
		return
	}
	if parsed.DocumentID != docID || len(parsed.Pages) == 0 || len(parsed.Chunks) == 0 {
		fail(errors.New("parser returned a mismatched document or no indexable content"))
		return
	}
	if err := h.store.UpdateJobStatus(ctx, job, "indexing", ""); err != nil {
		slog.Error("update job to indexing failed", "job_id", job.JobID, "error", err)
		return
	}
	if err := h.store.CompleteIngest(ctx, job, parsed.Pages, parsed.Chunks); err != nil {
		fail(err)
		return
	}
	slog.Info("document stored, awaiting retrieval snapshot", "job_id", job.JobID, "document_id", docID)
}

func (h *Handler) callParser(ctx context.Context, job store.IngestJob) (*parseResponse, error) {
	path := resolveCleanPath(job.FilePath)
	if path == "" || filepath.Dir(path) != resolveCleanPath(h.uploadDir) {
		return nil, errors.New("staged upload is missing or outside the upload directory")
	}
	fileData, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read staged file: %w", err)
	}

	if fmt.Sprintf("%x", sha256.Sum256(fileData)) != job.Document.SHA256 {
		return nil, errors.New("staged upload checksum mismatch")
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", strings.TrimPrefix(filepath.Base(path), job.JobID+"_"))
	if err != nil {
		return nil, fmt.Errorf("create parser multipart file: %w", err)
	}
	if _, err := part.Write(fileData); err != nil {
		return nil, fmt.Errorf("write parser multipart file: %w", err)
	}
	for key, val := range map[string]string{
		"document_id": job.Document.DocumentID,
		"category":    job.Document.Category,
		"doc_type":    job.Document.DocType,
	} {
		if err := writer.WriteField(key, val); err != nil {
			return nil, fmt.Errorf("write parser field %s: %w", key, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("finalize parser payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.parserURL+"/parse", &body)
	if err != nil {
		return nil, fmt.Errorf("build parser request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-Request-ID", job.RequestID)

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call parser: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		msg := extractErrorMessage(raw)
		if msg == "" {
			msg = fmt.Sprintf("parser returned HTTP %d", resp.StatusCode)
		}
		return nil, errors.New(msg)
	}

	var parsed parseResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode parser JSON: %w", err)
	}
	return &parsed, nil
}

func extractErrorMessage(body []byte) string {
	var parsed errorBody
	if err := json.Unmarshal(body, &parsed); err == nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return strings.TrimSpace(parsed.Error.Message)
	}
	return strings.TrimSpace(string(body))
}

func truncateText(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	return strings.ToValidUTF8(value[:maxBytes], "")
}
