package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func syntheticIndex(t *testing.T, h *Handler) []documentSummary {
	t.Helper()
	idx := factIndex{Version: 1}
	var docs []documentSummary
	for _, y := range []int{2030, 2031} {
		doc := documentSummary{DocumentID: fmt.Sprintf("r%d", y), Title: fmt.Sprintf("星河集团 %d 年年度报告", y), Year: y, Company: "STAR", DocType: "annual_report"}
		docs = append(docs, doc)
		for metric, value := range map[string]string{"营业收入": "1200", "营业成本": "810", "总负债": "300", "总资产": "1000"} {
			if y == 2030 && metric == "营业收入" {
				value = "1000"
			}
			idx.Facts = append(idx.Facts, indexedFact{Doc: doc.DocumentID, Company: doc.Company, Year: y, Kind: doc.DocType,
				Period: fmt.Sprintf("%d年", y), Basis: "reported", Metric: metric, Value: value, Unit: "万元",
				Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(metric+value+"万元"))), Page: 1, Start: 1, End: 1})
		}
	}
	b, _ := json.Marshal(idx)
	path := filepath.Join(t.TempDir(), "index.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.LoadFactIndex(path); err != nil {
		t.Fatal(err)
	}
	return docs
}

func TestFinancialPlans(t *testing.T) {
	h := &Handler{factMode: "enforce"}
	docs := syntheticIndex(t, h)
	for _, tc := range []struct{ q, op, want string }{
		{"星河集团2031年营业收入是多少亿元？", "lookup", "0.12亿元"},
		{"星河集团2031年毛利率是多少？", "margin", "32.50%"},
		{"2031年营业收入同比增长率是多少？", "growth", "20.00%"},
		{"2031年资产负债率是多少？", "debt_ratio", "30.00%"},
		{"2031年和2030年毛利率相差多少个百分点？", "margin_delta", "13.50个百分点"},
		{"2031年营业收入比2030年多多少万元？", "difference", "200万元"},
		{"2031年和2030年营业收入合计多少万元？", "sum", "2200万元"},
		{"2031年营业收入和营业成本分别是多少？", "list", "810万元"},
		{"2031年母公司营业收入是多少？", "", ""},
		{"2031年新能源业务营业收入是多少？", "", ""},
		{"2031年营业收入是多少美元？", "", ""},
		{"外部集团2031年营业收入是多少？", "", ""},
		{"2031年营业收入比2030年营业成本高出多少？", "", ""},
		{"2031年营业收入是多少？为什么？", "", ""},
	} {
		r := h.matchFacts(tc.q, nil, docs)
		if r.op != tc.op || !strings.Contains(r.calculate(), tc.want) {
			t.Errorf("%s: %s %s", tc.q, r.op, r.calculate())
		}
	}
	if h.matchFacts("2031年营业收入", map[string]string{"company": "OTHER"}, docs).op != "" {
		t.Fatal("cross-scope")
	}
	f := h.index.Facts[0]
	f.Value = "123"
	h.index.Facts = append(h.index.Facts, f)
	if !h.matchFacts(f.Period+f.Metric, nil, docs).conflict {
		t.Fatal("did not detect conflict")
	}
	if ratio(new(big.Rat), new(big.Rat)) != nil {
		t.Fatal("zero denominator")
	}
}

func TestFinancialExecutionThroughAsk(t *testing.T) {
	var docs []documentSummary
	var stale atomic.Bool
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			json.NewEncoder(w).Encode(listDocumentsResponse{Documents: docs})
		case "/read":
			var req readRequest
			json.NewDecoder(r.Body).Decode(&req)
			v := "1200"
			if req.DocumentID == "r2030" {
				v = "1000"
			}
			if stale.Load() {
				v = "999"
			}
			json.NewEncoder(w).Encode(readResponse{DocumentID: req.DocumentID, Page: 1, LineStart: 1, LineEnd: 1, Text: "营业收入" + v + "万元"})
		default:
			json.NewEncoder(w).Encode(searchResponse{})
		}
	}))
	defer retrieval.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		json.NewDecoder(r.Body).Decode(&req)
		text := mustJSON(llmAnswer{Status: "insufficient_evidence"})
		if strings.Contains(req.Messages[0].Content, "Task Intake") {
			if !strings.Contains(req.Messages[0].Content, "execution") || strings.Contains(mustJSON(req.Messages), "1200万元") {
				t.Error("bad planner prompt")
			}
			text = `{"intent":"comparison","execution":{"op":"difference","inputs":[1,2]}}`
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", Content: text}}}})
	}))
	defer model.Close()
	h, _ := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	h.factMode = "enforce"
	docs = syntheticIndex(t, h)
	q := "2031年营业收入比2030年多多少万元？"
	r := h.matchFacts(q, nil, docs)
	for _, bad := range []factPlan{{"difference", []int{2, 1}}, {"sum", []int{1, 2}}, {"difference", []int{1, 1}}, {"lookup", []int{99}}} {
		if _, out := h.executeFacts(t.Context(), "test", r, &bad); out != "" {
			t.Fatal(bad)
		}
	}
	for _, changed := range []bool{false, true} {
		stale.Store(changed)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/ask", strings.NewReader(mustJSON(askRequest{Question: q}))))
		var got answer
		json.Unmarshal(w.Body.Bytes(), &got)
		if !changed && (w.Header().Get("X-Fact-Operation") != "difference" || len(got.Citations) != 2 || !strings.Contains(got.Answer, "200万元")) {
			t.Fatal(w.Body.String())
		}
		if changed && (got.Status == "ok" || w.Header().Get("X-Fact-Operation") != "") {
			t.Fatal("stale source accepted")
		}
	}
}

func TestFinancialScopeCurrencyAndPeriod(t *testing.T) {
	h := &Handler{factMode: "enforce"}
	docs := syntheticIndex(t, h)
	for _, q := range []string{"2031年末营业收入是多少？", "2031年营业收入比2029年同比增长率是多少？", "2031年重述后营业收入是多少？"} {
		if h.matchFacts(q, nil, docs).op != "" {
			t.Errorf("unsafe plan %s", q)
		}
	}
	for i := range h.index.Facts {
		if h.index.Facts[i].Year == 2030 {
			h.index.Facts[i].Unit = "美元"
		}
	}
	for _, q := range []string{"2030年营业收入是多少人民币？", "2031年营业收入比2030年高出多少？"} {
		if h.matchFacts(q, nil, docs).op != "" {
			t.Errorf("currency mismatch %s", q)
		}
	}
	h.factMode = "off"
	if h.matchFacts("2031年营业收入是多少？", nil, docs).op != "" {
		t.Fatal("off mode proposed a plan")
	}
}

func TestFinancialSecondHalfAndExactArithmetic(t *testing.T) {
	h := &Handler{factMode: "enforce"}
	docs := syntheticIndex(t, h)
	annual := indexedFact{Doc: "r2031", Kind: "annual_report", Metric: "经调整净利润", Year: 2031, Period: "2031年", Company: "STAR", Unit: "百万元", Value: "1920.8", Basis: "reported"}
	half := annual
	half.Doc = "interim"
	half.Kind = "interim_report"
	half.Period = "2031年上半年"
	half.Value = "9.12"
	half.Unit = "亿元"
	h.index.Facts = append(h.index.Facts, annual, half)
	docs = append(docs, documentSummary{DocumentID: half.Doc, Title: "星河集团 2031 年中期报告", Company: "STAR", DocType: half.Kind, Year: 2031})
	q := "对比星河集团2031年全年与2031年上半年经调整净利润，2031年下半年对应的经调整净利润是多少亿元？"
	r := h.matchFacts(q, nil, docs)
	if r.op != "h2" || !strings.Contains(r.calculate(), "10.088亿元，约10.09亿元") {
		t.Fatalf("%+v %s", r, r.calculate())
	}
	if h.matchFacts(q, map[string]string{"doc_type": "annual_report"}, docs).op != "" {
		t.Fatal("escaped document type filter")
	}
}

func TestInvalidFactSnapshot(t *testing.T) {
	h := &Handler{}
	path := filepath.Join(t.TempDir(), "index.json")
	for _, data := range []string{`{"version":2}`, `{"version":1,"facts":[{"unit":"币"}]}`, `{"version":1,"facts":[]}`, `{"version":1,"facts":[]}{}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if h.LoadFactIndex(path) == nil {
			t.Fatal("accepted invalid snapshot")
		}
	}
}
