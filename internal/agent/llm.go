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
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	extractiveWarning = "【当前为抽取式基线，尚未接入 LLM 生成】\n\n"
	fallbackWarning   = "回答未通过校验。以下引用仅供查阅，请核对原文。"

	// Abstention copy. These paths never reach the model, so they must not
	// borrow the "LLM not wired" banner: the refusal is a decision, not a gap.
	abstainNoEvidence = "【未检索到可引用的证据，已拒答】\n\n知识库中没有找到与该问题相关的原文，无法给出可溯源的答案。"
	abstainUnverified = "【证据未通过定位校验，已拒答】\n\n检索返回的片段页码或行号不合法，不予引用。"
	abstainByModel    = "【证据不足，已拒答】\n\n根据已检索到的证据，无法回答该问题。"
)

type toolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function toolCallFunction `json:"function"`
}

type chatMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content,omitempty"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type responseFormat struct {
	Type string `json:"type"`
}

var jsonObjectFormat = &responseFormat{Type: "json_object"}

type chatRequest struct {
	ResponseFormat *responseFormat  `json:"response_format,omitempty"`
	Model          string           `json:"model"`
	Messages       []chatMessage    `json:"messages"`
	Tools          []toolDefinition `json:"tools,omitempty"`
	ToolChoice     string           `json:"tool_choice,omitempty"`
	Temperature    float64          `json:"temperature"`
	MaxTokens      int              `json:"max_tokens"`
}

type chatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type chatResponse struct {
	Choices []struct {
		Message      chatMessage `json:"message"`
		FinishReason string      `json:"finish_reason"`
	} `json:"choices"`
	Usage chatUsage `json:"usage"`
}

type llmAnswer struct {
	Answer    string   `json:"answer"`
	Status    string   `json:"status"`
	Citations []string `json:"citations"`
}

type llmTrace struct {
	modelUnavailable bool
	initialCount     int
	evidence         []evidenceItem // request-local, never serialized or persisted
	Outcome          string
	Steps            int
	Tools            []string
	PromptTokens     int
	CompletionTokens int
}

var numberPattern = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`)

var readCiteMissingLRe = regexp.MustCompile(`^(?:read:)?([^:]+:p\d+:)(\d+-\d+)$`)

// lookupEvidenceID resolves exact chunk/read IDs, missing "read:" prefixes,
// and missing "l" line-range markers (e.g. read:doc:p9:1-62 -> read:doc:p9:l1-62)
// strictly against items already present in the request's authorized pool.
func lookupEvidenceID(byID map[string]evidenceItem, id string) (evidenceItem, bool) {
	if item, ok := byID[id]; ok {
		return item, true
	}
	if !strings.HasPrefix(id, "read:") {
		if item, ok := byID["read:"+id]; ok {
			return item, true
		}
	}
	if m := readCiteMissingLRe.FindStringSubmatch(id); m != nil {
		if item, ok := byID["read:"+m[1]+"l"+m[2]]; ok {
			return item, true
		}
	}
	return evidenceItem{}, false
}

// Chinese-numeral years appear verbatim in the PDF tables (二零二六年), while
// models naturally answer "2026年". Folding only four-character digit runs keeps
// magnitude numerals such as 一千三百 out of the folding.
var (
	chineseDigitByRune = map[rune]byte{
		'〇': '0', '零': '0', '○': '0',
		'一': '1', '二': '2', '三': '3', '四': '4', '五': '5',
		'六': '6', '七': '7', '八': '8', '九': '9',
	}
	chineseYearPattern = regexp.MustCompile(`[〇零○一二三四五六七八九]{4}`)
	chineseDatePattern = regexp.MustCompile(`([〇零○一二三四五六七八九十]{1,3})(月|日|號|号)`)
)

func foldChineseYears(text string) string {
	return chineseYearPattern.ReplaceAllStringFunc(text, func(run string) string {
		var folded strings.Builder
		folded.Grow(len(run))
		for _, r := range run {
			folded.WriteByte(chineseDigitByRune[r])
		}
		return folded.String()
	})
}

func parseChineseSmallInt(run string) (int, bool) {
	runes := []rune(run)
	if len(runes) == 0 || len(runes) > 3 {
		return 0, false
	}
	digit := func(r rune) (int, bool) {
		b, ok := chineseDigitByRune[r]
		if !ok {
			return 0, false
		}
		return int(b - '0'), true
	}
	tenIdx := -1
	for i, r := range runes {
		if r == '十' {
			tenIdx = i
			break
		}
	}
	if tenIdx == -1 {
		if len(runes) == 1 {
			return digit(runes[0])
		}
		return 0, false
	}
	tens := 1
	if tenIdx == 1 {
		d, ok := digit(runes[0])
		if !ok || d == 0 {
			return 0, false
		}
		tens = d
	} else if tenIdx > 1 {
		return 0, false
	}
	ones := 0
	if tenIdx+1 < len(runes) {
		if tenIdx+2 != len(runes) {
			return 0, false
		}
		d, ok := digit(runes[tenIdx+1])
		if !ok || d == 0 {
			return 0, false
		}
		ones = d
	}
	val := tens*10 + ones
	if val < 1 || val > 31 {
		return 0, false
	}
	return val, true
}

func foldChineseDates(text string) string {
	folded := foldChineseYears(text)
	return chineseDatePattern.ReplaceAllStringFunc(folded, func(match string) string {
		runes := []rune(match)
		val, ok := parseChineseSmallInt(string(runes[:len(runes)-1]))
		if !ok {
			return match
		}
		return fmt.Sprintf("%d%s", val, string(runes[len(runes)-1]))
	})
}

func parseNumber(raw string) (float64, bool) {
	value, err := strconv.ParseFloat(strings.ReplaceAll(raw, ",", ""), 64)
	return value, err == nil
}

func nearlyEqual(a, b float64) bool {
	scale := math.Max(math.Abs(a), math.Abs(b))
	return math.Abs(a-b) <= 1e-6*math.Max(scale, 1)
}

func roundedMatch(rawAnswer string, answerVal, toolVal float64) bool {
	if nearlyEqual(answerVal, toolVal) {
		return true
	}
	decimals := 0
	if dot := strings.IndexByte(rawAnswer, '.'); dot >= 0 {
		decimals = len(rawAnswer) - dot - 1
	}
	tolerance := 0.5*math.Pow10(-decimals) + 1e-9
	return math.Abs(answerVal-toolVal) <= tolerance
}

// numberSupported accepts numbers grounded verbatim, via ×100/÷100 unit
// conversion, financial scale conversions with compatible currencies, or
// computed by deterministic calc tool calls.
func numberSupported(answerNumber, citedText string, toolNumbers []float64) bool {
	return numberSupportedWithUnit(answerNumber, "", citedText, nil, toolNumbers)
}

func evidenceQuantitiesWithHeaders(items []evidenceItem) []quantity {
	var all []quantity
	for _, item := range items {
		var headerUnit string
		lines := strings.Split(foldChineseDates(foldTraditional(item.Text)), "\n")
		for _, raw := range lines {
			line := strings.TrimSpace(raw)
			if u := extractHeaderUnit(line); u != "" {
				headerUnit = u
			}
			for _, q := range quantities(line) {
				if q.label == "" && headerUnit != "" {
					q.label = headerUnit
				}
				all = append(all, q)
			}
		}
	}
	return all
}

func isFinancialScaleRatio(ratio float64) bool {
	for _, target := range []float64{1, 10, 100, 1000, 10000, 100000, 1000000, 100000000} {
		if nearlyEqual(ratio, target) || nearlyEqual(ratio, 1.0/target) {
			return true
		}
	}
	return false
}

func numberSupportedByToolValue(answerNumber, answerUnit string, toolValue float64) bool {
	answerValue, ok := parseNumber(answerNumber)
	if !ok {
		return false
	}
	if roundedMatch(answerNumber, answerValue, toolValue) ||
		roundedMatch(answerNumber, answerValue, math.Abs(toolValue)) ||
		roundedMatch(answerNumber, answerValue, toolValue*100) ||
		roundedMatch(answerNumber, answerValue, math.Abs(toolValue)*100) {
		return true
	}
	if answerUnit == "" || toolValue == 0 || answerValue == 0 {
		return false
	}
	ansUnit := measurementUnit(answerUnit)
	if ansUnit.dimension == "percent" || ansUnit.dimension == "percentage_point" {
		return roundedMatch(answerNumber, answerValue, math.Abs(toolValue)) ||
			roundedMatch(answerNumber, answerValue, math.Abs(toolValue)*100)
	}
	scales := scaleFactorsForDimension(ansUnit.dimension)
	if len(scales) == 0 {
		return false
	}
	absTool := math.Abs(toolValue)
	for _, srcScale := range scales {
		for _, dstScale := range scales {
			if srcScale == dstScale {
				continue
			}
			if scaleMatchWithBounds(answerNumber, answerValue, absTool*srcScale/dstScale) {
				return true
			}
		}
	}
	return false
}

func numberSupportedWithUnit(answerNumber, answerUnit, citedText string, chosen []evidenceItem, toolNumbers []float64) bool {
	answerValue, ok := parseNumber(answerNumber)
	if !ok {
		return false
	}
	for _, toolValue := range toolNumbers {
		if numberSupportedByToolValue(answerNumber, answerUnit, toolValue) {
			return true
		}
	}
	for _, citedNumber := range numberPattern.FindAllString(citedText, -1) {
		citedValue, ok := parseNumber(citedNumber)
		if !ok {
			continue
		}
		if nearlyEqual(answerValue, citedValue) ||
			nearlyEqual(answerValue*100, citedValue) ||
			nearlyEqual(answerValue, citedValue*100) {
			return true
		}
	}
	if answerUnit != "" && len(chosen) > 0 {
		ansUnit := measurementUnit(answerUnit)
		for _, q := range evidenceQuantitiesWithHeaders(chosen) {
			if q.label == "" {
				continue
			}
			srcUnit := measurementUnit(q.label)
			if srcUnit.dimension != ansUnit.dimension || ansUnit.scale == 0 {
				continue
			}
			ratio := srcUnit.scale / ansUnit.scale
			if !isFinancialScaleRatio(ratio) {
				continue
			}
			if scaleMatchWithBounds(answerNumber, answerValue, math.Abs(q.value)*ratio) {
				return true
			}
		}
	}
	return false
}

func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func (h *Handler) callChat(ctx context.Context, requestID string, body chatRequest) (chatResponse, error) {
	// The agent uses one model gateway account. Do not keep sending every
	// planning and generation request while that account is out of credit.
	if time.Now().UnixMilli() < h.modelResumeAt.Load() {
		return chatResponse{}, errors.New("model gateway 402: payment required (cooldown)")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return chatResponse{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, h.modelURL+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return chatResponse{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", requestID)
	response, err := h.modelClient.Do(request)
	if err != nil {
		return chatResponse{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusPaymentRequired {
		h.modelResumeAt.Store(time.Now().Add(time.Minute).UnixMilli())
		return chatResponse{}, errors.New("model gateway 402: payment required")
	}
	if response.StatusCode != http.StatusOK {
		rawBody, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		return chatResponse{}, fmt.Errorf("model gateway %d: %s", response.StatusCode, strings.TrimSpace(string(rawBody)))
	}
	var chat chatResponse
	if err := json.NewDecoder(response.Body).Decode(&chat); err != nil {
		return chatResponse{}, err
	}
	if len(chat.Choices) == 0 {
		return chatResponse{}, errors.New("model returned no choices")
	}
	return chat, nil
}

// Some compatible gateways omit finish_reason. An explicit reason must match the turn.
func (chat chatResponse) message(allowTools bool) (chatMessage, error) {
	choice := chat.Choices[0] // callChat checks that a choice exists.
	expected := "stop"
	if len(choice.Message.ToolCalls) != 0 {
		if !allowTools {
			return chatMessage{}, errors.New("unexpected tool calls on a JSON-only turn")
		}
		expected = "tool_calls"
	}
	if choice.FinishReason != "" && choice.FinishReason != expected {
		return chatMessage{}, fmt.Errorf("unexpected model finish reason: %q", choice.FinishReason)
	}
	return choice.Message, nil
}

func parseAnswer(raw string) (llmAnswer, error) {
	var parsed llmAnswer
	err := json.Unmarshal([]byte(stripJSONFences(raw)), &parsed)
	return parsed, err
}

func formatInitialEvidence(pool *evidencePool) string {
	if len(pool.order) == 0 {
		return "(No verified chunks retrieved during initial search. Use list_documents, search_knowledge_base, or read_page to explore accessible documents before answering or declaring insufficient_evidence.)\n"
	}
	var builder strings.Builder
	for _, id := range pool.order {
		item := pool.byID[id]
		fmt.Fprintf(&builder, "[%s] (%s, page %d, lines %d-%d)\n%s\n\n",
			item.ID, item.DocumentID, item.Page, item.LineStart, item.LineEnd, item.Text)
	}
	return builder.String()
}

type agentRunInput struct {
	question        string
	hits            []searchHit
	filters         map[string]string
	catalog         []documentSummary
	hasCatalog      bool
	plan            intakePlan
	effectiveFilter map[string]string
	topK            int
}

func (h *Handler) answerWithLLM(ctx context.Context, requestID string, input agentRunInput) (answer, llmTrace, error) {
	if h.modelURL == "" {
		return answer{}, llmTrace{}, errors.New("model gateway URL is empty")
	}
	pool := newEvidencePool(input.hits, max(input.topK, 10))
	if input.hasCatalog {
		pool.setAllowedDocuments(input.catalog)
	}
	tools := agentToolSpecs()

	system := "You are a grounded enterprise knowledge-base assistant serving shareholder disclosures and internal policies. " +
		"Answer only from retrieved or read evidence and calc tool outputs. Do not add facts, numbers, years, or entities absent from cited evidence. " +
		"Report exact numbers and units as printed in the cited evidence (or invoke calc for any arithmetic or unit conversion). " +
		"Use list_documents to inspect available documents/versions, search_knowledge_base to run rewritten or targeted queries, " +
		"read_page to inspect pages (table of contents, full tables, units, adjacent pages via end_page, or policy exception clauses) of any accessible document, and calc for arithmetic. " +
		"When ready to answer, return ONLY a JSON object with keys: answer (string), citations (array including EVERY exact chunk_id or read:... evidence_id verbatim whose numbers appear in answer or calc expressions), " +
		"status (\"ok\", \"insufficient_evidence\", or \"conflicting_evidence\"). Do not include markdown fences."

	var userBuilder strings.Builder
	userBuilder.WriteString("Question:\n")
	userBuilder.WriteString(input.question)
	if strings.Contains(input.question, "股息") {
		userBuilder.WriteString("\nUse the dividend fiscal period, not the approval or payment date. If that period is missing, return insufficient_evidence.")
	}
	if planSummary := formatIntakePlan(input.plan, input.effectiveFilter); planSummary != "" {
		userBuilder.WriteString("\n\nIntake Plan:\n")
		userBuilder.WriteString(planSummary)
	}
	if input.hasCatalog {
		userBuilder.WriteString("\n\nAccessible Documents:\n")
		userBuilder.WriteString(formatCatalogSummary(input.catalog, 30))
	}
	userBuilder.WriteString("\n\nInitial Evidence:\n")
	userBuilder.WriteString(formatInitialEvidence(pool))
	userBuilder.WriteString("\nOnly return status=\"insufficient_evidence\" with empty citations after verifying via search or document exploration that no supporting evidence exists.")

	messages := []chatMessage{
		{Role: "system", Content: system},
		{Role: "user", Content: userBuilder.String()},
	}

	maxSteps := h.maxSteps
	if maxSteps < 1 {
		maxSteps = defaultMaxAgentSteps
	}

	trace := llmTrace{initialCount: len(pool.order)}
	// Keep verified evidence on every exit, including truncated turns and invalid citations.
	call := func(req chatRequest) (chatMessage, error) {
		chat, err := h.callChat(ctx, requestID, req)
		trace.Tools = append([]string(nil), pool.toolsUsed...)
		trace.evidence = pool.items()
		if err != nil {
			trace.modelUnavailable = true
			return chatMessage{}, err
		}
		trace.PromptTokens += chat.Usage.PromptTokens
		trace.CompletionTokens += chat.Usage.CompletionTokens
		return chat.message(len(req.Tools) > 0)
	}
	var rawContent string
	for step := 1; step <= maxSteps; step++ {
		trace.Steps = step
		isFinalStep := step == maxSteps
		reqTools := tools
		toolChoice := "auto"
		stepMessages := messages
		if isFinalStep {
			reqTools = nil
			toolChoice = ""
			if step > 1 {
				stepMessages = append(append([]chatMessage(nil), messages...), chatMessage{
					Role:    "user",
					Content: "Final step reached. Tool calls are disabled for this turn. Return ONLY the final JSON object (or status=\"insufficient_evidence\") from the evidence and calc tool outputs already gathered.",
				})
			}
		}
		req := chatRequest{
			Model:       h.modelName(),
			Messages:    stepMessages,
			Tools:       reqTools,
			ToolChoice:  toolChoice,
			Temperature: 0,
			MaxTokens:   h.answerMaxTokens(),
		}
		msg, err := call(req)
		if err != nil {
			return answer{}, trace, err
		}
		if len(msg.ToolCalls) > 0 {
			messages = append(messages, chatMessage{
				Role:      "assistant",
				Content:   msg.Content,
				ToolCalls: msg.ToolCalls,
			})
			for _, tc := range msg.ToolCalls {
				result := h.executeTool(ctx, requestID, tc.Function.Name, tc.Function.Arguments, pool, input.filters)
				messages = append(messages, chatMessage{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    result,
				})
			}
			continue
		}
		rawContent = msg.Content
		break
	}
	parsed, err := parseAnswer(rawContent)
	if err != nil {
		// One lightweight JSON-mode repair when the model responded with prose instead of JSON.
		repairMessages := append(append([]chatMessage(nil), messages...),
			chatMessage{Role: "assistant", Content: rawContent},
			chatMessage{Role: "user", Content: "Your previous reply was not valid JSON. Return ONLY a JSON object with keys: answer (string), citations (array of exact chunk_id or read:... IDs), status (\"ok\", \"insufficient_evidence\", or \"conflicting_evidence\")."},
		)
		trace.Steps++
		msg, err := call(chatRequest{Model: h.modelName(), MaxTokens: h.answerMaxTokens(), Messages: repairMessages, ResponseFormat: jsonObjectFormat})
		if err != nil {
			return answer{}, trace, err
		}
		parsed, err = parseAnswer(msg.Content)
		if err != nil {
			return answer{}, trace, err
		}
	}
	if parsed.Status == "insufficient_evidence" {
		trace.Outcome = "llm_insufficient"
		return answer{
			Answer:    abstainByModel,
			Status:    "insufficient_evidence",
			Citations: []citation{},
		}, trace, nil
	}
	if parsed.Status != "ok" && parsed.Status != "conflicting_evidence" {
		return answer{}, trace, errors.New("model output has unsupported status")
	}
	if strings.TrimSpace(parsed.Answer) == "" {
		return answer{}, trace, errors.New("model output answer is empty")
	}
	chosen := make([]evidenceItem, 0, len(parsed.Citations))
	for _, id := range parsed.Citations {
		item, ok := lookupEvidenceID(pool.byID, id)
		if !ok {
			return answer{}, trace, fmt.Errorf("model cited unknown chunk: %s", id)
		}
		chosen = append(chosen, item)
	}
	chosen = uniqueSources(chosen)
	if len(chosen) == 0 {
		return answer{}, trace, errors.New("model returned no known citations")
	}
	if parsed.Status == "conflicting_evidence" && len(chosen) < 2 {
		return answer{}, trace, errors.New("conflict requires two distinct sources")
	}
	if parsed.Status == "ok" && mismatchedDividendPeriod(input.question, chosen) {
		trace.Outcome = "period_mismatch"
		return insufficientAnswer(), trace, nil
	}
	if missingRequestedSubjects(input.question, chosen) {
		return answer{}, trace, errors.New("missing cited evidence for one or more requested subjects")
	}
	if parsed.Status == "ok" {
		if checked, outcome := h.checkAnnualDraft(requestID, input, parsed.Answer, chosen); outcome != "" {
			trace.Outcome = outcome
			return checked, trace, nil
		}
	}
	if parsed.Status == "ok" && (h.factMode == "shadow" || h.factMode == "enforce") && contradictoryEquation(parsed.Answer) {
		slog.Info("fact equation", "trace_id", requestID, "mode", h.factMode, "decision", "contradiction")
		if h.factMode == "enforce" {
			return answer{}, trace, errors.New("answer contains inconsistent arithmetic")
		}
	}
	resolvedCalcs := resolveGroundedCalculations(pool.calculations, chosen, pool.items())
	toolNumbers := make([]float64, 0, len(resolvedCalcs))
	var poolCalcs []resolvedCalc
	for _, rc := range resolvedCalcs {
		if len(rc.extra) == 0 {
			toolNumbers = append(toolNumbers, rc.value)
		} else {
			poolCalcs = append(poolCalcs, rc)
		}
	}

	financial, typed := financialQuestion(input.question)
	if typed && parsed.Status == "ok" {
		if err := validateFinancialAnswerWithTools(financial, parsed.Answer, chosen, toolNumbers); err != nil {
			return answer{}, trace, err
		}
	} else if len(chosen) > 0 {
		matches := numberPattern.FindAllStringIndex(parsed.Answer, -1)
		// Activate pool-backed calc operands only when their computed result is actually used in the answer.
		for _, rc := range poolCalcs {
			used := false
			for _, loc := range matches {
				number := parsed.Answer[loc[0]:loc[1]]
				unitLabel := extractUnitLabel(strings.TrimSpace(parsed.Answer[loc[1]:]))
				if numberSupportedByToolValue(number, unitLabel, rc.value) {
					used = true
					break
				}
			}
			if !used {
				continue
			}
			toolNumbers = append(toolNumbers, rc.value)
			chosen = append(chosen, rc.extra...)
		}

		chosen = uniqueSources(chosen)
		var citedBuilder strings.Builder
		for _, item := range chosen {
			citedBuilder.WriteByte('\n')
			citedBuilder.WriteString(item.Text)
		}
		citedText := citedBuilder.String()
		// Compare against raw evidence, Traditional->Simplified folding, and Chinese numeral dates.
		groundedText := citedText + "\n" + foldChineseDates(foldTraditional(citedText))
		for _, loc := range matches {
			number := parsed.Answer[loc[0]:loc[1]]
			unitLabel := extractUnitLabel(strings.TrimSpace(parsed.Answer[loc[1]:]))
			if !numberSupportedWithUnit(number, unitLabel, groundedText, chosen, toolNumbers) {
				return answer{}, trace, fmt.Errorf("answer number %q is not present in cited evidence", number)
			}
		}
	}

	trace.Outcome = "llm_" + parsed.Status
	return answer{Answer: parsed.Answer, Status: parsed.Status, Citations: h.citationsFor(chosen)}, trace, nil
}
