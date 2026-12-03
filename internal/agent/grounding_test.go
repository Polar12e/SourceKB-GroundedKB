package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func groundingHit(text string) searchHit {
	return searchHit{
		ChunkID: "report:p1:c0", DocumentID: "report", Text: text, AnchorText: text,
		Locator:  locator{Page: 1, LineStart: 1, LineEnd: 1 + strings.Count(text, "\n")},
		Anchor:   anchor{LineStart: 1, LineEnd: 1 + strings.Count(text, "\n")},
		Channels: []string{"expanded"}, Score: 1,
	}
}

func askWithGroundingFixture(t *testing.T, question string, hits []searchHit, candidate, expression string) answer {
	t.Helper()
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(searchResponse{Hits: hits})
	}))
	t.Cleanup(retrieval.Close)

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request chatRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		msg := chatMessage{Role: "assistant", Content: mustJSON(llmAnswer{
			Answer: candidate, Status: "ok", Citations: []string{hits[0].ChunkID},
		})}
		if expression != "" && len(request.Messages) == 2 {
			msg.Content = ""
			msg.ToolCalls = []chatToolCall{{
				ID: "calc-test", Type: "function",
				Function: toolCallFunction{Name: "calc", Arguments: mustJSON(map[string]string{"expression": expression})},
			}}
		}
		response := chatResponse{}
		response.Choices = append(response.Choices, struct {
			Message      chatMessage `json:"message"`
			FinishReason string      `json:"finish_reason"`
		}{Message: msg})
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(model.Close)

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, candidate != "")
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/ask",
		strings.NewReader(mustJSON(askRequest{Question: question}))))
	var got answer
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil {
		t.Fatalf("unexpected HTTP response: %d %s", response.Code, response.Body)
	}
	return got
}

func TestAskGroundingRejectsUnsupportedClaims(t *testing.T) {
	cases := []struct {
		name, question, evidence, candidate, expression string
	}{
		{"wrong issuer", "甲公司2025年营业收入是多少？",
			"乙公司2025年营业收入为42万元。", "甲公司2025年营业收入为42万元。", ""},
		{"wrong period", "2025年营业收入是多少？",
			"2024年营业收入42万元\n2025年期末存货42万元", "2025年营业收入为42万元。", ""},
		{"wrong metric", "2025年营业收入是多少？",
			"2025年研发费用42万元。", "2025年营业收入为42万元。", ""},
		{"wrong currency", "2025年营业收入是多少美元？",
			"2025年营业收入42万元人民币。", "2025年营业收入为42万美元。", ""},
		{"missing operand", "2025年营业收入比2024年同比增长多少？",
			"2025年营业收入150,000千元。", "2025年营业收入同比增长50%。",
			"(150000-100000)/100000*100"},
		{"mixed issuers in comparison", "2025年营业收入同比增长多少？",
			"甲公司2025年营业收入150千元\n乙公司2024年营业收入100千元", "2025年营业收入同比增长50%。", ""},
		{"uncited calculator operand", "该指标的比重是多少？",
			"经审计资产总额为800万元。", "该指标的比重为25%。", "200 / 800 * 100"},
		{"irrelevant extractive hit", "员工出差携宠托运补贴和新能源汽车购置补贴上限分别是多少？",
			"员工出差一线城市住宿费限额为每晚500元。", "", ""},
		{"irrelevant fallback hit", "员工出差携宠托运补贴和新能源汽车购置补贴上限分别是多少？",
			"员工出差一线城市住宿费限额为每晚500元。", "员工出差携宠托运补贴上限为500元。", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := askWithGroundingFixture(t, tc.question, []searchHit{groundingHit(tc.evidence)}, tc.candidate, tc.expression)
			if got.Status != "insufficient_evidence" || len(got.Citations) != 0 {
				t.Fatalf("expected abstention without citations, got %+v", got)
			}
		})
	}
}

func TestAskGroundingKeepsSupportedClaims(t *testing.T) {
	cases := []struct {
		name, question, evidence, candidate, expected string
	}{
		{"explicit period", "2024年营业收入是多少？",
			"2025年报\n2024年营业收入42万元\n2025年营业收入77万元", "2024年营业收入为42万元。", "42万元"},
		{"explicit unit conversion", "2025年营业收入是多少万元？",
			"2025年营业收入42千元。", "2025年营业收入为4.2万元。", "4.2万元"},
		{"vertical table headers", "2025年营业总收入是多少千元？",
			"单位：千元\n2025 年度\n2024 年度\n一、营业总收入\n七、61\n67,323,192\n57,795,570",
			"2025年营业总收入为67,323,192千元。", "67,323,192千元"},
		{"large extractive table value", "2025年营业总收入是多少千元？",
			"单位：千元\n2025 年度\n2024 年度\n一、营业总收入\n七、61\n67,323,192\n57,795,570", "", "67323192千元"},
		{"grounded extractive comparison", "2025年营业收入同比增长多少？",
			"单位：千元\n2025年营业收入150,000\n2024年营业收入120,000", "", "25.00%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := askWithGroundingFixture(t, tc.question, []searchHit{groundingHit(tc.evidence)}, tc.candidate, "")
			if got.Status != "ok" || len(got.Citations) == 0 || !strings.Contains(got.Answer, tc.expected) {
				t.Fatalf("expected grounded %q answer, got %+v", tc.expected, got)
			}
		})
	}
}
