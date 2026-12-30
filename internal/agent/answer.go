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
	"sync/atomic"
	"time"
	"unicode/utf8"

	"grounded-kb.local/internal/platform/config"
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

const (
	defaultMaxAgentSteps   = 8
	defaultMaxAnswerTokens = 2048
	defaultModelName       = "deepseek-chat"
)

// TraceRecorder persists completed /ask execution telemetry when configured.
type TraceRecorder interface {
	RecordAgentTrace(ctx context.Context, trace store.AgentTrace) error
}

// Handler answers /ask by coordinating retrieval, optional multi-step LLM
// tool calls, and citation/evidence verification with deterministic fallback.
type Handler struct {
	index         *factIndex
	modelResumeAt atomic.Int64 // Unix milliseconds, shared by planning and generation
	factMode      string
	retrievalURL  string
	modelURL      string
	llmEnabled    bool
	maxSteps      int
	maxTokens     int
	model         string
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

// WithMaxTokens sets the per-turn completion token cap for LLM calls.
func (h *Handler) WithMaxTokens(maxTokens int) *Handler {
	if maxTokens > 0 {
		h.maxTokens = maxTokens
	}
	return h
}

// WithPublicBaseURL sets the external base URL (e.g. http://127.0.0.1:8080) prefixed onto citation links.
func (h *Handler) WithPublicBaseURL(baseURL string) *Handler {
	h.publicBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return h
}

func (h *Handler) modelName() string {
	if strings.TrimSpace(h.model) != "" {
		return h.model
	}
	return defaultModelName
}

func (h *Handler) answerMaxTokens() int {
	if h.maxTokens > 0 {
		return h.maxTokens
	}
	return defaultMaxAnswerTokens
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
		maxTokens:    defaultMaxAnswerTokens,
		model:        defaultModelName,
		client: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		modelClient: &http.Client{Timeout: time.Duration(config.EnvPositiveInt("LLM_TIMEOUT", 60)) * time.Second},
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

	traceID := requestID
	if h.llmEnabled {
		h.serveLLM(w, r, started, traceID, request, topK)
		return
	}
	w.Header().Set("X-Model-Status", "disabled")
	h.serveExtractive(w, r, started, traceID, request, topK)
}

func (h *Handler) writeRetrievalError(w http.ResponseWriter, statusCode int, err error) {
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
}

func (h *Handler) serveExtractive(w http.ResponseWriter, r *http.Request, started time.Time, traceID string, request askRequest, topK int) {
	retrievalStarted := time.Now()
	hits, statusCode, err := h.searchRetrieval(r.Context(), traceID, request.Question, request.Filters, topK)
	retrievalMS := time.Since(retrievalStarted).Milliseconds()
	if err != nil {
		h.writeRetrievalError(w, statusCode, err)
		return
	}

	if len(hits) == 0 {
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

	verified := filterVerifiedHits(hits)
	if len(verified) == 0 {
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

	if calculated, handled := h.compareLodging(r.Context(), traceID, request.Question, verified); handled {
		calculated.TraceID = traceID
		h.logAndRecordTrace(r.Context(), store.AgentTrace{
			TraceID: traceID, Question: request.Question, Outcome: "policy_comparison",
			Status: calculated.Status, RetrievalMS: retrievalMS, TotalMS: time.Since(started).Milliseconds(),
			CitationsCount: len(calculated.Citations),
		})
		writeJSON(w, http.StatusOK, calculated)
		return
	}

	items := make([]evidenceItem, 0, len(verified))
	for _, hit := range verified {
		items = append(items, evidenceFromHit(hit))
	}
	out := h.answerFromEvidence(request.Question, items, true)
	out.TraceID = traceID
	outcome := "extractive"
	if out.Status != "ok" {
		outcome += "_insufficient"
	}
	h.logAndRecordTrace(r.Context(), store.AgentTrace{
		TraceID:        traceID,
		Question:       request.Question,
		Outcome:        outcome,
		Status:         out.Status,
		RetrievalMS:    retrievalMS,
		TotalMS:        time.Since(started).Milliseconds(),
		CitationsCount: len(out.Citations),
	})
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) serveLLM(w http.ResponseWriter, r *http.Request, started time.Time, traceID string, request askRequest, topK int) {
	ctx := r.Context()

	catalogStarted := time.Now()
	catalog, hasCatalog, catalogStatus, err := h.listRetrievalDocuments(ctx, traceID, request.Filters)
	retrievalMS := time.Since(catalogStarted).Milliseconds()
	if err != nil {
		h.writeRetrievalError(w, catalogStatus, err)
		return
	}

	var facts factRequest
	if hasCatalog {
		facts = h.matchFacts(request.Question, request.Filters, catalog)
	}
	var options string
	if h.factMode == "enforce" {
		options = facts.prompt()
	}
	planStarted := time.Now()
	plan, planUsage, planErr := h.planIntake(ctx, traceID, request.Question, request.Filters, catalog, hasCatalog, options)
	llmMS := time.Since(planStarted).Milliseconds()
	if planErr != nil {
		slog.Warn("intake planning skipped", "reason", planErr, "trace_id", traceID)
	} else {
		slog.Info("intake plan",
			"trace_id", traceID,
			"intent", plan.Intent,
			"queries", plan.Queries,
			"inferred_filters", plan.Filters,
		)
	}

	factStart := time.Now()
	if out, outcome := h.executeFacts(ctx, traceID, facts, plan.Execution); outcome != "" {
		w.Header().Set("X-Model-Status", "available")
		w.Header().Set("X-Fact-Operation", facts.op)
		h.logAndRecordTrace(ctx, store.AgentTrace{
			TraceID: traceID, Question: request.Question, Outcome: outcome, Status: out.Status,
			Steps: 1, Tools: []string{"fact_" + facts.op, "read_page"}, PromptTokens: planUsage.PromptTokens,
			CompletionTokens: planUsage.CompletionTokens, RetrievalMS: retrievalMS + time.Since(factStart).Milliseconds(),
			LLMMS: llmMS, TotalMS: time.Since(started).Milliseconds(), CitationsCount: len(out.Citations),
		})
		writeJSON(w, http.StatusOK, out)
		return
	}
	retrievalMS += time.Since(factStart).Milliseconds()
	searchStarted := time.Now()
	hits, verified, effectiveFilters, searchStatus, err := h.executeIntakeRetrieval(
		ctx, traceID, request.Question, request.Filters, topK, catalog, hasCatalog, plan,
	)
	retrievalMS += time.Since(searchStarted).Milliseconds()
	if err != nil {
		h.writeRetrievalError(w, searchStatus, err)
		return
	}

	agentStarted := time.Now()
	input := agentRunInput{
		question:        request.Question,
		hits:            verified,
		filters:         request.Filters,
		catalog:         catalog,
		hasCatalog:      hasCatalog,
		plan:            plan,
		effectiveFilter: effectiveFilters,
		topK:            topK,
	}
	generated, trace, err := h.answerWithLLM(ctx, traceID, input)
	// Expose availability separately from answer correctness. Never forward
	// provider messages, billing information or the draft to clients.
	if trace.modelUnavailable {
		w.Header().Set("X-Model-Status", "unavailable")
	} else {
		w.Header().Set("X-Model-Status", "available")
	}
	llmMS += time.Since(agentStarted).Milliseconds()
	trace.PromptTokens += planUsage.PromptTokens
	trace.CompletionTokens += planUsage.CompletionTokens

	if err == nil {
		generated.TraceID = traceID
		h.logAndRecordTrace(ctx, store.AgentTrace{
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

	fallbackReason := err.Error()
	slog.Warn("llm answer rejected", "reason", err, "trace_id", traceID)

	recoveryStarted := time.Now()
	fallback, outcome := h.recoverDisclosure(ctx, traceID, input, &trace)
	retrievalMS += time.Since(recoveryStarted).Milliseconds()
	if outcome == "" {
		if calculated, handled := h.compareLodging(ctx, traceID, request.Question, verified); handled {
			fallback = calculated
			outcome = "fallback_policy_comparison"
		} else if len(trace.evidence) > 0 {
			fallback = h.rejectedDraftAnswer(request.Question, trace)
			switch fallback.Status {
			case "ok":
				outcome = "fallback_financial"
			case "insufficient_evidence":
				outcome = "fallback_insufficient"
			default:
				outcome = "fallback_error"
			}
		} else if len(hits) > 0 {
			fallback = answer{Answer: abstainUnverified, Status: "unverified", Citations: []citation{}}
			outcome = "fallback_unverified"
		} else {
			fallback = answer{Answer: abstainNoEvidence, Status: "insufficient_evidence", Citations: []citation{}}
			outcome = "fallback_insufficient"
		}
	}
	fallback.TraceID = traceID
	h.logAndRecordTrace(ctx, store.AgentTrace{
		TraceID:          traceID,
		Question:         request.Question,
		Outcome:          outcome,
		Status:           fallback.Status,
		FallbackReason:   fallbackReason,
		Steps:            trace.Steps,
		Tools:            trace.Tools,
		PromptTokens:     trace.PromptTokens,
		CompletionTokens: trace.CompletionTokens,
		RetrievalMS:      retrievalMS,
		LLMMS:            llmMS,
		TotalMS:          time.Since(started).Milliseconds(),
		CitationsCount:   len(fallback.Citations),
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

// Give verified tool reads priority over the initial hits. A rejected
// draft must never turn a raw passage into a successful answer.
func (h *Handler) rejectedDraftAnswer(question string, trace llmTrace) answer {
	items := trace.evidence
	if trace.initialCount == len(items) {
		return h.answerFromEvidence(question, uniqueSources(items), false)
	}
	items = uniqueSources(append(items[trace.initialCount:], items[:trace.initialCount]...))
	return h.referenceOnly(items)
}

func (h *Handler) referenceOnly(items []evidenceItem) answer {
	return answer{Answer: fallbackWarning, Status: "error", Citations: h.citationsFor(items[:min(3, len(items))])}
}

func (h *Handler) answerFromEvidence(question string, items []evidenceItem, allowExcerpt bool) answer {
	if len(items) == 0 || mismatchedDividendPeriod(question, items) {
		return insufficientAnswer()
	}
	var warning string
	if allowExcerpt {
		warning = extractiveWarning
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
	if !allowExcerpt {
		return h.referenceOnly(items)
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
