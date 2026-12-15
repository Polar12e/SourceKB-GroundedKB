package agent

import (
	"strings"
	"testing"
)

const incomeFixture = "合并及公司利润表\n金额单位为人民币千元\n项目 附注 2025 年度 2024 年度 2025 年度 2024 年度\n合并 合并 公司 公司\n一、营业总收入 1,900 900 100 80\n其中：营业收入\n四(49),\n十八(3) 1,200 1,000 100 80\n减：营业成本 四(49) (810) (400) (80) (20)"

func TestFactLiteReplay(t *testing.T) {
	item := evidenceFromHit(groundingHit(incomeFixture))
	in := agentRunInput{question: "2025年毛利率是多少？", filters: map[string]string{"document_id": "report"}}
	for _, tc := range []struct{ mode, draft, outcome string }{
		{"off", "毛利率为20%。", ""},
		{"shadow", "毛利率为20%。", ""},
		{"enforce", "毛利率为20%。", "fact_repaired"},
		{"enforce", "毛利率为32.5%。", "fact_verified"},
		{"enforce", "毛利率为20%，上年为60%。", "fact_render"},
	} {
		h := &Handler{}
		if err := h.SetFactMode(tc.mode); err != nil {
			t.Fatal(err)
		}
		got, outcome := h.checkAnnualDraft("demo", in, tc.draft, []evidenceItem{item})
		t.Logf("mode=%s draft=%s outcome=%s replacement=%s", tc.mode, tc.draft, outcome, got.Answer)
		if outcome != tc.outcome {
			t.Fatalf("got %s want %s", outcome, tc.outcome)
		}
		if outcome != "" && (got.Status != "ok" || !strings.Contains(got.Answer, "32.50%") || !strings.Contains(got.Answer, "1200 − 810") || len(got.Citations) != 1 || got.Citations[0].Quote != item.Text) {
			t.Fatalf("bad proof %+v", got)
		}
	}
}
func TestFactLiteBinding(t *testing.T) {
	for _, tc := range []struct{ name, metric, text, want string }{
		{"growth", "营业收入同比增长率", incomeFixture, "20.00%"},
		{"decline", "营业收入同比增长率", strings.Replace(incomeFixture, "1,200", "900", 1), "-10.00%"},
		{"liabilities", "资产负债率", "本集团的资产负债率\n2025年 12 月 31 日 2024 年 12 月 31 日\n总负债 125 25\n总资产 400 50", "31.25%"},
		{"decimal tie", "毛利率", "合并利润表\n2025年度 2024年度\n营业收入 20000 8\n营业成本 19999 1", "0.01%"},
		{"wrong scope", "毛利率", strings.Replace(incomeFixture, "合并 合并 公司 公司", "公司 公司 合并 合并", 1), ""},
		{"wrong period", "毛利率", strings.Replace(incomeFixture, "2025", "2023", 1), ""},
		{"broken OCR", "毛利率", strings.Replace(incomeFixture, "1,200", "1.2.00", 1), ""},
		{"unit change", "毛利率", strings.Replace(incomeFixture, "减：", "单位：万元\n减：", 1), ""},
		{"zero divisor", "毛利率", strings.Replace(incomeFixture, "1,200", "0", 1), ""},
		{"ambiguous", "毛利率", incomeFixture + "\n营业收入 100 90 11 10", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := proveRatio(evidenceFromHit(groundingHit(tc.text)), "2025", tc.metric)
			if ok != (tc.want != "") || p.result != tc.want {
				t.Fatalf("got %+v, ok=%v", p, ok)
			}
		})
	}
}
func TestFactLiteBoundary(t *testing.T) {
	h := &Handler{}
	if h.SetFactMode("invalid") == nil {
		t.Fatal("invalid mode accepted")
	}
	if err := h.SetFactMode("enforce"); err != nil {
		t.Fatal(err)
	}
	src := evidenceFromHit(groundingHit(incomeFixture))
	other := src
	other.Page = 2
	other.Text = strings.Replace(src.Text, "1,200", "1,600", 1)
	in := agentRunInput{question: "2025年毛利率是多少？", filters: map[string]string{"document_id": "report"}}
	got, outcome := h.checkAnnualDraft("test", in, "50%", []evidenceItem{src, other})
	if outcome != "fact_conflict" || got.Status != "conflicting_evidence" {
		t.Fatalf("unexpected %+v", got)
	}
	other.DocumentID = "another"
	if _, out := h.checkAnnualDraft("test", in, "50%", []evidenceItem{src, other}); out != "" {
		t.Fatal("cross-document proof")
	}
	in.catalog = []documentSummary{{DocumentID: "report", Title: "甲方集团 2025年报", Year: 2025, DocType: "annual_report"}}
	for _, q := range []string{"乙方集团2025年毛利率是多少？", "2025年上半年毛利率是多少？", "2025年毛利率为什么下降？", "2025年末毛利率是多少？"} {
		in.question = q
		if _, out := h.checkAnnualDraft("test", in, "50%", []evidenceItem{src}); out != "" {
			t.Fatal(q)
		}
	}
}

// The draft copies the parent-company margin. Both numbers are in the source,
// but only the first two columns represent the group.
func TestFactLiteAskDemo(t *testing.T) {
	req := askRequest{Question: "2025年毛利率是多少？", Filters: map[string]string{"document_id": "report"}}
	hits := []searchHit{groundingHit(incomeFixture + "\n母公司毛利率 20%")}
	t.Logf("问题 %s\n原表\n%s", req.Question, hits[0].AnchorText)
	const draft = "2025年合并口径毛利率为20%。"
	for _, mode := range []string{"off", "shadow", "enforce"} {
		got := askWithFactMode(t, req, hits, draft, "", mode)
		t.Logf("%s → %s", mode, got.Answer)
		if got.Status != "ok" || len(got.Citations) != 1 || got.TraceID == "" {
			t.Fatalf("bad answer %+v", got)
		}
		if mode == "enforce" {
			if !strings.Contains(got.Answer, "32.50%") {
				t.Fatal("did not repair")
			}
		} else if got.Answer != draft {
			t.Fatal("baseline changed")
		}
	}
}

func TestFactLiteRestoreCitation(t *testing.T) {
	req := askRequest{Question: "2025年营业收入同比增长率是多少？", Filters: map[string]string{"document_id": "report"}}
	partial := groundingHit("营业收入 1,200 1,000 100 80")
	full := groundingHit(incomeFixture)
	full.ChunkID = "report:p2:c0"
	full.Locator.Page = 2
	got := askWithFactMode(t, req, []searchHit{partial, full}, "同比增长15%。", "", "enforce")
	if got.Status != "ok" || !strings.Contains(got.Answer, "20.00%") || len(got.Citations) != 1 || got.Citations[0].Page != 2 || got.Citations[0].Quote != incomeFixture {
		t.Fatalf("bad restoration %+v", got)
	}
	h := &Handler{factMode: "enforce"}
	for _, bad := range []string{"wrong document", "unverified"} {
		hit := full
		if bad == "wrong document" {
			hit.DocumentID = "other"
		} else {
			hit.Score = 0
		}
		in := agentRunInput{question: req.Question, filters: req.Filters, hits: []searchHit{hit}}
		if _, out := h.checkAnnualDraft("test", in, "15%", []evidenceItem{evidenceFromHit(partial)}); out != "" {
			t.Fatal(bad)
		}
	}
}

func TestExactEquation(t *testing.T) {
	for _, s := range []string{"417 − 332.143 = 85.127亿元", "120＋80＝199", "差额 4,000 - 4,111 = 111人"} {
		if !contradictoryEquation(s) {
			t.Errorf("missed %s", s)
		}
	}
	for _, s := range []string{"417.27 − 332.143 = 85.127亿元", "0.1 + 0.2 = 0.3", "4,000 - 4,111 = -111人", "12 - 5 ≈ 7", "12 - 5 = 3 + 4", "12 × 3 - 5 = 31", "12-5=7%", "-1 + 3 = 2"} {
		if contradictoryEquation(s) {
			t.Errorf("rejected %s", s)
		}
	}
}
