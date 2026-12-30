package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/store"
)

func TestHandlerReturnsExtractiveAnswer(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/search" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[{"document_id":"doc","text":"1: 营业收入 42\n2: 单位：千元","anchor_text":"营业收入 42","locator":{"page":3,"line_start":1,"line_end":2},"anchor":{"line_start":2,"line_end":2},"channels":["expanded","dense"],"score":2.5,"matched_terms":["营业","收入"]}]}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"收入是多少？"}`))
	request.Header.Set("X-Request-ID", "req-test-agent")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if response.Header().Get("X-Request-ID") != "req-test-agent" {
		t.Fatalf("request id header = %q", response.Header().Get("X-Request-ID"))
	}
	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || !strings.Contains(body.Answer, "营业收入 42") || !strings.Contains(body.Answer, "抽取式") {
		t.Fatalf("body = %+v", body)
	}
	if len(body.Citations) != 1 || body.Citations[0].Page != 3 {
		t.Fatalf("citations = %+v", body.Citations)
	}
	if body.Citations[0].LineStart != 2 || body.Citations[0].Quote != "营业收入 42" {
		t.Fatalf("citation must use anchor, got %+v", body.Citations[0])
	}
}

func TestHandlerAbstainsWithoutHits(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[]}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"未知问题"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "insufficient_evidence" || len(body.Citations) != 0 {
		t.Fatalf("body = %+v", body)
	}
}

func TestHandlerRejectsEmptyQuestion(t *testing.T) {
	handler, err := NewHandler("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"  "}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", response.Code)
	}
}

func TestNewHandlerRejectsInvalidURL(t *testing.T) {
	if _, err := NewHandler("not-a-url"); err == nil {
		t.Fatal("expected error")
	}
}

func TestHandlerMarksMalformedEvidenceUnverified(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[{"document_id":"doc","text":"window","anchor_text":"","locator":{"page":3,"line_start":1,"line_end":2},"anchor":{"line_start":2,"line_end":2},"channels":["expanded"],"score":2.0,"matched_terms":["收入"]}]}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"收入"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "unverified" || len(body.Citations) != 0 {
		t.Fatalf("body = %+v", body)
	}
}

func retrievalWithHit(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p3:c0","document_id":"doc","text":"window","anchor_text":"营业收入 42","locator":{"page":3,"line_start":1,"line_end":2},"anchor":{"line_start":2,"line_end":2},"channels":["expanded"],"score":2.5,"matched_terms":["营业","收入"]}]}`))
	}))
}

func modelWithContent(t *testing.T, content string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("model path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":` + strconv.Quote(content) + `}}]}`))
	}))
}

func TestLLMAnswerMustCiteKnownChunk(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()
	model := modelWithContent(t, `{"answer":"营业收入 42","citations":["doc:p3:c0"],"status":"ok"}`)
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"营业收入是多少？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || body.Answer != "营业收入 42" {
		t.Fatalf("body = %+v", body)
	}
	if len(body.Citations) != 1 || body.Citations[0].Quote != "营业收入 42" {
		t.Fatalf("citations = %+v", body.Citations)
	}
}

func TestLLMFallsBackWhenCitationIsUnknown(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()
	model := modelWithContent(t, `{"answer":"营业收入 42","citations":["missing-chunk"],"status":"ok"}`)
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"营业收入是多少？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "error" || body.Answer != fallbackWarning || len(body.Citations) != 1 || !strings.Contains(body.Citations[0].Quote, "营业收入 42") {
		t.Fatalf("fallback body = %+v", body)
	}
}

func TestLLMAcceptsUnitConversionWhenNumberIsGrounded(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p1:c0","document_id":"doc","text":"window","anchor_text":"遊戲 130,115 百萬元","locator":{"page":1,"line_start":1,"line_end":2},"anchor":{"line_start":1,"line_end":2},"channels":["expanded"],"score":2.5,"matched_terms":["遊戲"]}]}`))
	}))
	defer retrieval.Close()
	model := modelWithContent(t, `{"answer":"遊戲收入為1,301.15億元","citations":["doc:p1:c0"],"status":"ok"}`)
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"遊戲收入"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || !strings.Contains(body.Answer, "1,301.15") {
		t.Fatalf("body = %+v", body)
	}
}

func TestLLMAcceptsYearWrittenInChineseNumerals(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p47:c0","document_id":"doc","text":"window","anchor_text":"二零二六年\n遊戲 130,115\n社交網絡 64,409","locator":{"page":47,"line_start":1,"line_end":3},"anchor":{"line_start":1,"line_end":3},"channels":["expanded"],"score":2.5,"matched_terms":["遊戲"]}]}`))
	}))
	defer retrieval.Close()
	model := modelWithContent(t, `{"answer":"2026年上半年游戏业务收入合计为人民币130,115百万元，社交网络收入为人民币64,409百万元。","citations":["doc:p47:c0"],"status":"ok"}`)
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"2026年上半年游戏业务收入"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || strings.Contains(body.Answer, "未通过校验") || !strings.Contains(body.Answer, "130,115") {
		t.Fatalf("body = %+v", body)
	}
}

func TestLLMRejectsNumberAbsentFromCitedEvidence(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p1:c0","document_id":"doc","text":"window","anchor_text":"二零二六年 遊戲 130,115 百萬元","locator":{"page":1,"line_start":1,"line_end":2},"anchor":{"line_start":1,"line_end":2},"channels":["expanded"],"score":2.5,"matched_terms":["遊戲"]}]}`))
	}))
	defer retrieval.Close()
	model := modelWithContent(t, `{"answer":"2026年遊戲收入為999,999百萬元","citations":["doc:p1:c0"],"status":"ok"}`)
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"遊戲收入"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "error" || body.Answer != fallbackWarning || len(body.Citations) != 1 || !strings.Contains(body.Citations[0].Quote, "130,115") {
		t.Fatalf("fallback body = %+v", body)
	}
}

func TestLLMAgentExploresAndAbstainsWhenNoHits(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[]}`))
		case "/search":
			_, _ = w.Write([]byte(`{"hits":[]}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()
	modelCalls := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls++
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 && modelCalls == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"out_of_scope\",\"queries\":[\"关胜恒 算法皇帝\"]}"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"\",\"citations\":[],\"status\":\"insufficient_evidence\"}"}}]}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"关胜恒是算法皇帝吗？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if modelCalls < 2 {
		t.Fatalf("expected intake + agent model calls even when search returned 0 hits, got %d", modelCalls)
	}
	if body.Status != "insufficient_evidence" || len(body.Citations) != 0 || !strings.Contains(body.Answer, "已拒答") {
		t.Fatalf("body = %+v", body)
	}
	if strings.Contains(body.Answer, "尚未接入") {
		t.Fatalf("abstention must not claim the LLM is unwired: %q", body.Answer)
	}
}

func TestLLMAgentExploresWhenInitialHitsAreUnverifiedAndFallsBackSafely(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[{"document_id":"doc","title":"测试文档","page_count":1}]}`))
		case "/search":
			_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p1:c0","document_id":"doc","text":"window","anchor_text":"","locator":{"page":0,"line_start":0,"line_end":0},"anchor":{"line_start":0,"line_end":0},"channels":["expanded"],"score":2.5,"matched_terms":["收入"]}]}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()
	called := false
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"收入"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("model must still be invoked when initial hits fail locator verification")
	}
	if body.Status != "unverified" || len(body.Citations) != 0 || !strings.Contains(body.Answer, "已拒答") {
		t.Fatalf("body = %+v", body)
	}
}

func TestLLMDeclaredInsufficientEvidenceHasNoCitations(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()
	model := modelWithContent(t, `{"answer":"","citations":[],"status":"insufficient_evidence"}`)
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"关胜恒是谁？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "insufficient_evidence" || len(body.Citations) != 0 {
		t.Fatalf("body = %+v", body)
	}
}

func TestHandlerRejectsInvalidTopKAndUnknownFields(t *testing.T) {
	handler, err := NewHandler("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"question":"收入","top_k":0}`,
		`{"question":"收入","unknown":true}`,
		`{"question":"` + strings.Repeat("长", 2001) + `"}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("body %q: status = %d", body[:20], response.Code)
		}
	}
}

func TestHandlerMapsRetrieval400To400(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_request","message":"unknown filter"}}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"收入"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "retrieval_rejected") {
		t.Fatalf("body = %s", response.Body.String())
	}
}

func TestHandlerAcceptsDenseHitWithoutLiteralMatchedTerms(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p1:c0","document_id":"doc","text":"window","anchor_text":"语义命中","locator":{"page":1,"line_start":1,"line_end":2},"anchor":{"line_start":1,"line_end":2},"channels":["dense"],"score":0.8,"matched_terms":[]}]}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"语义问题"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || len(body.Citations) == 0 {
		t.Fatalf("dense hit should be accepted: %+v", body)
	}
}

func TestHandlerSetsRequestIDOnErrorsAndUnwrapsRetrievalMessage(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_request","message":"unknown filter fields: foo"}}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/ask", nil)
	getResp := httptest.NewRecorder()
	handler.ServeHTTP(getResp, getReq)
	if getResp.Code != http.StatusMethodNotAllowed || getResp.Header().Get("X-Request-ID") == "" {
		t.Fatalf("GET /ask status=%d reqID=%q", getResp.Code, getResp.Header().Get("X-Request-ID"))
	}

	badJSONReq := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"收入","extra":1}`))
	badJSONResp := httptest.NewRecorder()
	handler.ServeHTTP(badJSONResp, badJSONReq)
	if badJSONResp.Code != http.StatusBadRequest || badJSONResp.Header().Get("X-Request-ID") == "" {
		t.Fatalf("bad JSON status=%d reqID=%q", badJSONResp.Code, badJSONResp.Header().Get("X-Request-ID"))
	}

	filterReq := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"收入","filters":{"foo":"bar"}}`))
	filterResp := httptest.NewRecorder()
	handler.ServeHTTP(filterResp, filterReq)
	var errOut errorBody
	if err := json.Unmarshal(filterResp.Body.Bytes(), &errOut); err != nil {
		t.Fatal(err)
	}
	if errOut.Error.Code != "retrieval_rejected" || errOut.Error.Message != "unknown filter fields: foo" {
		t.Fatalf("unexpected error = %+v", errOut)
	}
}

func agentTestScope(t *testing.T) (kbscope.Policy, string) {
	t.Helper()
	token := strings.Repeat("a", 43)
	policy, err := kbscope.Parse(fmt.Sprintf(`{"%x":{"knowledge_base_id":"policy"}}`, sha256.Sum256([]byte(token))))
	if err != nil {
		t.Fatal(err)
	}
	return policy, "Bearer " + token
}

func TestLLMAgentReadsPageAndCitesReadEvidence(t *testing.T) {
	policy, bearer := agentTestScope(t)
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != bearer {
			t.Error("retrieval did not receive the caller's bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[{"document_id":"policy","title":"差旅制度","category":"policy","visibility":"internal","page_count":3}]}`))
		case "/search":
			_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"policy:p2:c0","document_id":"policy","text":"window","anchor_text":"第二条 差旅费用需事前审批。","locator":{"page":2,"line_start":2,"line_end":3},"anchor":{"line_start":2,"line_end":2},"channels":["expanded"],"score":2.5,"matched_terms":["差旅"]}]}`))
		case "/read":
			_, _ = w.Write([]byte(`{"document_id":"policy","page":2,"line_start":1,"line_end":3,"total_lines":3,"text":"第一章 总则\n第二条 差旅费用需事前审批。\n但紧急出差经总监批准后可事后补办。","numbered_text":"1: 第一章 总则\n2: 第二条 差旅费用需事前审批。\n3: 但紧急出差经总监批准后可事后补办。","category":"policy","visibility":"internal"}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()

	step := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("model received the knowledge base credential")
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"lookup\",\"queries\":[\"紧急出差 事后补办 审批\"]}"}}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`))
			return
		}
		step++
		if step == 1 {
			if len(req.Tools) != 4 {
				t.Fatalf("expected 4 tools, got %d", len(req.Tools))
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_page","arguments":"{\"document_id\":\"policy\",\"page\":2}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
			return
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "tool" || !strings.Contains(last.Content, "read:policy:p2:l1-3") {
			t.Fatalf("expected read_page tool output, got %+v", last)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"answer\":\"差旅费用原则上需事前审批，但紧急出差经总监批准后可事后补办。\",\"citations\":[\"read:policy:p2:l1-3\"],\"status\":\"ok\"}"}}],"usage":{"prompt_tokens":20,"completion_tokens":12,"total_tokens":32}}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 5)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"紧急出差能否事后补办审批？"}`))
	request.Header.Set("Authorization", bearer)
	response := httptest.NewRecorder()
	policy.Protect(handler).ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || !strings.Contains(body.Answer, "事后补办") {
		t.Fatalf("body = %+v", body)
	}
	if len(body.Citations) != 1 || body.Citations[0].LineStart != 1 || body.Citations[0].LineEnd != 3 {
		t.Fatalf("citations = %+v", body.Citations)
	}
}

func TestToolCallsKeepRequestDocumentScope(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			t.Errorf("unexpected retrieval call: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body askRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Filters["visibility"] != "public_shareholder" || body.Filters["category"] != "governance" {
			t.Errorf("tool search filters = %v", body.Filters)
		}
		_, _ = w.Write([]byte(`{"hits":[]}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	filters := map[string]string{"visibility": "public_shareholder"}
	pool := newEvidencePool(nil, 10)
	result := handler.executeTool(t.Context(), "scope-test", "search_knowledge_base",
		`{"query":"policy","filters":{"visibility":"internal","category":"governance"}}`, pool, filters)
	if result != `{"hits":[]}` {
		t.Fatalf("tool search result = %s", result)
	}
	result = handler.executeTool(t.Context(), "scope-test", "read_page",
		`{"document_id":"unseen","page":1}`, pool, filters)
	if !strings.Contains(result, "within the request filters") {
		t.Fatalf("tool read result = %s", result)
	}
}

func TestLLMAgentUsesCalcToolAndAcceptsRoundedResult(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/documents/list" {
			_, _ = w.Write([]byte(`{"documents":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"doc:p1:c0","document_id":"doc","text":"window","anchor_text":"营业收入 2025年 130,115 百万元；2024年 120,000 百万元","locator":{"page":1,"line_start":1,"line_end":1},"anchor":{"line_start":1,"line_end":1},"channels":["expanded"],"score":2.5,"matched_terms":["营业"]}]}`))
	}))
	defer retrieval.Close()

	step := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"lookup\",\"queries\":[\"2025年营业收入 同比增长\"]}"}}]}`))
			return
		}
		step++
		if step == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"calc_1","type":"function","function":{"name":"calc","arguments":"{\"expression\":\"(130,115 - 120,000) / 120,000 * 100\"}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"answer\":\"2025年营业收入同比增长8.43%。\",\"citations\":[\"doc:p1:c0\"],\"status\":\"ok\"}"}}]}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 5)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"2025年营业收入同比增长多少？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || !strings.Contains(body.Answer, "8.43%") {
		t.Fatalf("calc result should be grounded: %+v", body)
	}
}

func TestLLMAgentSupportsFollowUpSearchAndConflictingEvidence(t *testing.T) {
	policy, bearer := agentTestScope(t)
	searchCount := 0
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != bearer {
			t.Error("retrieval did not receive the caller's bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/documents/list" {
			_, _ = w.Write([]byte(`{"documents":[]}`))
			return
		}
		searchCount++
		if searchCount == 1 {
			_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"p2023:p1:c0","document_id":"p2023","text":"w","anchor_text":"2023版规定住宿上限400元","locator":{"page":1,"line_start":1,"line_end":1},"anchor":{"line_start":1,"line_end":1},"channels":["expanded"],"score":2.0,"matched_terms":["住宿"]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"p2026:p1:c0","document_id":"p2026","text":"w","anchor_text":"2026版规定住宿上限500元","locator":{"page":1,"line_start":1,"line_end":1},"anchor":{"line_start":1,"line_end":1},"channels":["expanded"],"score":2.5,"matched_terms":["住宿"]}]}`))
	}))
	defer retrieval.Close()

	step := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"lookup\",\"queries\":[\"住宿上限\"]}"}}]}`))
			return
		}
		step++
		if step == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"s_1","type":"function","function":{"name":"search_knowledge_base","arguments":"{\"query\":\"2026 住宿上限\"}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"answer\":\"2023版规定400元，2026版规定500元，两版规则存在差异。\",\"citations\":[\"p2023:p1:c0\",\"p2026:p1:c0\"],\"status\":\"conflicting_evidence\"}"}}]}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 5)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"住宿标准是多少？"}`))
	request.Header.Set("Authorization", bearer)
	response := httptest.NewRecorder()
	policy.Protect(handler).ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "conflicting_evidence" || len(body.Citations) != 2 {
		t.Fatalf("body = %+v", body)
	}
}

func TestLLMFallsBackWhenMaxStepsExceeded(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"calc","arguments":"{\"expression\":\"1+1\"}"}}]},"finish_reason":"tool_calls"}]}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 2)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"营业收入是多少？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "error" || body.Answer != fallbackWarning || len(body.Citations) != 1 || !strings.Contains(body.Citations[0].Quote, "营业收入 42") {
		t.Fatalf("expected reference-only fallback, got %+v", body)
	}
}

func TestEvalExpression(t *testing.T) {
	val, err := evalExpression("(130,115 - 120,000) / 120,000 * 100")
	if err != nil || !nearlyEqual(val, 8.429166666666667) {
		t.Fatalf("evalExpression = %v, err = %v", val, err)
	}
	pct, err := evalExpression("25% * 400")
	if err != nil || !nearlyEqual(pct, 100) {
		t.Fatalf("percent eval = %v, err = %v", pct, err)
	}
	if _, err := evalExpression("1 / 0"); err == nil {
		t.Fatal("expected division by zero error")
	}
	if _, err := evalExpression("1 + bad"); err == nil {
		t.Fatal("expected invalid token error")
	}
}

type fakeTraceRecorder struct {
	traces []store.AgentTrace
	err    error
}

func (f *fakeTraceRecorder) RecordAgentTrace(_ context.Context, trace store.AgentTrace) error {
	f.traces = append(f.traces, trace)
	return f.err
}

func TestHandlerRecordsTraceWithoutFailingOnTraceError(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()

	recorder := &fakeTraceRecorder{err: errors.New("db write timeout")}
	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	handler.WithTraceRecorder(recorder)

	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"营业收入是多少？"}`))
	request.Header.Set("X-Request-ID", "trace-record-test")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	if len(recorder.traces) != 1 {
		t.Fatalf("recorded traces = %d, want 1", len(recorder.traces))
	}
	got := recorder.traces[0]
	if got.TraceID != "trace-record-test" || got.Outcome != "extractive" || got.Status != "ok" || got.CitationsCount != 1 {
		t.Fatalf("unexpected trace: %+v", got)
	}
}

func TestHandlerPopulatesDeterministicCitationURLs(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"c1","document_id":"pol-1","text":"第一条 限额 650 元","anchor_text":"第一条 限额 650 元","locator":{"page":3,"line_start":1,"line_end":2},"anchor":{"line_start":2,"line_end":2},"channels":["expanded"],"score":2.5,"matched_terms":["限额"]},{"chunk_id":"c2","document_id":"ext-1","text":"第二条 公告","anchor_text":"第二条 公告","locator":{"page":5,"line_start":1,"line_end":1},"anchor":{"line_start":1,"line_end":1},"channels":["expanded"],"score":1.5,"source_url":"https://example.com/filing.pdf","matched_terms":["公告"]}]}`))
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	handler.WithPublicBaseURL("http://127.0.0.1:8080")

	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"限额是多少？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Citations) != 2 {
		t.Fatalf("citations = %+v", body.Citations)
	}
	if body.Citations[0].URL != "http://127.0.0.1:8080/documents/pol-1/view?page=3&line_start=2&line_end=2#L2" {
		t.Fatalf("uploaded citation URL = %q", body.Citations[0].URL)
	}
	if body.Citations[1].URL != "https://example.com/filing.pdf#page=5" {
		t.Fatalf("external PDF citation URL = %q", body.Citations[1].URL)
	}
}

func TestIntakePlannerRewritesQueryAndInfersScopedFiltersWithoutOverridingCaller(t *testing.T) {
	var seenQueries []string
	var seenFilters []map[string]string

	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[
				{"document_id":"pol-2026","title":"差旅制度 2026 版","company":"ENT.SZ","year":2026,"doc_type":"policy","category":"policy","visibility":"internal","lifecycle_status":"active","page_count":2},
				{"document_id":"pol-2024","title":"差旅制度 2024 版","company":"ENT.SZ","year":2024,"doc_type":"policy","category":"policy","visibility":"internal","lifecycle_status":"superseded","page_count":2}
			]}`))
		case "/search":
			var req struct {
				Query   string            `json:"query"`
				Filters map[string]string `json:"filters"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			seenQueries = append(seenQueries, req.Query)
			seenFilters = append(seenFilters, req.Filters)
			if req.Filters["visibility"] != "internal" {
				t.Fatalf("caller filter visibility must not be overridden, got %v", req.Filters)
			}
			if _, hasKB := req.Filters["knowledge_base_id"]; hasKB {
				t.Fatalf("planner must never inject knowledge_base_id, got %v", req.Filters)
			}
			_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"pol-2026:p2:c0","document_id":"pol-2026","text":"w","anchor_text":"超标须由财务负责人审批","locator":{"page":2,"line_start":1,"line_end":1},"anchor":{"line_start":1,"line_end":1},"channels":["expanded"],"score":2.5,"matched_terms":["审批"]}]}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			if !strings.Contains(req.Messages[1].Content, "pol-2026") {
				t.Fatalf("intake planner did not receive catalog summary: %s", req.Messages[1].Content)
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"lookup\",\"queries\":[\"住宿 超标 书面审批\",\"差旅 超预算 审批\"],\"filters\":{\"lifecycle_status\":\"active\",\"visibility\":\"public_shareholder\",\"knowledge_base_id\":\"evil\"}}"}}],"usage":{"prompt_tokens":15,"completion_tokens":8,"total_tokens":23}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"超标须由财务负责人审批。\",\"citations\":[\"pol-2026:p2:c0\"],\"status\":\"ok\"}"}}],"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}}`))
	}))
	defer model.Close()

	recorder := &fakeTraceRecorder{}
	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 5)
	if err != nil {
		t.Fatal(err)
	}
	handler.WithTraceRecorder(recorder)

	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"出差住酒店超预算谁批？","filters":{"visibility":"internal"}}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || !strings.Contains(body.Answer, "财务负责人") {
		t.Fatalf("body = %+v", body)
	}
	if len(seenQueries) != 2 || seenQueries[0] != "住宿 超标 书面审批" || seenQueries[1] != "差旅 超预算 审批" {
		t.Fatalf("expected rewritten sub-queries, got %v", seenQueries)
	}
	if seenFilters[0]["lifecycle_status"] != "active" || seenFilters[0]["visibility"] != "internal" {
		t.Fatalf("expected inferred active + preserved caller visibility, got %v", seenFilters[0])
	}
	if len(recorder.traces) != 1 || recorder.traces[0].PromptTokens != 35 || recorder.traces[0].CompletionTokens != 18 {
		t.Fatalf("expected combined intake+agent tokens in trace, got %+v", recorder.traces)
	}
}

func TestIntakeRelaxesInferredFiltersWhenSearchReturnsEmpty(t *testing.T) {
	searchFilters := make([]map[string]string, 0)
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[
				{"document_id":"midea-2023","company":"000333.SZ","year":2023,"doc_type":"annual_report","page_count":10},
				{"document_id":"midea-2024","company":"000333.SZ","year":2024,"doc_type":"annual_report","page_count":10}
			]}`))
		case "/search":
			var req struct {
				Query   string            `json:"query"`
				Filters map[string]string `json:"filters"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			searchFilters = append(searchFilters, req.Filters)
			if req.Filters["year"] == "2023" {
				_, _ = w.Write([]byte(`{"hits":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"hits":[{"chunk_id":"midea-2024:p199:c0","document_id":"midea-2024","text":"w","anchor_text":"2023年营业成本重述调增29亿元","locator":{"page":199,"line_start":1,"line_end":1},"anchor":{"line_start":1,"line_end":1},"channels":["expanded"],"score":3.0,"matched_terms":["重述"]}]}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			// Planner mistakenly narrows year to 2023 when the restatement lives in the 2024 report.
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"explain\",\"queries\":[\"2023 营业成本 重述\"],\"filters\":{\"company\":\"000333.SZ\",\"year\":\"2023\"}}"}}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"2023年营业成本重述调增29亿元。\",\"citations\":[\"midea-2024:p199:c0\"],\"status\":\"ok\"}"}}]}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 5)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"2023年营业成本为什么重述？","filters":{"company":"000333.SZ"}}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || !strings.Contains(body.Answer, "29") {
		t.Fatalf("expected relaxed filter recovery, got %+v", body)
	}
	if len(searchFilters) < 2 || searchFilters[0]["year"] != "2023" || searchFilters[1]["year"] != "" {
		t.Fatalf("expected initial narrow filter followed by relaxed caller filters, got %v", searchFilters)
	}
}

func TestLLMAgentExploresZeroHitSearchViaListDocumentsAndMultiPageRead(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			var req struct {
				Filters map[string]string `json:"filters"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.Filters["category"] != "policy" {
				t.Fatalf("list_documents must enforce caller filters, got %v", req.Filters)
			}
			_, _ = w.Write([]byte(`{"documents":[{"document_id":"pol-travel-2026","title":"2026版差旅制度","category":"policy","visibility":"internal","lifecycle_status":"active","page_count":2}]}`))
		case "/search":
			_, _ = w.Write([]byte(`{"hits":[]}`))
		case "/read":
			var req readRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.DocumentID != "pol-travel-2026" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if req.Page == 1 {
				_, _ = w.Write([]byte(`{"document_id":"pol-travel-2026","page":1,"line_start":1,"line_end":1,"total_lines":1,"text":"目录：第二页为旺季城市住宿标准","numbered_text":"1: 目录：第二页为旺季城市住宿标准"}`))
				return
			}
			_, _ = w.Write([]byte(`{"document_id":"pol-travel-2026","page":2,"line_start":1,"line_end":1,"total_lines":1,"text":"三亚、拉萨、丽江等特殊旺季城市住宿上限850元/晚。","numbered_text":"1: 三亚、拉萨、丽江等特殊旺季城市住宿上限850元/晚。"}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()

	agentStep := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"lookup\",\"queries\":[\"特殊城市住宿\"]}"}}]}`))
			return
		}
		agentStep++
		switch agentStep {
		case 1:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"l1","type":"function","function":{"name":"list_documents","arguments":"{\"filters\":{\"category\":\"other\"}}"}}]},"finish_reason":"tool_calls"}]}`))
		case 2:
			// Even though /search returned 0 hits and caller set filters, pol-travel-2026 is allowed via catalog/list_documents.
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"r1","type":"function","function":{"name":"read_page","arguments":"{\"document_id\":\"pol-travel-2026\",\"page\":1,\"end_page\":2}"}}]},"finish_reason":"tool_calls"}]}`))
		default:
			last := req.Messages[len(req.Messages)-1]
			if !strings.Contains(last.Content, "read:pol-travel-2026:p2:l1-1") {
				t.Fatalf("expected multi-page read output in tool message, got %s", last.Content)
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"特殊旺季城市（三亚、拉萨、丽江）住宿上限为850元/晚。\",\"citations\":[\"read:pol-travel-2026:p2:l1-1\"],\"status\":\"ok\"}"}}]}`))
		}
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 5)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"旺季城市住酒店上限多少？","filters":{"category":"policy"}}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || !strings.Contains(body.Answer, "850") {
		t.Fatalf("expected zero-hit recovery via exploration tools, got %+v", body)
	}
	if len(body.Citations) != 1 || body.Citations[0].Page != 2 || body.Citations[0].DocumentID != "pol-travel-2026" {
		t.Fatalf("citations = %+v", body.Citations)
	}
}

func TestLLMAgentWrapsUpOnFinalStepWithoutToolCalls(t *testing.T) {
	retrieval := retrievalWithHit(t)
	defer retrieval.Close()

	agentStep := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Tools) == 0 && agentStep == 0 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"intent\":\"lookup\",\"queries\":[\"营业收入\"]}"}}]}`))
			return
		}
		agentStep++
		if agentStep == 1 {
			if len(req.Tools) != 4 {
				t.Fatalf("step 1 should expose tools, got %d", len(req.Tools))
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"calc","arguments":"{\"expression\":\"42 * 100\"}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		// Final step (step == maxSteps == 2): tools must be omitted and wrap-up nudge appended.
		if len(req.Tools) != 0 || req.ToolChoice != "" {
			t.Fatalf("final step must disable tools, got tools=%d tool_choice=%q", len(req.Tools), req.ToolChoice)
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "user" || !strings.Contains(last.Content, "Final step reached") {
			t.Fatalf("expected final step wrap-up reminder, got %+v", last)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"营业收入为42（折合4200）。\",\"citations\":[\"doc:p3:c0\"],\"status\":\"ok\"}"}}]}`))
	}))
	defer model.Close()

	handler, err := NewHandlerWithOptions(retrieval.URL, model.URL, true, 2)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"营业收入是多少？"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || strings.Contains(body.Answer, "未通过校验") || !strings.Contains(body.Answer, "4200") {
		t.Fatalf("expected successful final-step wrap-up, got %+v", body)
	}
}

func TestLLMZeroHitsFallbackDoesNotPanic(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			_, _ = w.Write([]byte(`{"documents":[]}`))
		case "/search":
			_, _ = w.Write([]byte(`{"hits":[]}`))
		}
	}))
	defer retrieval.Close()

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer model.Close()

	handler, err := NewHandlerWithLLM(retrieval.URL, model.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"question":"任意问题"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body answer
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body.String())
	}
	if body.Status != "insufficient_evidence" || len(body.Citations) != 0 {
		t.Fatalf("expected safe insufficient_evidence fallback, got %+v", body)
	}
}

func TestListDocumentsEnforcesScopeAndAllowsScopedReadPage(t *testing.T) {
	retrieval := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/documents/list":
			var req struct {
				Filters map[string]string `json:"filters"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.Filters["visibility"] != "public_shareholder" {
				t.Fatalf("expected forced caller visibility, got %v", req.Filters)
			}
			_, _ = w.Write([]byte(`{"documents":[{"document_id":"pub-doc","title":"公开报告","visibility":"public_shareholder","page_count":1}]}`))
		case "/read":
			_, _ = w.Write([]byte(`{"document_id":"pub-doc","page":1,"line_start":1,"line_end":1,"total_lines":1,"text":"公开摘要","numbered_text":"1: 公开摘要"}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer retrieval.Close()

	handler, err := NewHandler(retrieval.URL)
	if err != nil {
		t.Fatal(err)
	}
	callerFilters := map[string]string{"visibility": "public_shareholder"}
	pool := newEvidencePool(nil, 10)

	listOut := handler.executeTool(t.Context(), "list-scope", "list_documents", `{"filters":{"visibility":"internal"}}`, pool, callerFilters)
	if !strings.Contains(listOut, "pub-doc") {
		t.Fatalf("expected pub-doc in list_documents result: %s", listOut)
	}
	readAllowed := handler.executeTool(t.Context(), "list-scope", "read_page", `{"document_id":"pub-doc","page":1}`, pool, callerFilters)
	if !strings.Contains(readAllowed, "公开摘要") {
		t.Fatalf("expected read_page to succeed for listed document: %s", readAllowed)
	}
	readBlocked := handler.executeTool(t.Context(), "list-scope", "read_page", `{"document_id":"secret-doc","page":1}`, pool, callerFilters)
	if !strings.Contains(readBlocked, "within the request filters") {
		t.Fatalf("expected read_page to reject unlisted document: %s", readBlocked)
	}
}

func TestSanitizePlannedFiltersDropsNonMatchingInferredFilters(t *testing.T) {
	catalog := []documentSummary{
		{DocumentID: "midea-2024", Company: "000333.SZ", Year: 2024, DocType: "annual_report"},
	}
	caller := map[string]string{"company": "000333.SZ"}
	inferred := map[string]string{"company": "00700.HK", "year": "2020", "knowledge_base_id": "evil"}

	sanitized := sanitizePlannedFilters(inferred, caller, catalog, true)
	if sanitized["company"] != "000333.SZ" {
		t.Fatalf("caller company must win, got %v", sanitized)
	}
	if _, hasYear := sanitized["year"]; hasYear {
		t.Fatalf("hallucinated year matching 0 catalog docs must be dropped, got %v", sanitized)
	}
	if _, hasKB := sanitized["knowledge_base_id"]; hasKB {
		t.Fatalf("knowledge_base_id must never be inferred, got %v", sanitized)
	}
}
