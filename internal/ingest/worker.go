package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"time"

	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/store"
)

const jobTimeout = 2 * time.Minute

type ingestJob struct {
	JobID     string
	Access    kbscope.Access
	Document  store.Document
	FilePath  string
	Filename  string
	RequestID string
}

type parseResponse struct {
	DocumentID string              `json:"document_id"`
	PageCount  int                 `json:"page_count"`
	Pages      []store.PageRecord  `json:"pages"`
	Chunks     []store.ChunkRecord `json:"chunks"`
}

// StartWorker processes queued ingest jobs sequentially until ctx is cancelled.
func (h *Handler) StartWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-h.jobs:
			jobCtx, cancel := context.WithTimeout(kbscope.WithAccess(ctx, job.Access), jobTimeout)
			h.processJob(jobCtx, job)
			cancel()
		}
	}
}

func (h *Handler) processJob(ctx context.Context, job ingestJob) {
	docID := job.Document.DocumentID
	if err := h.store.UpdateJobStatus(ctx, job.JobID, docID, "parsing", ""); err != nil {
		slog.Error("update job to parsing failed", "job_id", job.JobID, "document_id", docID, "error", err)
		return
	}

	parsed, err := h.callParser(ctx, job)
	if err != nil {
		slog.Warn("parser rejected document", "job_id", job.JobID, "document_id", docID, "error", err)
		_ = h.store.UpdateJobStatus(ctx, job.JobID, docID, "failed", truncateText(err.Error(), 500))
		return
	}
	if len(parsed.Pages) == 0 {
		_ = h.store.UpdateJobStatus(ctx, job.JobID, docID, "failed", "parser returned zero pages")
		return
	}

	if err := h.store.UpdateJobStatus(ctx, job.JobID, docID, "indexing", ""); err != nil {
		slog.Error("update job to indexing failed", "job_id", job.JobID, "document_id", docID, "error", err)
		return
	}

	if err := h.store.CompleteIngest(ctx, job.JobID, docID, parsed.Pages, parsed.Chunks); err != nil {
		slog.Error("complete ingest failed", "job_id", job.JobID, "document_id", docID, "error", err)
		_ = h.store.UpdateJobStatus(ctx, job.JobID, docID, "failed", truncateText(err.Error(), 500))
		return
	}

	if h.retrievalURL != "" {
		if err := h.reloadRetrieval(ctx, job.RequestID); err != nil {
			slog.Warn("retrieval reload failed after ingest", "document_id", docID, "error", err)
		}
	}
	slog.Info("document ingest ready", "job_id", job.JobID, "document_id", docID, "pages", len(parsed.Pages), "chunks", len(parsed.Chunks))
}

func (h *Handler) callParser(ctx context.Context, job ingestJob) (*parseResponse, error) {
	fileData, err := os.ReadFile(job.FilePath)
	if err != nil {
		return nil, fmt.Errorf("read staged file: %w", err)
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", job.Filename)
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

func (h *Handler) reloadRetrieval(ctx context.Context, requestID string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.retrievalURL+"/reload", http.NoBody)
	if err != nil {
		return err
	}
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	kbscope.ForwardAuthorization(ctx, req)
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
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
	return value[:maxBytes]
}
