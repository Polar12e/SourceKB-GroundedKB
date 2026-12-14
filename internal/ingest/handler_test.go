package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"grounded-kb.local/internal/store"
)

type memoryDocStore struct {
	mu          sync.Mutex
	pingErr     error
	docs        map[string]store.Document
	sourceFiles map[string]string
	pages       map[string][]store.PageRecord
	chunks      map[string][]store.ChunkRecord
	jobs        map[string][]string // job_id -> status history
	errMsgs     map[string]string
	pending     []store.IngestJob
}

func newMemoryDocStore() *memoryDocStore {
	return &memoryDocStore{
		docs:        make(map[string]store.Document),
		sourceFiles: make(map[string]string),
		pages:       make(map[string][]store.PageRecord),
		chunks:      make(map[string][]store.ChunkRecord),
		jobs:        make(map[string][]string),
		errMsgs:     make(map[string]string),
	}
}

func (m *memoryDocStore) Ping(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pingErr
}

func (m *memoryDocStore) FindDocumentBySHA256(_ context.Context, sha256 string) (*store.Document, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, doc := range m.docs {
		if doc.SHA256 == sha256 && doc.Status != "failed" {
			copied := doc
			return &copied, true, nil
		}
	}
	return nil, false, nil
}

func (m *memoryDocStore) GetDocument(_ context.Context, documentID string) (*store.Document, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, ok := m.docs[documentID]
	if !ok {
		return nil, false, nil
	}
	copied := doc
	return &copied, true, nil
}

func (m *memoryDocStore) GetDocumentFile(_ context.Context, documentID string) (*store.Document, string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, ok := m.docs[documentID]
	if !ok {
		return nil, "", false, nil
	}
	copied := doc
	return &copied, m.sourceFiles[documentID], true, nil
}

func (m *memoryDocStore) GetDocumentPage(_ context.Context, documentID string, page int) (*store.PageRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.pages[documentID] {
		if rec.Page == page {
			copied := rec
			return &copied, true, nil
		}
	}
	return nil, false, nil
}

func (m *memoryDocStore) ListDocuments(context.Context) ([]store.Document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]store.Document, 0, len(m.docs))
	for _, doc := range m.docs {
		out = append(out, doc)
	}
	return out, nil
}

func (m *memoryDocStore) CreateQueuedDocument(_ context.Context, doc store.Document, sourceFile, jobID, requestID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pending = append(m.pending, store.IngestJob{JobID: jobID, Document: doc, FilePath: sourceFile, RequestID: requestID})
	m.docs[doc.DocumentID] = doc
	m.sourceFiles[doc.DocumentID] = sourceFile
	m.jobs[jobID] = append(m.jobs[jobID], doc.Status)
	return nil
}

func (m *memoryDocStore) ClaimIngestJob(ctx context.Context, lease time.Duration) (*store.IngestJob, error) {
	m.mu.Lock()
	if len(m.pending) == 0 {
		m.mu.Unlock()
		return nil, nil
	}
	job := m.pending[0]
	m.pending = m.pending[1:]
	m.mu.Unlock()
	return &job, m.UpdateJobStatus(ctx, job, "parsing", "")
}
func (m *memoryDocStore) UpdateJobStatus(_ context.Context, job store.IngestJob, status, errMsg string) error {
	jobID, documentID := job.JobID, job.Document.DocumentID
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, ok := m.docs[documentID]
	if !ok {
		return errors.New("document missing")
	}
	doc.Status = status
	m.docs[documentID] = doc
	m.jobs[jobID] = append(m.jobs[jobID], status)
	m.errMsgs[documentID] = errMsg
	return nil
}

func (m *memoryDocStore) CompleteIngest(_ context.Context, job store.IngestJob, pages []store.PageRecord, chunks []store.ChunkRecord) error {
	jobID, documentID := job.JobID, job.Document.DocumentID
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, ok := m.docs[documentID]
	if !ok {
		return errors.New("document missing")
	}
	doc.PageCount = len(pages)
	doc.Status = "ready"
	m.docs[documentID] = doc
	m.pages[documentID] = slices.Clone(pages)
	m.chunks[documentID] = slices.Clone(chunks)
	m.jobs[jobID] = append(m.jobs[jobID], "ready")
	return nil
}

func (m *memoryDocStore) historyForDoc(documentID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, history := range m.jobs {
		if len(history) > 0 {
			return slices.Clone(history)
		}
	}
	_ = documentID
	return nil
}

func buildMultipartUpload(t *testing.T, fields map[string]string, fileField, filename string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	if fileField != "" {
		part, err := writer.CreateFormFile(fileField, filename)
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatalf("write file bytes: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return &buf, writer.FormDataContentType()
}

func waitForStatus(t *testing.T, mux *http.ServeMux, docID, want string) store.Document {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/documents/"+docID, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			var doc store.Document
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("decode document: %v", err)
			}
			if doc.Status == want {
				return doc
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("document %s did not reach status %q before timeout", docID, want)
	return store.Document{}
}

func TestIngestUploadWorkerAndSHA256Idempotency(t *testing.T) {
	mem := newMemoryDocStore()
	var parserCalls atomic.Int32

	parserSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parserCalls.Add(1)
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Fatalf("parser multipart: %v", err)
		}
		docID := r.FormValue("document_id")
		_ = json.NewEncoder(w).Encode(parseResponse{
			DocumentID: docID,
			PageCount:  2,
			Pages: []store.PageRecord{
				{Page: 1, Text: "## 第一条 披露原则\n信息应当真实准确完整。"},
				{Page: 2, Text: "## 第二条 内部审阅\n财务及法务复核后发布。"},
			},
			Chunks: []store.ChunkRecord{
				{
					ChunkID:   docID + ":p1:c0",
					Page:      1,
					Index:     0,
					LineStart: 1,
					LineEnd:   2,
					Section:   "第一条 披露原则",
					Text:      "## 第一条 披露原则\n信息应当真实准确完整。",
					IndexText: "标题：披露制度 | 章节：第一条 披露原则\n## 第一条 披露原则\n信息应当真实准确完整。",
				},
			},
		})
	}))
	defer parserSrv.Close()

	handler, err := NewHandler(mem, parserSrv.URL, t.TempDir())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	workerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go handler.StartWorker(workerCtx)

	payload := []byte("## 第一条 披露原则\n信息应当真实准确完整。")
	body, ctype := buildMultipartUpload(t, map[string]string{
		"document_id":      "disclosure-policy-2025",
		"title":            "信息披露管理制度",
		"category":         "policy",
		"visibility":       "internal",
		"lifecycle_status": "effective",
		"effective_date":   "2025-01-01",
		"year":             "2025",
	}, "file", "disclosure.md", payload)

	req := httptest.NewRequest(http.MethodPost, "/documents", body)
	req.Header.Set("Content-Type", ctype)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body = %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Fatal("expected non-empty X-Request-ID header")
	}

	var queued store.Document
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil {
		t.Fatalf("decode queued doc: %v", err)
	}
	if queued.Status != "queued" || queued.DocumentID != "disclosure-policy-2025" || queued.PageCount != 0 {
		t.Fatalf("unexpected queued response: %+v", queued)
	}

	readyDoc := waitForStatus(t, mux, "disclosure-policy-2025", "ready")
	if readyDoc.PageCount != 2 || readyDoc.Category != "policy" || readyDoc.Visibility != "internal" {
		t.Fatalf("unexpected ready document: %+v", readyDoc)
	}
	if readyDoc.IndexStatus != "pending" {
		t.Fatalf("unpublished document: %+v", readyDoc)
	}
	history := mem.historyForDoc("disclosure-policy-2025")
	wantHistory := []string{"queued", "parsing", "indexing", "ready"}
	if !slices.Equal(history, wantHistory) {
		t.Fatalf("status history = %v, want %v", history, wantHistory)
	}

	// Duplicate SHA-256 upload should return the existing document idempotently without re-parsing.
	dupBody, dupCtype := buildMultipartUpload(t, map[string]string{
		"document_id": "different-id-same-bytes",
		"title":       "信息披露管理制度",
	}, "file", "disclosure-copy.md", payload)
	dupReq := httptest.NewRequest(http.MethodPost, "/documents", dupBody)
	dupReq.Header.Set("Content-Type", dupCtype)
	dupRec := httptest.NewRecorder()
	mux.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusAccepted {
		t.Fatalf("duplicate status = %d, want 202", dupRec.Code)
	}
	var dupDoc store.Document
	if err := json.Unmarshal(dupRec.Body.Bytes(), &dupDoc); err != nil {
		t.Fatalf("decode duplicate doc: %v", err)
	}
	if dupDoc.DocumentID != "disclosure-policy-2025" {
		t.Fatalf("duplicate returned doc_id = %q, want original id", dupDoc.DocumentID)
	}
	if parserCalls.Load() != 1 {
		t.Fatalf("parserCalls = %d, want 1", parserCalls.Load())
	}

	// List endpoint returns the document.
	listReq := httptest.NewRequest(http.MethodGet, "/documents", nil)
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "disclosure-policy-2025") {
		t.Fatalf("unexpected list response: %d %s", listRec.Code, listRec.Body.String())
	}
}

func TestIngestParserFailureMarksDocumentFailed(t *testing.T) {
	mem := newMemoryDocStore()
	parserSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_request","message":"corrupt pdf stream"}}`))
	}))
	defer parserSrv.Close()

	handler, err := NewHandler(mem, parserSrv.URL, t.TempDir())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	workerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go handler.StartWorker(workerCtx)

	body, ctype := buildMultipartUpload(t, map[string]string{
		"document_id": "bad-pdf-doc",
		"title":       "损坏测试PDF",
	}, "file", "broken.pdf", []byte("%PDF-corrupt"))
	req := httptest.NewRequest(http.MethodPost, "/documents", body)
	req.Header.Set("Content-Type", ctype)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}

	failed := waitForStatus(t, mux, "bad-pdf-doc", "failed")
	if failed.Status != "failed" {
		t.Fatalf("got status %q, want failed", failed.Status)
	}
	mem.mu.Lock()
	errMsg := mem.errMsgs["bad-pdf-doc"]
	mem.mu.Unlock()
	if !strings.Contains(errMsg, "corrupt pdf stream") {
		t.Fatalf("recorded error = %q, want corrupt pdf stream", errMsg)
	}
}

func TestIngestValidationAndReadiness(t *testing.T) {
	mem := newMemoryDocStore()
	handler, err := NewHandler(mem, "http://127.0.0.1:18085", t.TempDir())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	cases := []struct {
		name     string
		fields   map[string]string
		field    string
		filename string
		data     []byte
		wantCode string
	}{
		{
			name:     "missing title",
			fields:   map[string]string{},
			field:    "file",
			filename: "a.md",
			data:     []byte("hello"),
			wantCode: "invalid_request",
		},
		{
			name:     "missing file",
			fields:   map[string]string{"title": "制度"},
			wantCode: "invalid_request",
		},
		{
			name:     "unsupported extension",
			fields:   map[string]string{"title": "脚本"},
			field:    "file",
			filename: "run.exe",
			data:     []byte("MZ"),
			wantCode: "invalid_request",
		},
		{
			name:     "invalid document_id",
			fields:   map[string]string{"title": "制度", "document_id": "INVALID ID"},
			field:    "file",
			filename: "a.md",
			data:     []byte("hello"),
			wantCode: "invalid_request",
		},
		{
			name:     "invalid year",
			fields:   map[string]string{"title": "制度", "year": "1776"},
			field:    "file",
			filename: "a.md",
			data:     []byte("hello"),
			wantCode: "invalid_request",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, ctype := buildMultipartUpload(t, tc.fields, tc.field, tc.filename, tc.data)
			req := httptest.NewRequest(http.MethodPost, "/documents", body)
			req.Header.Set("Content-Type", ctype)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
			}
			var errResp errorBody
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
				t.Fatalf("decode error envelope: %v", err)
			}
			if errResp.Error.Code != tc.wantCode || errResp.Error.Message == "" {
				t.Fatalf("unexpected error envelope: %+v", errResp)
			}
		})
	}

	// Not found returns 404 JSON error envelope.
	notFoundReq := httptest.NewRequest(http.MethodGet, "/documents/missing-doc", nil)
	notFoundRec := httptest.NewRecorder()
	mux.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("missing doc status = %d, want 404", notFoundRec.Code)
	}

	// Readyz toggles 200 vs 503 with DB health.
	readyReq := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	readyRec := httptest.NewRecorder()
	mux.ServeHTTP(readyRec, readyReq)
	if readyRec.Code != http.StatusOK {
		t.Fatalf("readyz status = %d, want 200", readyRec.Code)
	}

	mem.pingErr = errors.New("connection refused")
	unreadyRec := httptest.NewRecorder()
	mux.ServeHTTP(unreadyRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if unreadyRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready status = %d, want 503", unreadyRec.Code)
	}
}

func TestDocumentFileAndViewerEndpoints(t *testing.T) {
	mem := newMemoryDocStore()
	uploadDir := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("forbidden"), 0o600); err != nil {
		t.Fatal(err)
	}

	pdfBytes := []byte("%PDF-1.4 sample binary bytes")
	localFile := filepath.Join(uploadDir, "policy.pdf")
	if err := os.WriteFile(localFile, pdfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	mem.docs["pol-view-1"] = store.Document{
		DocumentID:      "pol-view-1",
		Source:          "upload",
		Title:           "差旅管理办法",
		Category:        "policy",
		Visibility:      "internal",
		LifecycleStatus: "effective",
		SourceURL:       "https://wiki.example.internal/policies/travel.pdf",
		SHA256:          strings.Repeat("a", 64),
		PageCount:       2,
		Status:          "ready",
	}
	mem.sourceFiles["pol-view-1"] = localFile
	mem.pages["pol-view-1"] = []store.PageRecord{
		{
			Page: 1,
			Text: "# 第一章 总则\n第二条 一线城市 650 元。",
			SourceAnchors: []store.SourceAnchor{
				{Line: 1, CharStart: 0, CharEnd: 8, BBox: []float64{0.1, 0.1, 0.5, 0.15}},
				{Line: 2, CharStart: 9, CharEnd: 24, BBox: []float64{0.1, 0.2, 0.7, 0.25}},
			},
		},
	}

	// External-only fallback document
	mem.docs["ext-only"] = store.Document{
		DocumentID: "ext-only",
		Source:     "url",
		Title:      "外部公告",
		SourceURL:  "https://example.com/notice.pdf",
		SHA256:     strings.Repeat("b", 64),
		PageCount:  1,
		Status:     "ready",
	}
	mem.sourceFiles["ext-only"] = outsideFile // Outside allowed roots, must NOT be served!

	handler, err := NewHandler(mem, "http://127.0.0.1:18085", uploadDir)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	// 1. Range-capable local file serving
	fileReq := httptest.NewRequest(http.MethodGet, "/documents/pol-view-1/file", nil)
	fileReq.Header.Set("Range", "bytes=0-3")
	fileRec := httptest.NewRecorder()
	mux.ServeHTTP(fileRec, fileReq)
	if fileRec.Code != http.StatusPartialContent || fileRec.Body.String() != "%PDF" {
		t.Fatalf("range file response = %d %q", fileRec.Code, fileRec.Body.String())
	}
	if fileRec.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("Content-Type = %q", fileRec.Header().Get("Content-Type"))
	}

	// 2. Outside root file path is ignored and falls back to source_url 302 redirect (never leaks outsideFile)
	extReq := httptest.NewRequest(http.MethodGet, "/documents/ext-only/file", nil)
	extRec := httptest.NewRecorder()
	mux.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusFound || extRec.Header().Get("Location") != "https://example.com/notice.pdf" {
		t.Fatalf("external fallback = %d loc=%q", extRec.Code, extRec.Header().Get("Location"))
	}

	// 3. HTML viewer highlights line_start..line_end and shows origin anchor & file link
	viewReq := httptest.NewRequest(http.MethodGet, "/documents/pol-view-1/view?page=1&line_start=2&line_end=2", nil)
	viewRec := httptest.NewRecorder()
	mux.ServeHTTP(viewRec, viewReq)
	if viewRec.Code != http.StatusOK {
		t.Fatalf("view status = %d", viewRec.Code)
	}
	html := viewRec.Body.String()
	if !strings.Contains(html, `id="L2" class="line hl"`) ||
		!strings.Contains(html, "char 9-24") ||
		!strings.Contains(html, "bbox 0.10,0.20,0.70,0.25") ||
		!strings.Contains(html, "/documents/pol-view-1/file#page=1") {
		t.Fatalf("unexpected viewer HTML:\n%s", html)
	}
}
