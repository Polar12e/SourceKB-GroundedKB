package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func recoveryDoc() documentSummary {
	return documentSummary{DocumentID: "report", Company: "TEST", Title: "星河集团 2031 年年度报告", Year: 2031, DocType: "annual_report"}
}

func TestDisclosureGrammar(t *testing.T) {
	d := recoveryDoc()
	for _, tc := range []struct{ question, text, want string }{
		{"请问星河集团2031年营业成本为多少？", strings.NewReplacer("2025", "2031", "2024", "2030").Replace(incomeFixture), "810千元"},
		{"2031年研发投入金额是多少人民币？", "报告期内，研发总投入达人民币18.75亿元。", "18.75亿元"},
		{"2031年研发投入金额是多少人民币？", "报告期内，研发总投入达人民币18..75亿元。", ""},
		{"2031年研发投入金额是多少人民币？", "报告期内，研发总投入达人民币18.75亿美元。", ""},
		{"2031年境内与境外会计师事务所报酬分别为多少万元？", "境内会计师事务所报酬（万元） 195\n其他条目\n境外会计师事务所报酬（万元） 134", "134万元"},
		{"2031年境内和境外会计师事务所报酬分别是多少万元？", "境内会计师事务所报酬（万元）195\n其他条目\n境外会计师事务所报酬（千元）134", ""},
		{"2030年营业成本为何重述，影响多少？", "公司执行了解释19号，质保费自销售费用重分类至营业成本：\n2030年度\n销售费用（千元） -2,000\n营业成本（千元）2,000", "增加2000千元"},
		{"2030年营业成本为何重述，影响多少？", "公司执行了解释19号，质保费自销售费用重分类至营业成本：\n2030年度\n销售费用（千元） -2,000\n营业成本（千元）1,000", ""},
		{"2031年与2030年的整体毛利率分别是多少？", "毛利及毛利率\n说明。毛利率由截至2030年12月31日止年度的25.0%下降至截至2031年12月31日止年度的21.4%。", "2031年整体毛利率为21.4%"},
		{"2031年与2030年的整体毛利率分别是多少？", "分部。毛利率由截至2030年12月31日止年度的25.0%下降至截至2031年12月31日止年度的21.4%。", ""},
		{"2031年末的流动比率和速动比率分别是多少？", "项目 本报告期末 上年末\n流动比率 130% 124%\n速动比率 85% 90%", "速动比率为85%"},
		{"2031年汽车交付量及同比增长率是多少？", "汽车交付量由截至2030年12月31日止年度的100辆增加20%至截至2031年12月31日止年度的120辆。", "120辆"},
		{"2031年第三季自由现金流和资本开支付款分别为多少亿元？", "二零三一年第三季的自由現金流為人民幣39億元，扣除資本\n開支付款人民幣25億元。", "25亿元"},
		{"2031年第三季自由现金流和资本开支付款分别为多少亿元？", "二零三一年第二季的自由現金流為人民幣39億元，扣除資本\n開支付款人民幣25億元。", ""},
	} {
		p, ok := planDisclosure(tc.question, d)
		if !ok {
			t.Errorf("missing plan for %s", tc.question)
			continue
		}
		result := p.extract(tc.text)
		if tc.want == "" && len(result) > 0 || tc.want != "" && (len(result) != 1 || !strings.Contains(result[0], tc.want)) {
			t.Errorf("%s: %v, want %s", tc.question, result, tc.want)
		}
	}
	for _, question := range []string{"另一集团2031年营业成本是多少？", "2030年营业成本是多少？", "2031年营业成本是多少美元？", "2031年母公司营业成本是多少？", "2031年营业成本是多少，为什么上涨？", "2031年上半年营业成本是多少？"} {
		if _, ok := planDisclosure(question, d); ok {
			t.Errorf("unsupported question accepted %s", question)
		}
	}
}

func TestRecoveryScopeAndConflict(t *testing.T) {
	doc := recoveryDoc()
	in := agentRunInput{question: "2031年研发投入是多少？", catalog: []documentSummary{doc}, hasCatalog: true}
	src := evidenceFromHit(groundingHit("报告期内，研发总投入达人民币18.75亿元。"))
	other := src
	other.Text = "报告期内，研发总投入达人民币10亿元。"
	other.Page = 2
	h := &Handler{factMode: "enforce"}
	recover := func(input agentRunInput, items ...evidenceItem) string {
		_, out := h.recoverDisclosure(t.Context(), "test", input, &llmTrace{evidence: items})
		return out
	}
	if recover(in, src, other) != "fact_conflict" {
		t.Fatal("ignored conflict")
	}
	other.DocumentID = "other"
	if recover(in, other) != "" || recover(in, src, other) != "fact_recovered" {
		t.Fatal("document scope")
	}
	in.catalog = append(in.catalog, doc)
	if recover(in, src) != "" {
		t.Fatal("ambiguous scope")
	}
	in.catalog = in.catalog[:1]
	in.filters = map[string]string{"company": "other"}
	if recover(in, src) != "" {
		t.Fatal("ignored caller")
	}
	in.filters = nil
	for _, mode := range []string{"off", "shadow"} {
		h.factMode = mode
		if recover(in, src) != "" {
			t.Fatal("non-enforcing mode changed response")
		}
	}
}

func TestRecoveryHeaderRead(t *testing.T) {
	row := "负债合计 900 780 125 96"
	input := agentRunInput{question: "2031年末负债合计是多少？", catalog: []documentSummary{recoveryDoc()}, hasCatalog: true}
	for _, suffix := range []string{row, "负债合计 1800 780 125 96"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/read" {
				t.Error(r.URL.Path)
			}
			_ = json.NewEncoder(w).Encode(readResponse{DocumentID: "report", Page: 2, LineStart: 1, LineEnd: 4,
				Text: "金额单位为人民币千元\n项目 2031年 2030年 2031年 2030年\n合并 合并 公司 公司\n" + suffix})
		}))
		h, _ := NewHandler(server.URL)
		h.factMode = "enforce"
		tr := llmTrace{evidence: []evidenceItem{{DocumentID: "report", Page: 2, LineStart: 4, LineEnd: 4, Text: row}}}
		got, out := h.recoverDisclosure(t.Context(), "test", input, &tr)
		server.Close()
		if len(tr.Tools) != 1 {
			t.Fatalf("unexpected extra reads %v", tr.Tools)
		}
		if suffix == row {
			if out != "fact_recovered" || !strings.Contains(got.Answer, "900千元") || got.Citations[0].LineStart != 1 || got.Citations[0].LineEnd != 4 {
				t.Fatalf("%+v", got)
			}
		} else if out != "" {
			t.Fatal("changed anchor accepted")
		}
	}
}

func TestRecoveryScopedSearch(t *testing.T) {
	d := recoveryDoc()
	d.DocType = "interim_report"
	input := agentRunInput{question: "2031年上半年研发开支及同比增长率分别是多少？", filters: map[string]string{"company": "TEST", "knowledge_base_id": "a"}, catalog: []documentSummary{d}, hasCatalog: true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request askRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/search" || request.Filters["company"] != "TEST" || request.Filters["document_id"] != "report" || request.Filters["knowledge_base_id"] != "a" {
			t.Errorf("unscoped: %+v", request)
		}
		hit := groundingHit("研发开支\n研發支由2030年上半年的人民100億元增加15.5%至2031年上半年的人民115.5億元。")
		_ = json.NewEncoder(w).Encode(searchResponse{Hits: []searchHit{hit}})
	}))
	defer server.Close()
	h, _ := NewHandler(server.URL)
	h.factMode = "enforce"
	tr := llmTrace{evidence: []evidenceItem{evidenceFromHit(groundingHit("概要"))}}
	got, out := h.recoverDisclosure(t.Context(), "test", input, &tr)
	if out != "fact_recovered" || len(tr.Tools) != 1 || !strings.Contains(got.Answer, "115.5亿元，同比增长15.5%") {
		t.Fatalf("%+v %s", got, out)
	}
}

// When a grounded draft is rejected, evidence from a
// follow-up search can be the only complete source for the replacement.
func TestAskRecoversToolEvidence(t *testing.T) {
	first := groundingHit("报告期内，研发投入增长。")
	second := groundingHit("报告期内，研发总投入达人民币18.75亿元。")
	second.ChunkID = "report:p2:c0"
	second.Locator.Page = 2
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/documents/list" {
			_ = json.NewEncoder(w).Encode(listDocumentsResponse{Documents: []documentSummary{recoveryDoc()}})
			return
		}
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		hit := first
		if req.Query == "补查" {
			hit = second
		}
		_ = json.NewEncoder(w).Encode(searchResponse{Hits: []searchHit{hit}})
	}))
	defer retrieval.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		msg := chatMessage{Role: "assistant"}
		switch {
		case len(req.Tools) == 0:
			msg.Content = mustJSON(intakePlan{Intent: "lookup", Queries: []string{"首次"}})
		case len(req.Messages) == 2:
			msg.ToolCalls = []chatToolCall{{ID: "s", Type: "function", Function: toolCallFunction{Name: "search_knowledge_base", Arguments: `{"query":"补查"}`}}}
		default:
			msg.Content = mustJSON(llmAnswer{Answer: "研发投入为9876亿元。", Status: "ok", Citations: []string{second.ChunkID}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	defer model.Close()
	for _, mode := range []string{"off", "shadow", "enforce"} {
		h, _ := NewHandlerWithLLM(retrieval.URL, model.URL, true)
		h.factMode = mode
		rec := &fakeTraceRecorder{}
		h.WithTraceRecorder(rec)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"2031年研发投入是多少？","filters":{"company":"TEST"}}`)))
		var got answer
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if w.Header().Get("X-Model-Status") != "available" {
			t.Fatal(w.Header())
		}
		if len(rec.traces) != 1 || rec.traces[0].FallbackReason == "" || strings.Contains(got.Answer, "9876") {
			t.Fatalf("trace or rejected draft: %+v", got)
		}
		if mode == "enforce" {
			if rec.traces[0].Outcome != "fact_recovered" || len(got.Citations) != 1 || got.Citations[0].Page != 2 || !strings.Contains(got.Answer, "18.75亿元") {
				t.Fatalf("%+v", got)
			}
		} else if !strings.HasPrefix(got.Answer, fallbackWarning) {
			t.Fatalf("changed baseline %s", mode)
		}
	}
}

func TestGatewayPaymentRecovery(t *testing.T) {
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "payment required", http.StatusPaymentRequired)
			return
		}
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer model.Close()
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/documents/list" {
			_ = json.NewEncoder(w).Encode(listDocumentsResponse{Documents: []documentSummary{recoveryDoc()}})
			return
		}
		_ = json.NewEncoder(w).Encode(searchResponse{Hits: []searchHit{groundingHit("报告期内，研发总投入达人民币18.75亿元。")}})
	}))
	defer retrieval.Close()
	h, _ := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	rec := &fakeTraceRecorder{}
	h.WithTraceRecorder(rec)
	for i, mode := range []string{"enforce", "off", "shadow"} {
		h.factMode = mode
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"2031年研发投入是多少？","filters":{"company":"TEST"}}`)))
		var got answer
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if w.Header().Get("X-Model-Status") != "unavailable" {
			t.Fatal(w.Header())
		}
		if len(rec.traces) != i+1 || !strings.Contains(rec.traces[i].FallbackReason, "402") || calls.Load() != 1 {
			t.Fatalf("unexpected gateway calls or traces %d %+v", calls.Load(), rec.traces)
		}
		if mode == "enforce" {
			if got.Status != "ok" || !strings.Contains(got.Answer, "18.75亿元") || len(got.Citations) != 1 || rec.traces[i].Outcome != "fact_recovered" {
				t.Fatalf("%+v", got)
			}
		} else if !strings.HasPrefix(got.Answer, fallbackWarning) {
			t.Fatalf("baseline changed: %+v", got)
		}
	}
	h.modelResumeAt.Store(1)
	for range 2 {
		if _, err := h.callChat(t.Context(), "test", chatRequest{}); err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("unexpected response %v", err)
		}
	}
	if calls.Load() != 3 {
		t.Fatal("gateway did not resume")
	}
}

func TestRecoveryAnnualWithoutDraft(t *testing.T) {
	h := &Handler{factMode: "enforce"}
	d := recoveryDoc()
	d.Year = 2025
	d.Title = "星河集团 2025 年年度报告"
	in := agentRunInput{question: "2025年毛利率是多少？", catalog: []documentSummary{d}, hasCatalog: true, filters: map[string]string{"document_id": d.DocumentID}}
	tr := llmTrace{evidence: []evidenceItem{evidenceFromHit(groundingHit(incomeFixture))}}
	got, decision := h.recoverDisclosure(t.Context(), "no-draft", in, &tr)
	if decision != "fact_recovered" || !strings.Contains(got.Answer, "32.50%") {
		t.Fatalf("%s %+v", decision, got)
	}
	in.filters["document_id"] = "different"
	if _, decision = h.recoverDisclosure(t.Context(), "no-draft", in, &tr); decision != "" {
		t.Fatal("ignored scope")
	}
}
