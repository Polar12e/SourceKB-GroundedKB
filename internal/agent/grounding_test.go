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
	return askWithFactMode(t, askRequest{Question: question}, hits, candidate, expression, "off")
}

func askWithFactMode(t *testing.T, req askRequest, hits []searchHit, candidate, expression, mode string) answer {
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
		if len(request.Tools) == 0 {
			msg.Content = mustJSON(intakePlan{Intent: "lookup", Queries: []string{req.Question}})
		} else if expression != "" && len(request.Messages) == 2 {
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
	if err := handler.SetFactMode(mode); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/ask",
		strings.NewReader(mustJSON(req))))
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
		{"horizontal table with parenthesized header", "2024年营业收入是多少？",
			"2024年度合并及公司利润表\n(除特别注明外，金额单位为人民币千元)\n项目 附注 2024 年度 2023 年度\n其中：营业收入\n四(49)\n十八(3) 407,149,600 372,037,280",
			"2024年营业收入为407,149,600千元。", "407,149,600千元"},
		{"traditional and ocr subjects", "小米集团2025年互联网服务业务收入和毛利率分别是多少？",
			"2025年，互聨網服業务收入人民374億元，毛利率為76.5%。",
			"2025年互联网服务业务收入为374亿元，毛利率为76.5%。", "374亿元"},
		{"yuan conversion from qianyuan statement", "2024年营业成本是多少？",
			"(除特别注明外，金额单位为人民币千元)\n2024 年度 2023 年度\n减：营业成本 四(49) (299,584,935) (276,409,404)",
			"2024年营业成本为2,995.85亿元。", "2,995.85亿元"},
		{"chinese month day folding", "截至2025年12月31日腾讯控股现金净额是多少亿元？",
			"於二零二五年十二月三十一日，本集團的現金淨額為人民幣1,071 億元。",
			"截至2025年12月31日，腾讯控股现金净额为1,071亿元。", "1,071亿元"},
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

func TestCalcScaleDivisorAndReadPrefixResolution(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[{"document_id":"doc","page_count":1}]}`))
		case "/search":
			_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p1:c0","document_id":"doc","text":"w","anchor_text":"（人民幣百萬元）\n收入 204,785 184,504","locator":{"page":1,"line_start":1,"line_end":2},"anchor":{"line_start":1,"line_end":2},"channels":["expanded"],"score":2.5,"matched_terms":["收入"]}]}`))
		case "/read":
			_, _ = w.Write([]byte(`{"document_id":"doc","page":1,"line_start":1,"line_end":2,"total_lines":2,"text":"（人民幣百萬元）\n收入 204,785 184,504","numbered_text":"1: （人民幣百萬元）\n2: 收入 204,785 184,504"}`))
		}
	}))
	defer retrieval.Close()

	step := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"comparison\",\"queries\":[\"收入\"]}"}}]}`))
			return
		}
		step++
		if step == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"r1","type":"function","function":{"name":"read_page","arguments":"{\"document_id\":\"doc\",\"page\":1}"}},{"id":"c1","type":"function","function":{"name":"calc","arguments":"{\"expression\":\"(204785 - 184504) / 100\"}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		// Cite without the "read:" prefix to verify prefix-tolerant resolution.
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"收入差额为202.81亿元。\",\"citations\":[\"doc:p1:l1-2\"],\"status\":\"ok\"}"}}]}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 5)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"收入高出多少亿元？"}`)))
	var got answer
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body)
	}
	if got.Status != "ok" || !strings.Contains(got.Answer, "202.81") || len(got.Citations) != 1 {
		t.Fatalf("expected grounded calc scale & read prefix answer, got %+v", got)
	}
}

func TestCalcCrossUnitAndCountConversions(t *testing.T) {
	t.Run("thousand dollars to hundred million dollars", func(t *testing.T) {
		ev := "（以千美元計值）\n2024年收入 8,029,921\n2023年收入 6,321,560"
		got := askWithGroundingFixture(
			t,
			"2024年收入比2023年多多少亿美元？",
			[]searchHit{groundingHit(ev)},
			"2024年收入比2023年多1,708,361千美元（即17.08亿美元）。",
			"8029921 - 6321560",
		)
		if got.Status != "ok" || !strings.Contains(got.Answer, "17.08") {
			t.Fatalf("expected grounded cross-scale USD calc, got %+v", got)
		}
	})

	t.Run("wafers count unit conversion and decimal scale multiplier", func(t *testing.T) {
		ev := "2024年末月产能为947,625片，2023年末月产能为805,500片。"
		got := askWithGroundingFixture(
			t,
			"2024年末月产能增加了多少万片？",
			[]searchHit{groundingHit(ev)},
			"2024年末月产能比2023年末增加了14.21万片。",
			"(947625 - 805500) * 0.0001",
		)
		if got.Status != "ok" || !strings.Contains(got.Answer, "14.21") {
			t.Fatalf("expected grounded count-unit calc, got %+v", got)
		}
	})

	t.Run("cross-scale calc operands from header units", func(t *testing.T) {
		ev := "人民千元\n2025年经调整净利润 39,166,303\n（人民百萬元）\n2025年上半年经调整净利润 21,506.3"
		got := askWithGroundingFixture(
			t,
			"2025年下半年经调整净利润是多少亿元？",
			[]searchHit{groundingHit(ev)},
			"2025年下半年经调整净利润为176.60亿元。",
			"39166303 - 21506300",
		)
		if got.Status != "ok" || !strings.Contains(got.Answer, "176.60") {
			t.Fatalf("expected cross-header calc operands to ground, got %+v", got)
		}
	})

	t.Run("nonzero scaled operand does not match zero", func(t *testing.T) {
		ev := "（万元）\n营业收入 42"
		got := askWithGroundingFixture(
			t,
			"营业收入高出多少亿元？",
			[]searchHit{groundingHit(ev)},
			"营业收入为0亿元。",
			"42 - 0",
		)
		if !strings.Contains(got.Answer, "未通过校验") {
			t.Fatalf("expected ungrounded zero operand to fall back, got %+v", got)
		}
	})
}

func TestChainedCalcAndPoolOperandCitationRecovery(t *testing.T) {
	hits := []searchHit{
		{
			ChunkID: "docA:p9:c0", DocumentID: "docA",
			Text: "2025年收入为人民币751,766百万元。", AnchorText: "2025年收入为人民币751,766百万元。",
			Locator: locator{Page: 9, LineStart: 1, LineEnd: 1}, Anchor: anchor{LineStart: 1, LineEnd: 1},
			Channels: []string{"expanded"}, Score: 2.0,
		},
		{
			ChunkID: "docB:p6:c0", DocumentID: "docB",
			Text: "2025年销售收入人民币673.23亿元。", AnchorText: "2025年销售收入人民币673.23亿元。",
			Locator: locator{Page: 6, LineStart: 1, LineEnd: 1}, Anchor: anchor{LineStart: 1, LineEnd: 1},
			Channels: []string{"expanded"}, Score: 1.9,
		},
	}
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[{"document_id":"docA","page_count":10},{"document_id":"docB","page_count":10}]}`))
		case "/search":
			_ = json.NewEncoder(w).Encode(searchResponse{Hits: hits})
		}
	}))
	defer retrieval.Close()

	step := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"comparison\",\"queries\":[\"收入\"]}"}}]}`))
			return
		}
		step++
		switch step {
		case 1:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"calc","arguments":"{\"expression\":\"751766 / 100 - 673.23\"}"}}]},"finish_reason":"tool_calls"}]}`))
		case 2:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c2","type":"function","function":{"name":"calc","arguments":"{\"expression\":\"6844.43 * 100\"}"}}]},"finish_reason":"tool_calls"}]}`))
		default:
			// Deliberately omit docA:p9:c0 from citations to verify pool operand recovery.
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"收入为751,766百万元，高出6,844.43亿元（684,443百万元）。\",\"citations\":[\"docB:p6:c0\"],\"status\":\"ok\"}"}}]}`))
		}
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 6)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"两家公司2025年收入差额是多少亿元？"}`)))
	var got answer
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body)
	}
	if got.Status != "ok" || !strings.Contains(got.Answer, "6,844.43") || len(got.Citations) != 2 {
		t.Fatalf("expected chained calc and recovered 2nd citation, got %+v", got)
	}
}
