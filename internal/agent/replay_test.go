package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Opt-in experiment. Reuse the actual recovery path without starting an LLM.
// Read only public /ask fields, never expected answers or gold evidence.
// As in production, some questions require a supplemental retrieval request.
func TestReplayDisclosure(t *testing.T) {
	src := os.Getenv("DISCLOSURE_SNAPSHOT")
	if src == "" {
		t.Skip("use make replay-finance")
	}
	read := func(path string, dst any) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(b, dst); err != nil {
			t.Fatal(err)
		}
	}
	var cases []struct {
		askRequest
		ID string `json:"case_id"`
	}
	read("../../eval/datasets/finance_crossdoc_v1.json", &cases)
	var docs []documentSummary
	read("../../data/manifests/documents.json", &docs)
	type record struct {
		ID       string   `json:"case_id"`
		Status   string   `json:"status,omitempty"`
		Answer   answer   `json:"answer"`
		Decision string   `json:"recovery,omitempty"`
		Tools    []string `json:"extra_tools,omitempty"`
	}
	var run struct {
		Mode        string          `json:"mode"`
		Results     []record        `json:"results"`
		Fingerprint json.RawMessage `json:"fingerprint,omitempty"`
	}
	read(src, &run)
	h, err := NewHandler(os.Getenv("DISCLOSURE_RETRIEVAL"))
	if err != nil {
		t.Fatal(err)
	}
	h.factMode = "enforce"
	if len(run.Results) != len(cases) {
		t.Fatal("unexpected sample count")
	}
	run.Mode = "replay:disclosure"
	for i := range run.Results {
		row, c := &run.Results[i], cases[i]
		if row.ID != c.ID {
			t.Fatalf("expected %s at index %d", c.ID, i)
		}
		row.Decision, row.Tools = "", nil
		if row.Status == "error" {
			continue
		}
		row.Status = "" // do not carry stale scores into the derived snapshot
		if !strings.HasPrefix(row.Answer.Answer, fallbackWarning) && !strings.HasPrefix(row.Answer.Answer, "【LLM 调用未通过校验，以下为抽取式回答】") {
			continue
		}
		var trace llmTrace
		for _, ref := range row.Answer.Citations {
			trace.evidence = append(trace.evidence, evidenceItem{DocumentID: ref.DocumentID, Text: ref.Quote, Page: ref.Page, LineStart: ref.LineStart, LineEnd: ref.LineEnd})
		}
		in := agentRunInput{question: c.Question, filters: c.Filters, catalog: docs, hasCatalog: true}
		a, decision := h.recoverDisclosure(t.Context(), "replay-"+row.ID, in, &trace)
		row.Decision, row.Tools = decision, trace.Tools
		t.Log(row.ID, decision, trace.Tools)
		if decision != "" {
			a.TraceID = row.Answer.TraceID
			row.Answer = a
		}
	}
	out, err := os.OpenFile(os.Getenv("DISCLOSURE_OUTPUT"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err = json.NewEncoder(out).Encode(run); err != nil {
		t.Fatal(err)
	}
}

// TestFinanceOutage drives the real handler and retrieval service. The only
// model endpoint is the local, always-unavailable fixture.
func TestFinanceOutage(t *testing.T) {
	dir := os.Getenv("FINANCE_OUTAGE_DIR")
	if dir == "" {
		t.Skip("use make outage-finance")
	}
	var cases []struct {
		askRequest
		ID string `json:"case_id"`
	}
	b, err := os.ReadFile("../../eval/datasets/finance_crossdoc_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusPaymentRequired)
	}))
	defer model.Close()
	top := 4
	for _, mode := range []string{"off", "enforce"} {
		calls.Store(0)
		h, err := NewHandlerWithLLM(os.Getenv("DISCLOSURE_RETRIEVAL"), model.URL, true)
		if err != nil {
			t.Fatal(err)
		}
		h.factMode = mode
		var rows []map[string]any
		for _, c := range cases {
			c.TopK = &top
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(mustJSON(c.askRequest))))
			var got answer
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.TraceID == "" {
				t.Fatalf("case %s: invalid response, HTTP %d", c.ID, w.Code)
			}
			rows = append(rows, map[string]any{"case_id": c.ID, "answer": got})
		}
		out, err := os.OpenFile(filepath.Join(dir, mode+".json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewEncoder(out).Encode(map[string]any{"mode": "mock-402:" + mode, "model_calls": calls.Load(), "results": rows})
		if closeErr := out.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Log(mode, "model requests", calls.Load())
	}
}
