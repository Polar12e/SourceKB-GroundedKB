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
	byID         map[string]evidenceItem
	order        []string
	calculations []calculation
	toolsUsed    []string
}

func newEvidencePool(initial []searchHit) *evidencePool {
	pool := &evidencePool{
		byID: make(map[string]evidenceItem, len(initial)),
	}
	for index, hit := range initial {
		if index >= 5 {
			break
		}
		pool.addHit(hit)
	}
	return pool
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

type readRequest struct {
	DocumentID string `json:"document_id"`
	Page       int    `json:"page"`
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
				Description: "Read a page or line range in a retrieved document when a chunk omits table headers, units, or policy exception clauses.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"document_id": map[string]any{"type": "string"},
						"page":        map[string]any{"type": "integer"},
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
				Description: "Evaluate arithmetic (+, -, *, /, parentheses, commas, %) using values from the evidence. Cite every source needed to reproduce the calculation.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"expression": map[string]any{"type": "string", "description": "Arithmetic expression, e.g. (130115 - 120000) / 120000 * 100"},
					},
					"required": []string{"expression"},
				},
			},
		},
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
		if args.Filters == nil {
			args.Filters = make(map[string]string, len(filters))
		}
		for key, value := range filters {
			if strings.TrimSpace(value) != "" {
				args.Filters[key] = value
			}
		}
		hits, _, err := h.searchRetrieval(ctx, requestID, strings.TrimSpace(args.Query), args.Filters, topK)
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
		var args readRequest
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || strings.TrimSpace(args.DocumentID) == "" || args.Page < 1 {
			return mustJSON(map[string]string{"error": "invalid read_page arguments: document_id and page >= 1 required"})
		}
		args.DocumentID = strings.TrimSpace(args.DocumentID)
		if len(filters) > 0 && !pool.hasDocument(args.DocumentID) {
			for _, value := range filters {
				if strings.TrimSpace(value) != "" {
					return mustJSON(map[string]string{"error": "search for this document within the request filters before reading it"})
				}
			}
		}
		pageResp, err := h.readRetrievalPage(ctx, requestID, args)
		if err != nil {
			return mustJSON(map[string]string{"error": err.Error()})
		}
		evidenceID := pool.addRead(pageResp)
		return mustJSON(map[string]any{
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
	value    float64
	operands []float64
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
	return calculation{value: val, operands: p.operands}, nil
}

type exprParser struct {
	src      string
	pos      int
	operands []float64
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
	left, err := p.parseFactor()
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
		right, err := p.parseFactor()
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

func (p *exprParser) parseFactor() (float64, error) {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0, errors.New("unexpected end of expression")
	}
	switch p.src[p.pos] {
	case '+':
		p.pos++
		return p.parseFactor()
	case '-':
		p.pos++
		val, err := p.parseFactor()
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
	if p.pos < len(p.src) && p.src[p.pos] == '%' {
		p.pos++
		val /= 100
	}
	// A final multiplication by 100 scales a ratio into a percentage.
	if val != 100 || p.pos != len(p.src) || !strings.HasSuffix(strings.TrimSpace(p.src[:start]), "*") {
		p.operands = append(p.operands, val)
	}
	return val, nil
}
