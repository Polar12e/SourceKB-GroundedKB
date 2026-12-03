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
	"regexp"
	"strconv"
	"strings"
)

const (
	extractiveWarning = "【当前为抽取式基线，尚未接入 LLM 生成】\n\n"
	fallbackWarning   = "【LLM 调用未通过校验，以下为抽取式回答】\n\n"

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

type chatRequest struct {
	Model       string           `json:"model"`
	Messages    []chatMessage    `json:"messages"`
	Tools       []toolDefinition `json:"tools,omitempty"`
	ToolChoice  string           `json:"tool_choice,omitempty"`
	Temperature float64          `json:"temperature"`
	MaxTokens   int              `json:"max_tokens"`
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
	Outcome          string
	Steps            int
	Tools            []string
	PromptTokens     int
	CompletionTokens int
}

var numberPattern = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`)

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
// conversion, or computed by deterministic calc tool calls.
func numberSupported(answerNumber, citedText string, toolNumbers []float64) bool {
	if strings.Contains(citedText, answerNumber) {
		return true
	}
	answerValue, ok := parseNumber(answerNumber)
	if !ok {
		return false
	}
	for _, toolValue := range toolNumbers {
		if roundedMatch(answerNumber, answerValue, toolValue) ||
			roundedMatch(answerNumber, answerValue, toolValue*100) {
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

func formatInitialEvidence(pool *evidencePool) string {
	var builder strings.Builder
	for _, id := range pool.order {
		item := pool.byID[id]
		fmt.Fprintf(&builder, "[%s] (%s, page %d, lines %d-%d)\n%s\n\n",
			item.ID, item.DocumentID, item.Page, item.LineStart, item.LineEnd, item.Text)
	}
	return builder.String()
}

func (h *Handler) answerWithLLM(ctx context.Context, requestID, question string, hits []searchHit) (answer, llmTrace, error) {
	if h.modelURL == "" {
		return answer{}, llmTrace{}, errors.New("model gateway URL is empty")
	}
	pool := newEvidencePool(hits)
	tools := agentToolSpecs()

	system := "You are a grounded enterprise knowledge-base assistant serving shareholder disclosures and internal policies. " +
		"Answer only from retrieved or read evidence and calc tool outputs. Do not add facts, numbers, years, or entities absent from cited evidence. " +
		"Use read_page if a chunk cuts off table headers, units, or policy exception clauses; use calc for arithmetic. " +
		"When ready to answer, return ONLY a JSON object with keys: answer (string), citations (array of exact evidence/chunk ids), " +
		"status (\"ok\", \"insufficient_evidence\", or \"conflicting_evidence\"). Do not include markdown fences."
	user := "Question:\n" + question + "\n\nInitial Evidence:\n" + formatInitialEvidence(pool) +
		"\nIf evidence is insufficient, return status=\"insufficient_evidence\" and empty citations."

	messages := []chatMessage{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}

	maxSteps := h.maxSteps
	if maxSteps < 1 {
		maxSteps = defaultMaxAgentSteps
	}

	var trace llmTrace
	var rawContent string
	for step := 1; step <= maxSteps; step++ {
		trace.Steps = step
		req := chatRequest{
			Model:       "deepseek-chat",
			Messages:    messages,
			Tools:       tools,
			ToolChoice:  "auto",
			Temperature: 0,
			MaxTokens:   1024,
		}
		chat, err := h.callChat(ctx, requestID, req)
		if err != nil {
			return answer{}, trace, err
		}
		trace.PromptTokens += chat.Usage.PromptTokens
		trace.CompletionTokens += chat.Usage.CompletionTokens

		msg := chat.Choices[0].Message
		if len(msg.ToolCalls) > 0 {
			if step == maxSteps {
				return answer{}, trace, errors.New("agent exceeded max tool steps")
			}
			messages = append(messages, chatMessage{
				Role:      "assistant",
				Content:   msg.Content,
				ToolCalls: msg.ToolCalls,
			})
			for _, tc := range msg.ToolCalls {
				result := h.executeTool(ctx, requestID, tc.Function.Name, tc.Function.Arguments, pool)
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
	trace.Tools = append([]string(nil), pool.toolsUsed...)

	raw := strings.TrimSpace(rawContent)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	var parsed llmAnswer
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &parsed); err != nil {
		return answer{}, trace, err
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
	if parsed.Status == "ok" && len(parsed.Citations) == 0 {
		return answer{}, trace, errors.New("model output is not a supported grounded answer")
	}

	chosen := make([]evidenceItem, 0, len(parsed.Citations))
	seen := map[string]bool{}
	for _, id := range parsed.Citations {
		if seen[id] {
			continue
		}
		item, ok := pool.byID[id]
		if !ok {
			return answer{}, trace, fmt.Errorf("model cited unknown chunk: %s", id)
		}
		seen[id] = true
		chosen = append(chosen, item)
	}
	if parsed.Status == "ok" && len(chosen) == 0 {
		return answer{}, trace, errors.New("model returned no known citations")
	}

	if len(chosen) > 0 {
		var citedBuilder strings.Builder
		for _, item := range chosen {
			citedBuilder.WriteByte('\n')
			citedBuilder.WriteString(item.Text)
		}
		citedText := citedBuilder.String()
		// Compare against both raw evidence and a year-folded copy so that
		// "2026年" in the answer is grounded by "二零二六年" in a PDF table header.
		groundedText := citedText + "\n" + foldChineseYears(citedText)
		for _, number := range numberPattern.FindAllString(parsed.Answer, -1) {
			if !numberSupported(number, groundedText, pool.toolNumbers) {
				return answer{}, trace, fmt.Errorf("answer number %q is not present in cited evidence", number)
			}
		}
	}

	citations := make([]citation, 0, 3)
	for _, item := range chosen {
		if len(citations) == 3 {
			break
		}
		citations = append(citations, citation{
			DocumentID: item.DocumentID,
			Page:       item.Page,
			LineStart:  item.LineStart,
			LineEnd:    item.LineEnd,
			Quote:      truncateRunes(item.Text, 2000),
			URL:        h.buildCitationURL(item.DocumentID, item.SourceURL, item.Page, item.LineStart, item.LineEnd),
		})
	}
	if citations == nil {
		citations = []citation{}
	}
	trace.Outcome = "llm_" + parsed.Status
	return answer{Answer: parsed.Answer, Status: parsed.Status, Citations: citations}, trace, nil
}
