package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"grounded-kb.local/internal/platform/kbscope"
)

type evidenceItem struct {
	ID         string
	DocumentID string
	Page       int
	LineStart  int
	LineEnd    int
	Text       string
	Title      string
	SourceURL  string
}

type evidencePool struct {
	byID          map[string]evidenceItem
	order         []string
	allowedDocs   map[string]bool
	catalogLoaded bool
	calculations  []calculation
	toolsUsed     []string
}

func newEvidencePool(initial []searchHit, limit int) *evidencePool {
	if limit <= 0 {
		limit = 10
	}
	pool := &evidencePool{
		byID:        make(map[string]evidenceItem, len(initial)),
		allowedDocs: make(map[string]bool),
	}
	for index, hit := range initial {
		if index >= limit {
			break
		}
		pool.addHit(hit)
	}
	return pool
}

func (p *evidencePool) items() []evidenceItem {
	out := make([]evidenceItem, 0, len(p.order))
	for _, id := range p.order {
		if item, ok := p.byID[id]; ok {
			out = append(out, item)
		}
	}
	return out
}

func (p *evidencePool) setAllowedDocuments(docs []documentSummary) {
	p.catalogLoaded = true
	if p.allowedDocs == nil {
		p.allowedDocs = make(map[string]bool, len(docs))
	}
	for _, doc := range docs {
		if doc.DocumentID != "" {
			p.allowedDocs[doc.DocumentID] = true
		}
	}
}

func (p *evidencePool) allowDocument(documentID string) {
	if documentID == "" {
		return
	}
	if p.allowedDocs == nil {
		p.allowedDocs = make(map[string]bool)
	}
	p.allowedDocs[documentID] = true
}

func (p *evidencePool) addHit(hit searchHit) {
	if hit.ChunkID == "" {
		return
	}
	item := evidenceFromHit(hit)
	if _, exists := p.byID[item.ID]; !exists {
		p.order = append(p.order, item.ID)
	}
	p.byID[item.ID] = item
	p.allowDocument(hit.DocumentID)
}

func evidenceFromHit(hit searchHit) evidenceItem {
	return evidenceItem{
		ID:         hit.ChunkID,
		DocumentID: hit.DocumentID,
		Page:       hit.Locator.Page,
		LineStart:  hit.Anchor.LineStart,
		LineEnd:    hit.Anchor.LineEnd,
		Text:       strings.TrimSpace(hit.AnchorText),
		SourceURL:  hit.SourceURL,
	}
}

func (p *evidencePool) addRead(resp readResponse) string {
	id := fmt.Sprintf("read:%s:p%d:l%d-%d", resp.DocumentID, resp.Page, resp.LineStart, resp.LineEnd)
	item := evidenceItem{
		ID:         id,
		DocumentID: resp.DocumentID,
		Page:       resp.Page,
		LineStart:  resp.LineStart,
		LineEnd:    resp.LineEnd,
		Text:       strings.TrimSpace(resp.Text),
		Title:      resp.Title,
		SourceURL:  resp.SourceURL,
	}
	if _, exists := p.byID[id]; !exists {
		p.order = append(p.order, id)
	}
	p.byID[id] = item
	p.allowDocument(resp.DocumentID)
	return id
}

func (p *evidencePool) hasDocument(documentID string) bool {
	for _, evidence := range p.byID {
		if evidence.DocumentID == documentID {
			return true
		}
	}
	return false
}

func (p *evidencePool) isDocumentAllowed(documentID string, filters map[string]string) bool {
	if !hasNonEmptyFilter(filters) {
		return true
	}
	return p.allowedDocs[documentID] || p.hasDocument(documentID)
}

type readRequest struct {
	DocumentID string `json:"document_id"`
	Page       int    `json:"page"`
	LineStart  *int   `json:"line_start,omitempty"`
	LineEnd    *int   `json:"line_end,omitempty"`
}

type toolReadArgs struct {
	DocumentID string `json:"document_id"`
	Page       int    `json:"page"`
	EndPage    *int   `json:"end_page,omitempty"`
	LineStart  *int   `json:"line_start,omitempty"`
	LineEnd    *int   `json:"line_end,omitempty"`
}

type readResponse struct {
	DocumentID      string `json:"document_id"`
	Page            int    `json:"page"`
	LineStart       int    `json:"line_start"`
	LineEnd         int    `json:"line_end"`
	TotalLines      int    `json:"total_lines"`
	Text            string `json:"text"`
	NumberedText    string `json:"numbered_text"`
	Title           string `json:"title,omitempty"`
	Category        string `json:"category,omitempty"`
	Visibility      string `json:"visibility,omitempty"`
	LifecycleStatus string `json:"lifecycle_status,omitempty"`
	SourceURL       string `json:"source_url,omitempty"`
}

type toolDefinition struct {
	Type     string             `json:"type"`
	Function toolFunctionSchema `json:"function"`
}

type toolFunctionSchema struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

func agentToolSpecs() []toolDefinition {
	return []toolDefinition{
		{
			Type: "function",
			Function: toolFunctionSchema{
				Name:        "list_documents",
				Description: "List documents accessible within the current request filters (document_id, title, company, year, doc_type, category, visibility, lifecycle_status, page_count). Use this to discover documents or verify available versions.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"filters": map[string]any{
							"type":                 "object",
							"additionalProperties": map[string]any{"type": "string"},
							"description":          "Optional metadata filters to narrow the list (company, year, doc_type, category, visibility, lifecycle_status, document_id).",
						},
					},
				},
			},
		},
		{
			Type: "function",
			Function: toolFunctionSchema{
				Name:        "search_knowledge_base",
				Description: "Search within the user's document filters and return chunks with chunk_id, page, and line range. Tool filters can narrow the search.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query":   map[string]any{"type": "string", "description": "Search query keywords or phrase"},
						"top_k":   map[string]any{"type": "integer", "description": "Number of chunks to return (1-10)"},
						"filters": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
					},
					"required": []string{"query"},
				},
			},
		},
		{
			Type: "function",
			Function: toolFunctionSchema{
				Name:        "read_page",
				Description: "Read a page, line range, or short contiguous page range (end_page, up to 5 pages) of an accessible document to inspect table of contents, table headers, units, or surrounding clauses.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"document_id": map[string]any{"type": "string"},
						"page":        map[string]any{"type": "integer"},
						"end_page":    map[string]any{"type": "integer", "description": "Optional inclusive end page (capped at page + 4)."},
						"line_start":  map[string]any{"type": "integer"},
						"line_end":    map[string]any{"type": "integer"},
					},
					"required": []string{"document_id", "page"},
				},
			},
		},
		{
			Type: "function",
			Function: toolFunctionSchema{
				Name:        "calc",
				Description: "Evaluate arithmetic (+, -, *, /, parentheses, commas, %) and unit conversions using values from the evidence. Cite every source needed to reproduce the calculation.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"expression": map[string]any{"type": "string", "description": "Arithmetic or unit-conversion expression, e.g. (130115 - 120000) / 120000 * 100 or (204785 - 184504) / 100"},
					},
					"required": []string{"expression"},
				},
			},
		},
	}
}

func readPagePayload(evidenceID string, pageResp readResponse) map[string]any {
	return map[string]any{
		"evidence_id":      evidenceID,
		"document_id":      pageResp.DocumentID,
		"page":             pageResp.Page,
		"line_start":       pageResp.LineStart,
		"line_end":         pageResp.LineEnd,
		"total_lines":      pageResp.TotalLines,
		"title":            pageResp.Title,
		"category":         pageResp.Category,
		"visibility":       pageResp.Visibility,
		"lifecycle_status": pageResp.LifecycleStatus,
		"text":             pageResp.Text,
	}
}

func (h *Handler) readRetrievalPage(ctx context.Context, requestID string, req readRequest) (readResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return readResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, h.retrievalURL+"/read", bytes.NewReader(payload))
	if err != nil {
		return readResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Request-ID", requestID)
	kbscope.ForwardAuthorization(ctx, httpReq)

	resp, err := h.client.Do(httpReq)
	if err != nil {
		return readResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return readResponse{}, fmt.Errorf("read failed (%d): %s", resp.StatusCode, extractErrorMessage(body))
	}
	var parsed readResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return readResponse{}, err
	}
	return parsed, nil
}

func (h *Handler) executeTool(ctx context.Context, requestID, name, rawArgs string, pool *evidencePool, filters map[string]string) string {
	pool.toolsUsed = append(pool.toolsUsed, name)
	switch name {
	case "list_documents":
		var args struct {
			Filters map[string]string `json:"filters"`
		}
		if strings.TrimSpace(rawArgs) != "" {
			if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
				return mustJSON(map[string]string{"error": "invalid list_documents arguments"})
			}
		}
		scoped := mergeScopedFilters(args.Filters, filters)
		docs, supported, _, err := h.listRetrievalDocuments(ctx, requestID, scoped)
		if err != nil {
			return mustJSON(map[string]string{"error": err.Error()})
		}
		if !supported {
			return mustJSON(map[string]string{"error": "document catalog endpoint unavailable"})
		}
		for _, doc := range docs {
			pool.allowDocument(doc.DocumentID)
		}
		const maxListDocs = 50
		truncated := len(docs) > maxListDocs
		shown := docs
		if truncated {
			shown = docs[:maxListDocs]
		}
		return mustJSON(map[string]any{
			"documents": shown,
			"total":     len(docs),
			"truncated": truncated,
		})

	case "search_knowledge_base":
		var args struct {
			Query   string            `json:"query"`
			Filters map[string]string `json:"filters"`
			TopK    int               `json:"top_k"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || strings.TrimSpace(args.Query) == "" {
			return mustJSON(map[string]string{"error": "invalid search arguments: non-empty query required"})
		}
		topK := args.TopK
		if topK < 1 || topK > 10 {
			topK = 5
		}
		scoped := mergeScopedFilters(args.Filters, filters)
		hits, _, err := h.searchRetrieval(ctx, requestID, strings.TrimSpace(args.Query), scoped, topK)
		if err != nil {
			return mustJSON(map[string]string{"error": err.Error()})
		}
		compact := make([]map[string]any, 0, len(hits))
		for _, hit := range hits {
			if !verifyHit(hit) {
				continue
			}
			pool.addHit(hit)
			compact = append(compact, map[string]any{
				"chunk_id":    hit.ChunkID,
				"document_id": hit.DocumentID,
				"page":        hit.Locator.Page,
				"line_start":  hit.Anchor.LineStart,
				"line_end":    hit.Anchor.LineEnd,
				"section":     hit.Locator.Section,
				"text":        strings.TrimSpace(hit.AnchorText),
			})
		}
		return mustJSON(map[string]any{"hits": compact})

	case "read_page":
		var args toolReadArgs
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || strings.TrimSpace(args.DocumentID) == "" || args.Page < 1 {
			return mustJSON(map[string]string{"error": "invalid read_page arguments: document_id and page >= 1 required"})
		}
		if args.EndPage != nil && *args.EndPage < args.Page {
			return mustJSON(map[string]string{"error": "invalid read_page arguments: end_page must be >= page"})
		}
		args.DocumentID = strings.TrimSpace(args.DocumentID)
		if !pool.isDocumentAllowed(args.DocumentID, filters) {
			return mustJSON(map[string]string{"error": "document is not accessible within the request filters; list_documents or search for this document within the request filters before reading it"})
		}
		if args.EndPage == nil || *args.EndPage <= args.Page {
			pageResp, err := h.readRetrievalPage(ctx, requestID, readRequest{
				DocumentID: args.DocumentID,
				Page:       args.Page,
				LineStart:  args.LineStart,
				LineEnd:    args.LineEnd,
			})
			if err != nil {
				return mustJSON(map[string]string{"error": err.Error()})
			}
			evidenceID := pool.addRead(pageResp)
			return mustJSON(readPagePayload(evidenceID, pageResp))
		}

		lastPage := min(*args.EndPage, args.Page+4)
		pagesOut := make([]map[string]any, 0, lastPage-args.Page+1)
		for p := args.Page; p <= lastPage; p++ {
			pageResp, err := h.readRetrievalPage(ctx, requestID, readRequest{
				DocumentID: args.DocumentID,
				Page:       p,
			})
			if err != nil {
				if p == args.Page {
					return mustJSON(map[string]string{"error": err.Error()})
				}
				break
			}
			evidenceID := pool.addRead(pageResp)
			pagesOut = append(pagesOut, readPagePayload(evidenceID, pageResp))
		}
		return mustJSON(map[string]any{
			"document_id": args.DocumentID,
			"pages":       pagesOut,
		})

	case "calc":
		var args struct {
			Expression string `json:"expression"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || strings.TrimSpace(args.Expression) == "" {
			return mustJSON(map[string]string{"error": "invalid calc arguments: expression required"})
		}
		result, err := evaluateCalculation(args.Expression)
		if err != nil {
			return mustJSON(map[string]string{"error": err.Error()})
		}
		pool.calculations = append(pool.calculations, result)
		return mustJSON(map[string]any{
			"expression": args.Expression,
			"value":      strconv.FormatFloat(result.value, 'f', -1, 64),
		})

	default:
		return mustJSON(map[string]string{"error": "unknown tool: " + name})
	}
}

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `{"error":"marshal tool result"}`
	}
	return string(encoded)
}

// evalExpression evaluates basic arithmetic expressions (+, -, *, /, parentheses,
// commas in numbers, and % suffixes) without external dependencies.
func evalExpression(expr string) (float64, error) {
	result, err := evaluateCalculation(expr)
	return result.value, err
}

type calculation struct {
	value       float64
	operands    []float64
	operandRaws []string
}

func evaluateCalculation(expr string) (calculation, error) {
	p := exprParser{src: expr}
	val, err := p.parseExpr()
	if err != nil {
		return calculation{}, err
	}
	p.skipSpace()
	if p.pos < len(p.src) {
		return calculation{}, fmt.Errorf("unexpected token %q", p.src[p.pos:])
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return calculation{}, errors.New("arithmetic result is not finite")
	}
	return calculation{value: val, operands: p.operands, operandRaws: p.operandRaws}, nil
}

type exprParser struct {
	src         string
	pos         int
	operands    []float64
	operandRaws []string
}

func (p *exprParser) skipSpace() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *exprParser) parseExpr() (float64, error) {
	left, err := p.parseTerm()
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) {
			return left, nil
		}
		op := p.src[p.pos]
		if op != '+' && op != '-' {
			return left, nil
		}
		p.pos++
		right, err := p.parseTerm()
		if err != nil {
			return 0, err
		}
		if op == '+' {
			left += right
		} else {
			left -= right
		}
	}
}

func (p *exprParser) parseTerm() (float64, error) {
	left, err := p.parseFactor(false)
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) {
			return left, nil
		}
		op := p.src[p.pos]
		if op != '*' && op != '/' {
			return left, nil
		}
		p.pos++
		right, err := p.parseFactor(true)
		if err != nil {
			return 0, err
		}
		if op == '*' {
			left *= right
		} else {
			if right == 0 {
				return 0, errors.New("division by zero")
			}
			left /= right
		}
	}
}

func isUnitScaleConstant(val float64) bool {
	for _, scale := range []float64{10, 100, 1000, 10000, 100000, 1000000, 100000000} {
		if nearlyEqual(val, scale) || nearlyEqual(val, 1.0/scale) {
			return true
		}
	}
	return false
}

func (p *exprParser) parseFactor(afterMulDiv bool) (float64, error) {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0, errors.New("unexpected end of expression")
	}
	switch p.src[p.pos] {
	case '+':
		p.pos++
		return p.parseFactor(false)
	case '-':
		p.pos++
		val, err := p.parseFactor(false)
		return -val, err
	case '(':
		p.pos++
		val, err := p.parseExpr()
		if err != nil {
			return 0, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return 0, errors.New("missing closing parenthesis")
		}
		p.pos++
		return val, nil
	}

	start := p.pos
	hasDigit := false
	hasDot := false
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch >= '0' && ch <= '9' {
			hasDigit = true
			p.pos++
		} else if ch == ',' {
			p.pos++
		} else if ch == '.' && !hasDot {
			hasDot = true
			p.pos++
		} else {
			break
		}
	}
	if !hasDigit {
		return 0, fmt.Errorf("expected number at %q", p.src[start:])
	}
	clean := strings.ReplaceAll(p.src[start:p.pos], ",", "")
	val, err := strconv.ParseFloat(clean, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q: %w", p.src[start:p.pos], err)
	}
	p.skipSpace()
	isPct := false
	if p.pos < len(p.src) && p.src[p.pos] == '%' {
		p.pos++
		val /= 100
		isPct = true
	}
	// Power-of-10 scale multipliers/divisors (e.g. * 100 for %, / 100000 or * 0.00001 for 千元->亿元)
	// convert units rather than introducing external factual quantities.
	if isPct || !afterMulDiv || !isUnitScaleConstant(val) {
		p.operands = append(p.operands, val)
		p.operandRaws = append(p.operandRaws, clean)
	}
	return val, nil
}

func uniqueSources(items []evidenceItem) []evidenceItem {
	type sourceRange struct {
		document         string
		page, start, end int
	}
	seen := make(map[sourceRange]bool, len(items))
	out := items[:0]
	for _, item := range items {
		key := sourceRange{item.DocumentID, item.Page, item.LineStart, item.LineEnd}
		if !seen[key] {
			seen[key] = true
			out = append(out, item)
		}
	}
	return out
}
