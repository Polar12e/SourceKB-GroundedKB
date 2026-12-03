// Package ingest implements document upload, deduplication, and async parsing/indexing orchestration.
package ingest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/store"
)

const (
	maxUploadBytes   = 32 << 20 // 32 MiB
	defaultQueueSize = 64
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
		client: &http.Client{
			Timeout: 90 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		jobs: make(chan ingestJob, defaultQueueSize),
	}
	return h.WithAllowedFileRoots(uploadDir), nil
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
	access := kbscope.FromContext(r.Context())
	if !access.Write {
		writeError(w, http.StatusForbidden, "knowledge_base_forbidden", "the knowledge base token is read-only")
		return
	}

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
	if requested := strings.TrimSpace(r.FormValue("knowledge_base_id")); requested != "" && requested != access.KnowledgeBaseID {
		writeError(w, http.StatusForbidden, "knowledge_base_forbidden", "the requested knowledge base is outside the token scope")
		return
	}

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
		idHash := shaHex
		if access.KnowledgeBaseID != kbscope.DefaultID {
			sum := sha256.Sum256([]byte(access.KnowledgeBaseID + ":" + shaHex))
			idHash = hex.EncodeToString(sum[:])
		}
		docID = deriveDocumentID(safeFilename, ext, idHash)
	}

	if existing, found, err := h.store.FindDocumentBySHA256(r.Context(), shaHex); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to check duplicate document")
		return
	} else if found && existing != nil {
		writeJSON(w, http.StatusAccepted, existing)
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

	jobID := newRandomID("job")
	diskPath := filepath.Join(h.uploadDir, jobID+"_"+safeFilename)
	if err := os.WriteFile(diskPath, data, 0o600); err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", "failed to stage uploaded file")
		return
	}

	doc := store.Document{
		DocumentID:      docID,
		KnowledgeBaseID: access.KnowledgeBaseID,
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
		if errors.Is(err, store.ErrDocumentIDUnavailable) {
			writeError(w, http.StatusConflict, "document_id_unavailable", "document ID is unavailable")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to record queued document")
		return
	}

	job := ingestJob{
		JobID:     jobID,
		Access:    access,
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
