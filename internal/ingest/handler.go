// Package ingest implements document upload, deduplication, and async parsing/indexing orchestration.
package ingest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"grounded-kb.local/internal/store"
)

const (
	maxUploadBytes   = 32 << 20 // 32 MiB
	defaultQueueSize = 64
	jobTimeout       = 2 * time.Minute
)

var (
	supportedExtensions = map[string]struct{}{
		".pdf":      {},
		".md":       {},
		".markdown": {},
		".txt":      {},
	}
	documentIDRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
)

// DocumentStore abstracts PostgreSQL document and ingest-job persistence.
type DocumentStore interface {
	Ping(ctx context.Context) error
	FindDocumentBySHA256(ctx context.Context, sha256 string) (*store.Document, bool, error)
	GetDocument(ctx context.Context, documentID string) (*store.Document, bool, error)
	GetDocumentFile(ctx context.Context, documentID string) (*store.Document, string, bool, error)
	GetDocumentPage(ctx context.Context, documentID string, page int) (*store.PageRecord, bool, error)
	ListDocuments(ctx context.Context) ([]store.Document, error)
	CreateQueuedDocument(ctx context.Context, doc store.Document, sourceFile, jobID string) error
	UpdateJobStatus(ctx context.Context, jobID, documentID, status, errMsg string) error
	CompleteIngest(ctx context.Context, jobID, documentID string, pages []store.PageRecord, chunks []store.ChunkRecord) error
}

type ingestJob struct {
	JobID     string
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

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Handler coordinates HTTP document upload/query routes and an async worker queue.
type Handler struct {
	store        DocumentStore
	parserURL    string
	retrievalURL string
	uploadDir    string
	allowedRoots []string
	client       *http.Client
	jobs         chan ingestJob
}

// NewHandler validates upstream URLs, prepares upload storage, and builds an ingest Handler.
func NewHandler(docStore DocumentStore, parserURL, retrievalURL, uploadDir string) (*Handler, error) {
	if docStore == nil {
		return nil, errors.New("document store must not be nil")
	}
	cleanParser, err := validateServiceURL(parserURL, true, "parser")
	if err != nil {
		return nil, err
	}
	cleanRetrieval, err := validateServiceURL(retrievalURL, false, "retrieval")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(uploadDir) == "" {
		uploadDir = filepath.Join(os.TempDir(), "grounded-kb-uploads")
	}
	if err := os.MkdirAll(uploadDir, 0o755); err != nil {
		return nil, fmt.Errorf("create upload dir: %w", err)
	}
	h := &Handler{
		store:        docStore,
		parserURL:    cleanParser,
		retrievalURL: cleanRetrieval,
		uploadDir:    uploadDir,
		client:       &http.Client{Timeout: 90 * time.Second},
		jobs:         make(chan ingestJob, defaultQueueSize),
	}
	return h.WithAllowedFileRoots(uploadDir), nil
}

// WithAllowedFileRoots appends extra read-only directories from which /documents/{id}/file may serve sources.
func (h *Handler) WithAllowedFileRoots(roots ...string) *Handler {
	for _, root := range roots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" {
			continue
		}
		if resolved := resolveCleanPath(trimmed); resolved != "" {
			h.allowedRoots = append(h.allowedRoots, resolved)
		}
	}
	return h
}

func validateServiceURL(raw string, required bool, label string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		if required {
			return "", fmt.Errorf("invalid %s URL: empty", label)
		}
		return "", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid %s URL: %q", label, raw)
	}
	return parsed.String(), nil
}

// RegisterRoutes attaches ingest API and readiness endpoints onto mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /readyz", h.handleReadyz)
	mux.HandleFunc("GET /documents", h.handleListDocuments)
	mux.HandleFunc("POST /documents", h.handleCreateDocument)
	mux.HandleFunc("GET /documents/{document_id}", h.handleGetDocument)
	mux.HandleFunc("GET /documents/{document_id}/file", h.handleGetDocumentFile)
	mux.HandleFunc("GET /documents/{document_id}/view", h.handleViewDocumentPage)
}

// UnconfiguredHandler mounts /readyz (503) and /documents* fallback routes when Postgres is unset.
func UnconfiguredHandler(mux *http.ServeMux) {
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w, r)
		writeError(w, http.StatusServiceUnavailable, "store_unconfigured", "DATABASE_URL is not configured")
	})
	unavailable := func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w, r)
		writeError(w, http.StatusServiceUnavailable, "store_unconfigured", "DATABASE_URL is not configured")
	}
	mux.HandleFunc("GET /documents", unavailable)
	mux.HandleFunc("POST /documents", unavailable)
	mux.HandleFunc("GET /documents/{document_id}", unavailable)
	mux.HandleFunc("GET /documents/{document_id}/file", unavailable)
	mux.HandleFunc("GET /documents/{document_id}/view", unavailable)
}

// StartWorker processes queued ingest jobs sequentially until ctx is cancelled.
func (h *Handler) StartWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-h.jobs:
			jobCtx, cancel := context.WithTimeout(ctx, jobTimeout)
			h.processJob(jobCtx, job)
			cancel()
		}
	}
}

func (h *Handler) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w, r)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := h.store.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", fmt.Sprintf("postgres unavailable: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ready",
		"service": "ingest",
	})
}

func (h *Handler) handleListDocuments(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w, r)
	docs, err := h.store.ListDocuments(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to list documents")
		return
	}
	if docs == nil {
		docs = []store.Document{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": docs})
}

func (h *Handler) handleGetDocument(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w, r)
	documentID := strings.TrimSpace(r.PathValue("document_id"))
	if !documentIDRegexp.MatchString(documentID) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid document_id")
		return
	}
	doc, found, err := h.store.GetDocument(r.Context(), documentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load document")
		return
	}
	if !found || doc == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("document %q not found", documentID))
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (h *Handler) handleCreateDocument(w http.ResponseWriter, r *http.Request) {
	requestID := ensureRequestID(w, r)

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes+(1<<20))
	if err := r.ParseMultipartForm(maxUploadBytes); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusBadRequest, "invalid_request", "uploaded payload exceeds 32MB limit")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "multipart/form-data required")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "title is required")
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "file is required")
		return
	}
	defer file.Close()

	safeFilename := sanitizeFilename(header.Filename)
	ext := strings.ToLower(filepath.Ext(safeFilename))
	if _, ok := supportedExtensions[ext]; !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("unsupported file type %q; supported: .pdf, .md, .markdown, .txt", ext))
		return
	}

	data, err := io.ReadAll(io.LimitReader(file, maxUploadBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "failed to read uploaded file")
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "uploaded file must not be empty")
		return
	}
	if len(data) > maxUploadBytes {
		writeError(w, http.StatusBadRequest, "invalid_request", "uploaded file exceeds 32MB limit")
		return
	}

	year := 0
	if rawYear := strings.TrimSpace(r.FormValue("year")); rawYear != "" {
		parsedYear, err := strconv.Atoi(rawYear)
		if err != nil || parsedYear < 1900 || parsedYear > 2100 {
			writeError(w, http.StatusBadRequest, "invalid_request", "year must be an integer between 1900 and 2100")
			return
		}
		year = parsedYear
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	docID := strings.TrimSpace(r.FormValue("document_id"))
	if docID != "" {
		if !documentIDRegexp.MatchString(docID) {
			writeError(w, http.StatusBadRequest, "invalid_request", "document_id must match ^[a-z0-9][a-z0-9._-]{0,127}$")
			return
		}
	} else {
		docID = deriveDocumentID(safeFilename, ext, shaHex)
	}

	if existing, found, err := h.store.FindDocumentBySHA256(r.Context(), shaHex); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to check duplicate document")
		return
	} else if found && existing != nil {
		writeJSON(w, http.StatusAccepted, existing)
		return
	}

	jobID := newRandomID("job")
	diskPath := filepath.Join(h.uploadDir, jobID+"_"+safeFilename)
	if err := os.WriteFile(diskPath, data, 0o600); err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", "failed to stage uploaded file")
		return
	}

	sourceURL := strings.TrimSpace(r.FormValue("source_url"))
	if sourceURL != "" {
		parsedSource, err := url.Parse(sourceURL)
		if err != nil || (parsedSource.Scheme != "http" && parsedSource.Scheme != "https") || parsedSource.Host == "" {
			writeError(w, http.StatusBadRequest, "invalid_request", "source_url must be a valid http(s) URL")
			return
		}
	}

	doc := store.Document{
		DocumentID:      docID,
		Source:          "upload",
		Title:           title,
		Company:         strings.TrimSpace(r.FormValue("company")),
		Year:            year,
		DocType:         strings.TrimSpace(r.FormValue("doc_type")),
		Category:        strings.TrimSpace(r.FormValue("category")),
		Visibility:      strings.TrimSpace(r.FormValue("visibility")),
		LifecycleStatus: strings.TrimSpace(r.FormValue("lifecycle_status")),
		EffectiveDate:   strings.TrimSpace(r.FormValue("effective_date")),
		SourceURL:       sourceURL,
		SHA256:          shaHex,
		PageCount:       0,
		Status:          "queued",
	}

	if err := h.store.CreateQueuedDocument(r.Context(), doc, diskPath, jobID); err != nil {
		_ = os.Remove(diskPath)
		writeError(w, http.StatusInternalServerError, "store_error", "failed to record queued document")
		return
	}

	job := ingestJob{
		JobID:     jobID,
		Document:  doc,
		FilePath:  diskPath,
		Filename:  safeFilename,
		RequestID: requestID,
	}
	select {
	case h.jobs <- job:
		writeJSON(w, http.StatusAccepted, doc)
	default:
		_ = h.store.UpdateJobStatus(r.Context(), jobID, doc.DocumentID, "failed", "ingest queue is full")
		writeError(w, http.StatusServiceUnavailable, "queue_full", "ingest queue is full")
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

func sanitizeFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == "/" {
		return "upload.txt"
	}
	return base
}

func deriveDocumentID(filename, ext, shaHex string) string {
	stem := strings.TrimSuffix(strings.ToLower(filename), ext)
	var b strings.Builder
	prevHyphen := false
	for _, r := range stem {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_':
			b.WriteRune(r)
			prevHyphen = false
		default:
			if !prevHyphen && b.Len() > 0 {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
	}
	slug := strings.Trim(b.String(), "._-")
	suffix := shaHex[:8]
	if slug == "" {
		return "doc-" + shaHex[:12]
	}
	maxSlugLen := 128 - 1 - len(suffix)
	if len(slug) > maxSlugLen {
		slug = strings.TrimRight(slug[:maxSlugLen], "._-")
	}
	if slug == "" || !isAlphaNumLower(slug[0]) {
		return "doc-" + shaHex[:12]
	}
	return slug + "-" + suffix
}

func isAlphaNumLower(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func ensureRequestID(w http.ResponseWriter, r *http.Request) string {
	requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if requestID == "" {
		requestID = newRandomID("req")
		r.Header.Set("X-Request-ID", requestID)
	}
	w.Header().Set("X-Request-ID", requestID)
	return requestID
}

func newRandomID(prefix string) string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(raw[:])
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

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	var body errorBody
	body.Error.Code = code
	body.Error.Message = message
	writeJSON(w, status, body)
}

func (h *Handler) handleGetDocumentFile(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w, r)
	documentID := strings.TrimSpace(r.PathValue("document_id"))
	if !documentIDRegexp.MatchString(documentID) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid document_id")
		return
	}
	doc, sourceFile, found, err := h.store.GetDocumentFile(r.Context(), documentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to inspect document source")
		return
	}
	if !found || doc == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("document %q not found", documentID))
		return
	}

	resolved := h.resolveAllowedFile(sourceFile)
	if resolved != "" {
		f, err := os.Open(resolved)
		if err == nil {
			defer f.Close()
			if info, statErr := f.Stat(); statErr == nil && info.Mode().IsRegular() {
				ctype := contentTypeForExt(filepath.Ext(resolved))
				w.Header().Set("Content-Type", ctype)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				disp := mime.FormatMediaType("inline", map[string]string{"filename": filepath.Base(resolved)})
				if disp != "" {
					w.Header().Set("Content-Disposition", disp)
				}
				http.ServeContent(w, r, filepath.Base(resolved), info.ModTime(), f)
				return
			}
		}
	}

	if doc.SourceURL != "" {
		http.Redirect(w, r, doc.SourceURL, http.StatusFound)
		return
	}
	writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("source file unavailable for document %q", documentID))
}

func (h *Handler) handleViewDocumentPage(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w, r)
	documentID := strings.TrimSpace(r.PathValue("document_id"))
	if !documentIDRegexp.MatchString(documentID) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid document_id")
		return
	}

	pageNo := 1
	if rawPage := strings.TrimSpace(r.URL.Query().Get("page")); rawPage != "" {
		parsed, err := strconv.Atoi(rawPage)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "page must be >= 1")
			return
		}
		pageNo = parsed
	}
	lineStart := 0
	if rawStart := strings.TrimSpace(r.URL.Query().Get("line_start")); rawStart != "" {
		parsed, err := strconv.Atoi(rawStart)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "line_start must be >= 1")
			return
		}
		lineStart = parsed
	}
	lineEnd := lineStart
	if rawEnd := strings.TrimSpace(r.URL.Query().Get("line_end")); rawEnd != "" {
		parsed, err := strconv.Atoi(rawEnd)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "line_end must be >= 1")
			return
		}
		lineEnd = parsed
	}
	if lineStart > 0 && lineEnd < lineStart {
		lineEnd = lineStart
	}

	doc, found, err := h.store.GetDocument(r.Context(), documentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load document")
		return
	}
	if !found || doc == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("document %q not found", documentID))
		return
	}

	pageRec, pageFound, err := h.store.GetDocumentPage(r.Context(), documentID, pageNo)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load document page")
		return
	}
	if !pageFound || pageRec == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("page %d not found for document %q", pageNo, documentID))
		return
	}

	anchorByLine := make(map[int]store.SourceAnchor, len(pageRec.SourceAnchors))
	for _, a := range pageRec.SourceAnchors {
		anchorByLine[a.Line] = a
	}

	rawLines := splitPageLines(pageRec.Text)
	type viewLine struct {
		Number      int
		Text        string
		Highlighted bool
		AnchorMeta  string
	}
	lines := make([]viewLine, 0, len(rawLines))
	for idx, text := range rawLines {
		n := idx + 1
		meta := ""
		if a, ok := anchorByLine[n]; ok {
			meta = fmt.Sprintf("char %d-%d", a.CharStart, a.CharEnd)
			if len(a.BBox) == 4 {
				meta += fmt.Sprintf(" | bbox %.2f,%.2f,%.2f,%.2f", a.BBox[0], a.BBox[1], a.BBox[2], a.BBox[3])
			}
		}
		lines = append(lines, viewLine{
			Number:      n,
			Text:        text,
			Highlighted: lineStart > 0 && n >= lineStart && n <= lineEnd,
			AnchorMeta:  meta,
		})
	}

	shortSHA := doc.SHA256
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}

	fileURL := fmt.Sprintf("/documents/%s/file#page=%d", url.PathEscape(documentID), pageNo)
	var prevURL, nextURL string
	if pageNo > 1 {
		prevURL = fmt.Sprintf("/documents/%s/view?page=%d", url.PathEscape(documentID), pageNo-1)
	}
	if doc.PageCount == 0 || pageNo < doc.PageCount {
		nextURL = fmt.Sprintf("/documents/%s/view?page=%d", url.PathEscape(documentID), pageNo+1)
	}

	data := struct {
		Doc       *store.Document
		ShortSHA  string
		Page      int
		LineStart int
		LineEnd   int
		FileURL   string
		PrevURL   string
		NextURL   string
		Lines     []viewLine
	}{
		Doc:       doc,
		ShortSHA:  shortSHA,
		Page:      pageNo,
		LineStart: lineStart,
		LineEnd:   lineEnd,
		FileURL:   fileURL,
		PrevURL:   prevURL,
		NextURL:   nextURL,
		Lines:     lines,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = documentViewTmpl.Execute(w, data)
}

func (h *Handler) resolveAllowedFile(candidate string) string {
	trimmed := strings.TrimSpace(candidate)
	if trimmed == "" || len(h.allowedRoots) == 0 {
		return ""
	}
	resolved := resolveCleanPath(trimmed)
	if resolved == "" {
		return ""
	}
	for _, root := range h.allowedRoots {
		rel, err := filepath.Rel(root, resolved)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return resolved
		}
	}
	return ""
}

func resolveCleanPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return eval
	}
	return filepath.Clean(abs)
}

func contentTypeForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".pdf":
		return "application/pdf"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func splitPageLines(raw string) []string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	var out []string
	for _, line := range strings.Split(normalized, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

var documentViewTmpl = template.Must(template.New("view").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>{{.Doc.Title}} - 第 {{.Page}} 页 | GroundedKB</title>
  <style>
    body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; margin: 0; background: #f7f8fa; color: #1f2328; }
    .topbar { background: #fff; border-bottom: 1px solid #d0d7de; padding: 14px 24px; display: flex; flex-wrap: wrap; gap: 12px; align-items: center; justify-content: space-between; }
    .title { font-size: 16px; font-weight: 600; margin: 0 0 4px 0; }
    .meta { font-size: 12px; color: #57606a; display: flex; flex-wrap: wrap; gap: 8px; }
    .badge { background: #eff2f5; border: 1px solid #d0d7de; border-radius: 999px; padding: 2px 8px; }
    .actions { display: flex; gap: 8px; flex-wrap: wrap; }
    .btn { text-decoration: none; font-size: 13px; padding: 6px 12px; border-radius: 6px; border: 1px solid #d0d7de; background: #fff; color: #0969da; }
    .btn-primary { background: #0969da; border-color: #0969da; color: #fff; }
    .container { max-width: 980px; margin: 20px auto; background: #fff; border: 1px solid #d0d7de; border-radius: 8px; overflow: hidden; }
    .line { display: grid; grid-template-columns: 56px 1fr auto; gap: 12px; padding: 6px 16px; border-bottom: 1px solid #f0f2f4; font-size: 14px; line-height: 1.6; }
    .line:last-child { border-bottom: none; }
    .line.hl { background: #fff8c5; border-left: 4px solid #d4a72c; padding-left: 12px; }
    .num { color: #6e7781; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; user-select: none; text-align: right; }
    .txt { white-space: pre-wrap; word-break: break-word; }
    .anchor { color: #8c959f; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 11px; align-self: center; }
  </style>
</head>
<body>
  <header class="topbar">
    <div>
      <h1 class="title">{{.Doc.Title}}</h1>
      <div class="meta">
        <span class="badge">{{.Doc.DocumentID}}</span>
        <span class="badge">第 {{.Page}} / {{.Doc.PageCount}} 页</span>
        {{if .Doc.Category}}<span class="badge">{{.Doc.Category}}</span>{{end}}
        {{if .Doc.Visibility}}<span class="badge">{{.Doc.Visibility}}</span>{{end}}
        {{if .Doc.LifecycleStatus}}<span class="badge">{{.Doc.LifecycleStatus}}</span>{{end}}
        {{if .LineStart}}<span class="badge">引用行 L{{.LineStart}}-L{{.LineEnd}}</span>{{end}}
        {{if .ShortSHA}}<span class="badge">sha256:{{.ShortSHA}}</span>{{end}}
      </div>
    </div>
    <nav class="actions">
      {{if .PrevURL}}<a class="btn" href="{{.PrevURL}}">上一页</a>{{end}}
      {{if .NextURL}}<a class="btn" href="{{.NextURL}}">下一页</a>{{end}}
      <a class="btn btn-primary" href="{{.FileURL}}" target="_blank" rel="noopener">打开原文件 (p.{{.Page}})</a>
      {{if .Doc.SourceURL}}<a class="btn" href="{{.Doc.SourceURL}}" target="_blank" rel="noopener">外部来源链接</a>{{end}}
    </nav>
  </header>
  <main class="container">
    {{range .Lines}}
    <div id="L{{.Number}}" class="line{{if .Highlighted}} hl{{end}}">
      <span class="num">{{.Number}}</span>
      <span class="txt">{{.Text}}</span>
      {{if .AnchorMeta}}<span class="anchor">{{.AnchorMeta}}</span>{{end}}
    </div>
    {{end}}
  </main>
</body>
</html>
`))
