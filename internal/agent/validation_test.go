package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type modelTurn struct {
	content, finish string
	tools           []chatToolCall
}

// Follow the real /ask path, including the planner and any repair turn.
func scriptedAsk(t *testing.T, retrieval string, question string, turns ...modelTurn) answer {
	t.Helper()
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(turns) {
			t.Error("unexpected extra model call")
			http.Error(w, "unexpected call", 500)
			return
		}
		turn := turns[i]
		msg := chatMessage{Role: "assistant", Content: turn.content, ToolCalls: turn.tools}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg, "finish_reason": turn.finish}}})
	}))
	defer model.Close()
	h, err := NewHandlerWithLLM(retrieval, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	rec := &fakeTraceRecorder{}
	h.WithTraceRecorder(rec)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/ask", strings.NewReader(mustJSON(askRequest{Question: question}))))
	var out answer
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || int(calls.Load()) != len(turns) || len(rec.traces) != 1 || rec.traces[0].Status != out.Status || rec.traces[0].CitationsCount != len(out.Citations) || out.TraceID == "" || rec.traces[0].TraceID != out.TraceID {
		t.Fatalf("calls=%d traces=%+v body=%s", calls.Load(), rec.traces, w.Body.String())
	}
	return out
}

func TestInvalidModelTurnsCannotProduceAnswers(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()
	const valid = `{"answer":"营业收入 42","status":"ok","citations":["doc:p3:c0"]}`
	plan := modelTurn{content: `{"intent":"lookup","queries":["营业成本"]}`}
	for _, tc := range []struct {
		name  string
		turns []modelTurn
	}{
		{"partial repair", []modelTurn{{content: `{"answer":"营业收入 42","status":"ok","citations":42}`}, {content: `{"citations":["doc:p3:c0"]}`}}},
		{"truncated final", []modelTurn{{content: valid, finish: "length"}}},
		{"truncated repair", []modelTurn{{content: "prose"}, {content: valid, finish: "length"}}},
		{"empty conflict", []modelTurn{{content: `{"answer":"冲突","status":"conflicting_evidence","citations":[]}`}}},
		{"duplicate conflict", []modelTurn{{content: `{"answer":"冲突","status":"conflicting_evidence","citations":["doc:p3:c0","doc:p3:c0"]}`}}},
		{"missing source", []modelTurn{{content: `{"answer":"营业成本 99","status":"ok","citations":["missing"]}`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := scriptedAsk(t, retrieval.URL, "营业成本是多少？", append([]modelTurn{plan}, tc.turns...)...)
			if got.Status != "error" || got.Answer != fallbackWarning || len(got.Citations) != 1 || got.Citations[0].Quote != "营业收入 42" {
				t.Fatalf("failed draft or unrelated hit became answer: %+v", got)
			}
		})
	}
}

func TestReadEvidenceSurvivesInvalidFinalCitation(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_ = json.NewEncoder(w).Encode(listDocumentsResponse{Documents: []documentSummary{{DocumentID: "r"}}})
		case "/search":
			_ = json.NewEncoder(w).Encode(searchResponse{})
		case "/read":
			_ = json.NewEncoder(w).Encode(readResponse{DocumentID: "r", Page: 1, LineStart: 1, LineEnd: 1, Text: "营业收入42万元"})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()
	read := chatToolCall{ID: "read", Type: "function", Function: toolCallFunction{Name: "read_page", Arguments: `{"document_id":"r","page":1}`}}
	got := scriptedAsk(t, retrieval.URL, "营业收入是多少？", modelTurn{content: `{"intent":"lookup"}`}, modelTurn{tools: []chatToolCall{read}, finish: "tool_calls"}, modelTurn{content: `{"answer":"错误草稿","status":"ok","citations":["missing"]}`})
	if got.Status != "error" || got.Answer != fallbackWarning || len(got.Citations) != 1 || got.Citations[0].Quote != "营业收入42万元" {
		t.Fatalf("lost read evidence: %+v", got)
	}
}

func TestSamePassageCannotEstablishConflict(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		a := groundingHit("营业收入42万元")
		b := a
		b.ChunkID = "report:p1:c1"
		_ = json.NewEncoder(w).Encode(searchResponse{Hits: []searchHit{a, b}})
	}))
	defer retrieval.Close()
	got := scriptedAsk(t, retrieval.URL, "两份报告有冲突吗？", modelTurn{content: `{"intent":"comparison"}`}, modelTurn{content: `{"answer":"冲突","status":"conflicting_evidence","citations":["report:p1:c0","report:p1:c1"]}`})
	if got.Status != "error" || len(got.Citations) != 1 {
		t.Fatalf("duplicate source accepted: %+v", got)
	}
}

func TestMixedQuestionUsesBothPlannedSearches(t *testing.T) {
	var docs []documentSummary
	var searches atomic.Int32
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_ = json.NewEncoder(w).Encode(listDocumentsResponse{Documents: docs})
		case "/search":
			searches.Add(1)
			var req struct{ Query string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			hit := groundingHit("营业收入1200万元")
			hit.DocumentID = "r2031"
			hit.ChunkID = "r2031:p1:c0"
			switch req.Query {
			case "营业收入":
			case "增长原因":
				hit.ChunkID = "r2031:p2:c0"
				hit.Locator.Page = 2
				hit.Text = "增长主要来自销量增加"
				hit.AnchorText = hit.Text
			default:
				t.Errorf("unexpected search %q", req.Query)
			}
			_ = json.NewEncoder(w).Encode(searchResponse{Hits: []searchHit{hit}})
		default:
			t.Errorf("partial lookup should not run: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		content := `{"intent":"explain","queries":["营业收入","增长原因"," 营业收入 "],"execution":{"op":"lookup","inputs":[1]}}`
		if !strings.Contains(req.Messages[0].Content, "Task Intake") {
			prompt := req.Messages[1].Content
			if !strings.Contains(prompt, "营业收入1200万元") || !strings.Contains(prompt, "销量增加") {
				t.Error("missing evidence from planned searches")
			}
			content = `{"status":"ok","answer":"营业收入1200万元，增长主要来自销量增加。","citations":["r2031:p1:c0","r2031:p2:c0"]}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", Content: content}}}})
	}))
	defer model.Close()
	h, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	h.factMode = "enforce"
	docs = syntheticIndex(t, h)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/ask", strings.NewReader(`{"question":"星河集团2031年的营业收入是多少？比上年增长的原因是什么？"}`)))
	var got answer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if searches.Load() != 2 || got.Status != "ok" || len(got.Citations) != 2 || !strings.Contains(got.Answer, "销量增加") || w.Header().Get("X-Fact-Operation") != "" {
		t.Fatalf("searches=%d body=%s", searches.Load(), w.Body.String())
	}
}

func TestRepairUsesFreshAnswerAndOnlyKnownEvidence(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()
	got := scriptedAsk(t, retrieval.URL, "营业收入是多少？",
		modelTurn{content: `{"intent":"lookup"}`},
		modelTurn{content: "invalid draft"},
		modelTurn{content: `{"answer":"营业收入 42","citations":["doc:p3:c0"],"status":"ok"}`, finish: "stop"})
	if got.Status != "ok" || got.Answer != "营业收入 42" || len(got.Citations) != 1 {
		t.Fatalf("valid replacement rejected: %+v", got)
	}
}

func TestReadCitationAliasesStayInEvidencePool(t *testing.T) {
	id := "read:r:p9:l1-62"
	pool := map[string]evidenceItem{id: {ID: id}}
	for _, alias := range []string{id, "r:p9:l1-62", "read:r:p9:1-62", "r:p9:1-62"} {
		if item, ok := lookupEvidenceID(pool, alias); !ok || item.ID != id {
			t.Fatalf("missing %s", alias)
		}
	}
	for _, alias := range []string{"other:p9:1-62", "r:p9:1-63", "r:p8:1-62"} {
		if _, ok := lookupEvidenceID(pool, alias); ok {
			t.Fatalf("accepted unknown source %s", alias)
		}
	}
}

func TestDividendApprovalDoesNotChangeFiscalYear(t *testing.T) {
	const evidence = "董事會於二零三一年批准，建議派發截至二零三零年十二月三十一日止年度的末期股息每股2.50港元。"
	for _, tc := range []struct{ year, want string }{{"2030", "ok"}, {"2031", "insufficient_evidence"}} {
		got := askWithGroundingFixture(t, tc.year+"年末期股息每股多少港元？", []searchHit{groundingHit(evidence)}, "末期股息每股2.50港元。", "")
		if got.Status != tc.want || (tc.want == "insufficient_evidence" && len(got.Citations) > 0) {
			t.Fatalf("year %s: %+v", tc.year, got)
		}
	}
}

func TestTruncatedPlannerCannotTriggerLookup(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg := chatMessage{Role: "assistant", Content: `{"intent":"lookup","execution":{"op":"lookup","inputs":[1]},"queries":["错误查询"]}`}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg, "finish_reason": "length"}}})
	}))
	defer model.Close()
	h, err := NewHandlerWithLLM("http://retrieval", model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err := h.planIntake(t.Context(), "test", "原问题", nil, nil, false, "")
	if err == nil || plan.Execution != nil || len(plan.Queries) != 1 || plan.Queries[0] != "原问题" {
		t.Fatalf("truncated plan used: %+v, %v", plan, err)
	}
}
