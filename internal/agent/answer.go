// Package agent provides a minimal extractive RAG answer handler.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/store"
)

type askRequest struct {
	Question string            `json:"question"`
	Filters  map[string]string `json:"filters,omitempty"`
	TopK     *int              `json:"top_k,omitempty"`
}

type locator struct {
	Page      int    `json:"page"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
	Section   string `json:"section,omitempty"`
}

type anchor struct {
	LineStart int `json:"line_start"`
	LineEnd   int `json:"line_end"`
}

type searchHit struct {
	ChunkID      string   `json:"chunk_id"`
	DocumentID   string   `json:"document_id"`
	Text         string   `json:"text"`
	AnchorText   string   `json:"anchor_text"`
	Locator      locator  `json:"locator"`
	Anchor       anchor   `json:"anchor"`
	Channels     []string `json:"channels"`
	Score        float64  `json:"score"`
	MatchedTerms []string `json:"matched_terms"`
	SourceURL    string   `json:"source_url,omitempty"`
}

type searchResponse struct {
	Hits []searchHit `json:"hits"`
}

type citation struct {
	DocumentID string `json:"document_id"`
	Page       int    `json:"page"`
	LineStart  int    `json:"line_start"`
	LineEnd    int    `json:"line_end"`
	Quote      string `json:"quote"`
	URL        string `json:"url,omitempty"`
}

type answer struct {
	Answer    string     `json:"answer"`
	Status    string     `json:"status"`
	Citations []citation `json:"citations"`
	TraceID   string     `json:"trace_id"`
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

const defaultMaxAgentSteps = 5

// TraceRecorder persists completed /ask execution telemetry when configured.
type TraceRecorder interface {
	RecordAgentTrace(ctx context.Context, trace store.AgentTrace) error
}

// Handler answers /ask by coordinating retrieval, optional multi-step LLM
// tool calls, and citation/evidence verification with deterministic fallback.
type Handler struct {
	retrievalURL  string
	modelURL      string
	llmEnabled    bool
	maxSteps      int
	publicBaseURL string
	client        *http.Client
	modelClient   *http.Client
	traceRecorder TraceRecorder
}

func NewHandler(retrievalURL string) (*Handler, error) {
	return NewHandlerWithOptions(retrievalURL, "", false, defaultMaxAgentSteps)
}

// WithTraceRecorder attaches an optional trace sink (such as PostgreSQL) to Handler.
func (h *Handler) WithTraceRecorder(recorder TraceRecorder) *Handler {
	h.traceRecorder = recorder
	return h
}

// WithPublicBaseURL sets the external base URL (e.g. http://127.0.0.1:8080) prefixed onto citation links.
func (h *Handler) WithPublicBaseURL(baseURL string) *Handler {
	h.publicBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return h
}

func (h *Handler) buildCitationURL(documentID, sourceURL string, page, lineStart, lineEnd int) string {
	trimmedSource := strings.TrimSpace(sourceURL)
	if trimmedSource != "" {
		if parsed, err := url.Parse(trimmedSource); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
			if strings.HasSuffix(strings.ToLower(parsed.Path), ".pdf") && parsed.Fragment == "" {
				return fmt.Sprintf("%s#page=%d", trimmedSource, page)
			}
			return trimmedSource
		}
	}
	viewPath := fmt.Sprintf(
		"/documents/%s/view?page=%d&line_start=%d&line_end=%d#L%d",
		url.PathEscape(documentID),
		page,
		lineStart,
		lineEnd,
		lineStart,
	)
	if h.publicBaseURL != "" {
		return h.publicBaseURL + viewPath
	}
	return viewPath
}

func NewHandlerWithLLM(retrievalURL, modelGatewayURL string, enabled bool) (*Handler, error) {
	return NewHandlerWithOptions(retrievalURL, modelGatewayURL, enabled, defaultMaxAgentSteps)
}

func NewHandlerWithOptions(retrievalURL, modelGatewayURL string, enabled bool, maxSteps int) (*Handler, error) {
	parsed, err := url.Parse(strings.TrimRight(retrievalURL, "/"))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid retrieval URL: %q", retrievalURL)
	}
	modelURL := ""
	if enabled {
		parsedModel, err := url.Parse(strings.TrimRight(modelGatewayURL, "/"))
		if err != nil || parsedModel.Scheme == "" || parsedModel.Host == "" {
			return nil, fmt.Errorf("invalid model gateway URL: %q", modelGatewayURL)
		}
		modelURL = parsedModel.String()
	}
	if maxSteps < 1 {
		maxSteps = defaultMaxAgentSteps
	}
	return &Handler{
		retrievalURL: parsed.String(),
		modelURL:     modelURL,
		llmEnabled:   enabled,
		maxSteps:     maxSteps,
		client: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		modelClient: &http.Client{Timeout: 60 * time.Second},
	}, nil
}

type retrievalHTTPError struct {
	status  int
	message string
}

func (e *retrievalHTTPError) Error() string {
	return e.message
}

func extractErrorMessage(body []byte) string {
	var parsed errorBody
	if err := json.Unmarshal(body, &parsed); err == nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return strings.TrimSpace(parsed.Error.Message)
	}
	return strings.TrimSpace(string(body))
}

func (h *Handler) searchRetrieval(ctx context.Context, requestID, query string, filters map[string]string, topK int) ([]searchHit, int, error) {
	if filters == nil {
		filters = map[string]string{}
	}
	payload, err := json.Marshal(map[string]any{
		"query":   query,
		"filters": filters,
		"top_k":   topK,
	})
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("encode retrieval request: %w", err)
	}

	httpRequest, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		h.retrievalURL+"/search",
		bytes.NewReader(payload),
	)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("build retrieval request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("X-Request-ID", requestID)
	kbscope.ForwardAuthorization(ctx, httpRequest)

	httpResponse, err := h.client.Do(httpRequest)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	defer httpResponse.Body.Close()
	if httpResponse.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(httpResponse.Body, 512))
		return nil, httpResponse.StatusCode, &retrievalHTTPError{
			status:  httpResponse.StatusCode,
			message: extractErrorMessage(body),
		}
	}

	var results searchResponse
	if err := json.NewDecoder(httpResponse.Body).Decode(&results); err != nil {
		return nil, http.StatusBadGateway, errors.New("invalid retrieval JSON")
	}
	return results.Hits, http.StatusOK, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = fmt.Sprintf("trace_%d", time.Now().UnixNano())
	}
	w.Header().Set("X-Request-ID", requestID)

	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST required")
		return
	}

	var request askRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	request.Question = strings.TrimSpace(request.Question)
	if request.Question == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "question must not be empty")
		return
	}
	if utf8.RuneCountInString(request.Question) > 2000 {
		writeError(w, http.StatusBadRequest, "invalid_request", "question must be at most 2000 characters")
		return
	}
	topK := 5
	if request.TopK != nil {
		topK = *request.TopK
	}
	if topK < 1 || topK > 50 {
		writeError(w, http.StatusBadRequest, "invalid_request", "top_k must be 1-50")
		return
	}

	retrievalStarted := time.Now()
	hits, statusCode, err := h.searchRetrieval(r.Context(), requestID, request.Question, request.Filters, topK)
	retrievalMS := time.Since(retrievalStarted).Milliseconds()
	if err != nil {
		var retErr *retrievalHTTPError
		if errors.As(err, &retErr) {
			if statusCode == http.StatusForbidden {
				writeError(w, http.StatusForbidden, "knowledge_base_forbidden", retErr.message)
			} else if statusCode >= 400 && statusCode < 500 {
				writeError(w, http.StatusBadRequest, "retrieval_rejected", retErr.message)
			} else {
				writeError(w, http.StatusBadGateway, "retrieval_error", retErr.message)
			}
			return
		}
		if statusCode == http.StatusInternalServerError {
			writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		} else if statusCode == http.StatusBadGateway && err.Error() == "invalid retrieval JSON" {
			writeError(w, http.StatusBadGateway, "retrieval_error", err.Error())
		} else {
			writeError(w, http.StatusBadGateway, "retrieval_unavailable", err.Error())
		}
		return
	}

	traceID := requestID
	if len(hits) == 0 {
		if h.llmEnabled {
			slog.Info("llm skipped", "reason", "no retrieved hits", "trace_id", traceID)
		}
		h.logAndRecordTrace(r.Context(), store.AgentTrace{
			TraceID:        traceID,
			Question:       request.Question,
			Outcome:        "abstain_no_hits",
			Status:         "insufficient_evidence",
			RetrievalMS:    retrievalMS,
			TotalMS:        time.Since(started).Milliseconds(),
			CitationsCount: 0,
		})
		writeJSON(w, http.StatusOK, answer{
			Answer:    abstainNoEvidence,
			Status:    "insufficient_evidence",
			Citations: []citation{},
			TraceID:   traceID,
		})
		return
	}

	verified := make([]searchHit, 0, len(hits))
	for _, hit := range hits {
		if verifyHit(hit) {
			verified = append(verified, hit)
		}
	}
	if len(verified) == 0 {
		if h.llmEnabled {
			slog.Info("llm skipped", "reason", "no verifiable evidence", "trace_id", traceID)
		}
		h.logAndRecordTrace(r.Context(), store.AgentTrace{
			TraceID:        traceID,
			Question:       request.Question,
			Outcome:        "abstain_unverified",
			Status:         "unverified",
			RetrievalMS:    retrievalMS,
			TotalMS:        time.Since(started).Milliseconds(),
			CitationsCount: 0,
		})
		writeJSON(w, http.StatusOK, answer{
			Answer:    abstainUnverified,
			Status:    "unverified",
			Citations: []citation{},
			TraceID:   traceID,
		})
		return
	}

	if calculated, handled := h.compareLodging(r.Context(), requestID, request.Question, verified); handled {
		calculated.TraceID = traceID
		h.logAndRecordTrace(r.Context(), store.AgentTrace{
			TraceID: traceID, Question: request.Question, Outcome: "policy_comparison",
			Status: calculated.Status, RetrievalMS: retrievalMS, TotalMS: time.Since(started).Milliseconds(),
			CitationsCount: len(calculated.Citations),
		})
		writeJSON(w, http.StatusOK, calculated)
		return
	}

	warning := extractiveWarning
	outcome := "extractive"
	fallbackReason := ""
	if h.llmEnabled {
		llmStarted := time.Now()
		generated, trace, err := h.answerWithLLM(r.Context(), requestID, request.Question, verified, request.Filters)
		llmMS := time.Since(llmStarted).Milliseconds()
		if err == nil {
			generated.TraceID = traceID
			h.logAndRecordTrace(r.Context(), store.AgentTrace{
				TraceID:          traceID,
				Question:         request.Question,
				Outcome:          trace.Outcome,
				Status:           generated.Status,
				Steps:            trace.Steps,
				Tools:            trace.Tools,
				PromptTokens:     trace.PromptTokens,
				CompletionTokens: trace.CompletionTokens,
				RetrievalMS:      retrievalMS,
				LLMMS:            llmMS,
				TotalMS:          time.Since(started).Milliseconds(),
				CitationsCount:   len(generated.Citations),
			})
			writeJSON(w, http.StatusOK, generated)
			return
		}
		fallbackReason = err.Error()
		outcome = "fallback"
		slog.Warn("llm answer rejected", "reason", err, "trace_id", traceID)
		warning = fallbackWarning
	}

	fallback := h.extractiveAnswer(request.Question, verified, warning)
	fallback.TraceID = traceID
	if fallback.Status != "ok" {
		outcome += "_insufficient"
	}
	h.logAndRecordTrace(r.Context(), store.AgentTrace{
		TraceID:        traceID,
		Question:       request.Question,
		Outcome:        outcome,
		Status:         fallback.Status,
		FallbackReason: fallbackReason,
		RetrievalMS:    retrievalMS,
		TotalMS:        time.Since(started).Milliseconds(),
		CitationsCount: len(fallback.Citations),
	})
	writeJSON(w, http.StatusOK, fallback)
}

func insufficientAnswer() answer {
	return answer{Answer: abstainByModel, Status: "insufficient_evidence", Citations: []citation{}}
}

func (h *Handler) citationsFor(items []evidenceItem) []citation {
	citations := make([]citation, 0, len(items))
	for _, item := range items {
		citations = append(citations, citation{
			DocumentID: item.DocumentID, Page: item.Page, LineStart: item.LineStart, LineEnd: item.LineEnd,
			Quote: truncateRunes(item.Text, 2000),
			URL:   h.buildCitationURL(item.DocumentID, item.SourceURL, item.Page, item.LineStart, item.LineEnd),
		})
	}
	return citations
}

func (h *Handler) extractiveAnswer(question string, hits []searchHit, warning string) answer {
	items := make([]evidenceItem, 0, len(hits))
	for _, hit := range hits {
		items = append(items, evidenceFromHit(hit))
	}
	if intent, typed := financialQuestion(question); typed {
		fact, ok := uniqueFinancialFact(financialFacts(items, intent, intent.year))
		if !ok {
			return insufficientAnswer()
		}
		if intent.prior != "" {
			percent, prior, ok := financialGrowth(items, intent, fact)
			if !ok {
				return insufficientAnswer()
			}
			selected := []evidenceItem{fact.evidence}
			if prior.evidence != fact.evidence {
				selected = append(selected, prior.evidence)
			}
			direction := "增长"
			if percent < 0 {
				direction = "下降"
			}
			return answer{
				Answer: fmt.Sprintf("%s%s年%s同比%s%.2f%%。", warning, intent.year, intent.metric[0], direction, math.Abs(percent)),
				Status: "ok", Citations: h.citationsFor(selected),
			}
		}
		label := fact.label
		if intent.unit != "" {
			label = intent.unit
		}
		origin, dest := measurementUnit(fact.label), measurementUnit(label)
		if origin.dimension != dest.dimension {
			return insufficientAnswer()
		}
		value := fact.value * origin.scale / dest.scale
		return answer{
			Answer: fmt.Sprintf("%s%s年%s为%s%s。", warning, intent.year, intent.metric[0],
				strconv.FormatFloat(value, 'f', -1, 64), label),
			Status: "ok", Citations: h.citationsFor([]evidenceItem{fact.evidence}),
		}
	}
	items = items[:min(3, len(items))]
	if missingRequestedSubjects(question, items) || (strings.Contains(question, "结合") && strings.Contains(question, "折合")) {
		return insufficientAnswer()
	}
	if strings.Contains(question, "比重") || strings.Contains(question, "比例") {
		hasRatio := false
		for _, value := range quantities(items[0].Text) {
			if measurementUnit(value.label).dimension == "percent" {
				hasRatio = true
				break
			}
		}
		if !hasRatio {
			return insufficientAnswer()
		}
	}
	return answer{Answer: warning + truncateRunes(items[0].Text, 2000), Status: "ok", Citations: h.citationsFor(items)}
}

func (h *Handler) logAndRecordTrace(ctx context.Context, trace store.AgentTrace) {
	slog.Info("ask trace",
		"trace_id", trace.TraceID,
		"outcome", trace.Outcome,
		"status", trace.Status,
		"fallback_reason", trace.FallbackReason,
		"retrieval_ms", trace.RetrievalMS,
		"llm_ms", trace.LLMMS,
		"total_ms", trace.TotalMS,
		"steps", trace.Steps,
		"tools", trace.Tools,
		"prompt_tokens", trace.PromptTokens,
		"completion_tokens", trace.CompletionTokens,
		"citations", trace.CitationsCount,
	)
	if h.traceRecorder == nil {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := h.traceRecorder.RecordAgentTrace(saveCtx, trace); err != nil {
		slog.Warn("record agent trace failed", "trace_id", trace.TraceID, "error", err)
	}
}

func verifyHit(hit searchHit) bool {
	quote := strings.TrimSpace(hit.AnchorText)
	if quote == "" || hit.Score <= 0 || len(hit.Channels) == 0 {
		return false
	}
	if hit.Locator.Page < 1 || hit.Anchor.LineStart < 1 || hit.Anchor.LineEnd < hit.Anchor.LineStart {
		return false
	}
	return true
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
