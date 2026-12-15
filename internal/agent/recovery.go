package agent

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A recovery rule must produce a complete answer from one contiguous source.
// The rejected draft, calculation history and dataset annotations are never inputs.
type recoveryPlan struct {
	doc      documentSummary
	topic    string
	rowLabel string
	extract  func(string) []string
}

type recoveryProof struct {
	answer string
	item   evidenceItem
}

var (
	disclosureChars  = strings.NewReplacer("調", "调", "輛", "辆", "減", "减", "價", "价", "為", "为", "達", "达", "產", "产", "轉", "转", "費", "费", "響", "响", "該", "该", "務", "务", "開", "开", "質", "质", "準", "准", "則", "则", "與", "与", "；", ";", "關", "关", "類", "类", "員", "员", "車", "车", "動", "动", "電", "电")
	reportYear       = regexp.MustCompile(`(?:19|20)\d{2}`)
	spaces           = regexp.MustCompile(`[ \t\r　]+`)
	moneyUnit        = regexp.MustCompile(`金额单位为人民币(百万元|千元|万元|元)`)
	accountingChange = regexp.MustCompile(`执行了(解释[0-9]+号)[^。]{0,160}质保费自销售费用重分类至营业成本[^。]{0,40}\n([0-9]{4})年度\n销售费用\((千元|万元|元)\)-([0-9,]+)\n营业成本\((千元|万元|元)\)([0-9,]+)(?:\n|$)`)
	pairFees         = regexp.MustCompile(`(?:^|\n)境内会计师事务所报酬\((万元|千元|元)\)([\d,.]+)\n[^\n]*(?:\n[^\n]*){0,8}\n境外会计师事务所报酬\((万元|千元|元)\)([\d,.]+)(?:\n|$)`)
	annualMargin     = regexp.MustCompile(`(?:^|。)毛利率由截至(\d{4})年12月31日止年度的(\d+(?:\.\d+)?%)(?:上升|下降|增加|减少)至截至(\d{4})年12月31日止年度的(\d+(?:\.\d+)?%)`)
	ratios           = regexp.MustCompile(`(?m)^流动比率([0-9]+(?:\.[0-9]+)?%)[^\n]*\n(?:[^\n]*\n){0,3}速动比率([0-9]+(?:\.[0-9]+)?%)`)
	delivered        = regexp.MustCompile(`汽车交付量由截至(\d{4})年12月31日止年度的[0-9,.]+辆\s*增加(\d+(?:\.\d+)?%)至截至(\d{4})年12月31日止年度的([0-9,]+)辆`)
	spendGrowth      = regexp.MustCompile(`(?:^|\n)研发开支\n研发开?支由(?:截至)?(\d{4})(年上半年|年12月31日止年度)的人民币?[0-9,.]+亿元增加(\d+(?:\.\d+)?%)至(?:截至)?(\d{4})(年上半年|年12月31日止年度)的人民币?([0-9,.]+)亿\s*元`)
	adjustedGrowth   = regexp.MustCompile(`(\d{4}年上半年),集团经调整净利润为人民\s*币?([0-9,.]+)亿元[^。]{0,20}同比增长(\d+(?:\.\d+)?%)`)
	quarterlyCash    = regexp.MustCompile(`(\d{4}年第[一二三四]季)度?的自由现金流为人民币([0-9,.]+)亿元[^。]{0,90}资本\s*开支付款人民币([0-9,.]+)亿元`)
	investment       = regexp.MustCompile(`报告期内[^。]{0,90}研发总投入达人民币([0-9,.]+)亿元`)
	// Match complete intents; a currency request, time qualifier or additional
	// subquestion that we cannot satisfy must leave the old path intact.
	requestForms   = strings.NewReplacer("各自", "分别", "分别", "", "共有", "", "是多少", "多少", "为多少", "多少", "同比增幅", "同比增长率", "较上年增长率", "同比增长率", "同比增速", "同比增长率", "与", "和", "及", "和", "、", "和")
	metricAsk      = regexp.MustCompile(`^(?:合并口径)?(营业收入|营业成本|总负债|负债合计|总资产|资产总计)多少$`)
	feesAsk        = regexp.MustCompile(`^(?:聘任的)?境内和境外会计师事务所(?:报酬|费用)多少万元$`)
	restatementAsk = regexp.MustCompile(`^(?:质保费重分类对)?([0-9]{4})年营业成本(?:为什么重述[？?,]?影响|为何重述[？?,]?影响|的影响金额|调整金额)多少$`)
	deliveriesAsk  = regexp.MustCompile(`^(?:智能电动)?汽车交付量和同比增长率多少$`)
	capitalAsk     = regexp.MustCompile(`^(第[一二三四]季)度?的?自由现金流和资本开支付款多少亿元$`)
	investmentAsk  = regexp.MustCompile(`^研发投入(?:金额)?多少(?:人民币)?$`)
	liquidityAsk   = regexp.MustCompile(`^末的?流动比率和速动比率多少$`)
)

func disclosureText(s string) string {
	return spaces.ReplaceAllString(disclosureChars.Replace(foldChineseYears(foldTraditional(s))), "")
}

// Remove an issuer only when it matches the catalog title. Unknown issuers,
// unsupported time scopes and extra requirements do not match the grammar.
func planDisclosure(q string, d documentSummary) (recoveryPlan, bool) {
	var none recoveryPlan
	if d.Year < 1900 || d.Year > 2099 || d.DocumentID == "" || d.Company == "" {
		return none, false
	}
	annual := d.DocType == "annual_report"
	if !annual && d.DocType != "interim_report" {
		return none, false
	}
	year, prior := strconv.Itoa(d.Year), strconv.Itoa(d.Year-1)
	q = strings.TrimPrefix(strings.TrimRight(disclosureText(q), "?？"), "请问")
	title := disclosureText(d.Title)
	if pos := reportYear.FindStringIndex(title); pos != nil && pos[0] > 0 {
		issuer := title[:pos[0]]
		if strings.HasPrefix(q, issuer) || strings.HasPrefix(q, year+"年度"+issuer) || strings.HasPrefix(q, year+"年末"+issuer) || strings.HasPrefix(q, year+"年"+issuer) {
			q = strings.Replace(q, issuer, "", 1)
		}
	}
	q = requestForms.Replace(q)
	plan := recoveryPlan{doc: d}
	type render func([]string) string
	set := func(topic string, pattern *regexp.Regexp, build render) {
		plan.topic = topic
		plan.extract = func(text string) []string {
			var out []string
			for _, m := range pattern.FindAllStringSubmatch(disclosureText(text), -1) {
				if a := build(m); a != "" {
					out = append(out, a)
				}
			}
			return out
		}
	}
	if ask := restatementAsk.FindStringSubmatch(q); annual && ask != nil && ask[1] == prior {
		set("reclassification", accountingChange, func(m []string) string {
			v, ok := cellAmount(m[4], false)
			if !ok || m[2] != prior || m[3] != m[5] || m[4] != m[6] {
				return ""
			}
			return fmt.Sprintf("执行%s，质保费从销售费用重分类至营业成本，%s年营业成本增加%s%s。", m[1], prior, v, m[3])
		})
		return plan, true
	}
	rest, ok := strings.CutPrefix(q, year+"年")
	if !ok {
		return none, false
	}
	rest = strings.TrimPrefix(rest, "度")
	half := strings.HasPrefix(rest, "上半年")
	period := year + "年"
	if half {
		period += "上半年"
		rest = strings.TrimPrefix(rest, "上半年")
	}
	if half && annual {
		return none, false
	}
	switch {
	case annual && metricAsk.MatchString(strings.TrimPrefix(rest, "末")):
		metric := metricAsk.FindStringSubmatch(strings.TrimPrefix(rest, "末"))[1]
		if strings.HasPrefix(rest, "末") && strings.HasPrefix(metric, "营业") {
			return none, false
		}
		plan.topic = "statement"
		plan.rowLabel = metric
		plan.extract = func(text string) []string { return statementValue(text, year, metric) }
	case annual && feesAsk.MatchString(rest):
		set("audit_fees", pairFees, func(m []string) string {
			a, ok := cellAmount(m[2], false)
			b, ok2 := cellAmount(m[4], false)
			if !ok || !ok2 || m[1] != "万元" || m[3] != m[1] {
				return ""
			}
			return fmt.Sprintf("%s境内会计师事务所报酬为%s万元，境外会计师事务所报酬为%s万元。", period, a, b)
		})
	case annual && (rest == "和"+prior+"年的整体毛利率多少" || rest == "和"+prior+"年整体毛利率多少"):
		set("annual_margin", annualMargin, func(m []string) string {
			if m[1] != prior || m[3] != year {
				return ""
			}
			return fmt.Sprintf("%s整体毛利率为%s，%s年为%s。", period, m[4], prior, m[2])
		})
		extract := plan.extract
		plan.extract = func(text string) []string {
			if !strings.Contains(disclosureText(text), "毛利及毛利率\n") {
				return nil
			}
			return extract(text)
		}
	case annual && deliveriesAsk.MatchString(rest):
		set("deliveries", delivered, func(m []string) string {
			v, ok := cellAmount(m[4], false)
			if !ok || m[1] != prior || m[3] != year {
				return ""
			}
			return fmt.Sprintf("%s汽车交付量为%s辆，同比增长%s。", period, v, m[2])
		})
	case (annual || half) && rest == "研发开支和同比增长率多少":
		set("rd_growth", spendGrowth, func(m []string) string {
			v, ok := cellAmount(m[6], false)
			if !ok || m[1] != prior || m[4] != year || m[2] != m[5] || half != (m[2] == "年上半年") {
				return ""
			}
			return fmt.Sprintf("%s研发开支为%s亿元，同比增长%s。", period, v, m[3])
		})
	case half && rest == "经调整净利润和同比增长率多少":
		set("adjusted_profit", adjustedGrowth, func(m []string) string {
			v, ok := cellAmount(m[2], false)
			if !ok || m[1] != period {
				return ""
			}
			return fmt.Sprintf("%s经调整净利润为%s亿元，同比增长%s。", period, v, m[3])
		})
	case annual && liquidityAsk.MatchString(rest):
		set("liquidity", ratios, func(m []string) string {
			return fmt.Sprintf("%s末流动比率为%s，速动比率为%s。", period, m[1], m[2])
		})
		extract := plan.extract
		plan.extract = func(text string) []string {
			if !strings.Contains(disclosureText(text), "本报告期末上年末") {
				return nil
			}
			return extract(text)
		}
	case annual && investmentAsk.MatchString(rest):
		set("rd_total", investment, func(m []string) string {
			v, ok := cellAmount(m[1], false)
			if !ok {
				return ""
			}
			return fmt.Sprintf("%s研发投入为人民币%s亿元。", period, v)
		})
	case !half && capitalAsk.MatchString(rest):
		set("quarter_cash", quarterlyCash, func(m []string) string {
			if period+capitalAsk.FindStringSubmatch(rest)[1] != m[1] {
				return ""
			}
			a, ok := cellAmount(m[2], false)
			b, ok2 := cellAmount(m[3], false)
			if !ok || !ok2 {
				return ""
			}
			return fmt.Sprintf("%s度自由现金流为%s亿元，资本开支付款为%s亿元。", m[1], a, b)
		})
	default:
		return none, false
	}
	return plan, true
}

func statementValue(text, year, metric string) []string {
	lines := strings.Split(foldTraditional(text), "\n")
	y, _ := strconv.Atoi(year)
	pair := year + "年" + strconv.Itoa(y-1) + "年"
	flow := strings.HasPrefix(metric, "营业")
	if flow {
		pair = strings.ReplaceAll(pair, "年", "年度")
	}
	unit := ""
	start := -1
	for i, line := range lines {
		line = strings.TrimSpace(line)
		lines[i] = line
		compact := disclosureText(line)
		if m := moneyUnit.FindStringSubmatch(compact); m != nil {
			if unit != "" {
				return nil
			}
			unit = m[1]
		}
		if compact == "合并合并公司公司" && i > 0 && unit != "" {
			j := i - 1
			if !flow && disclosureText(lines[j]) == strings.Repeat("12月31日", 4) {
				j--
			}
			if j < 0 || !strings.HasSuffix(disclosureText(lines[j]), pair+pair) || start != -1 {
				return nil
			}
			start = i + 1
		} else if start != -1 && (annualColumn.MatchString(line) || strings.Contains(line, "单位") || strings.Contains(line, "母公司") || strings.Contains(line, "币种")) {
			lines = lines[:i]
			break
		}
	}
	if start < 0 {
		return nil
	}
	label := metric
	if metric == "负债合计" {
		label = "总负债"
	}
	if metric == "资产总计" {
		label = "总资产"
	}
	values, _, ok := annualRow(lines, start, 4, label)
	if !ok {
		return nil
	}
	suffix := "年"
	if !flow {
		suffix += "末"
	}
	return []string{fmt.Sprintf("%s%s合并%s为%s%s。", year, suffix, metric, values[0], unit)}
}

func (p recoveryPlan) find(items []evidenceItem) ([]recoveryProof, bool) {
	var found []recoveryProof
	for _, item := range items {
		if item.DocumentID != p.doc.DocumentID || item.Page < 1 || item.LineStart < 1 || item.LineEnd-item.LineStart != strings.Count(item.Text, "\n") || len([]rune(item.Text)) > 2000 {
			continue
		}
		for _, a := range p.extract(item.Text) {
			next := recoveryProof{a, item}
			if len(found) == 0 {
				found = append(found, next)
				continue
			}
			if a != found[0].answer {
				return append(found, next), true
			}
			if len(item.Text) < len(found[0].item.Text) {
				found[0] = next
			}
		}
	}
	return found, false
}

// Recovery has a separate short budget. A page read must contain the original
// anchor verbatim at the requested location before it can restore a header.
func (h *Handler) recoverDisclosure(ctx context.Context, id string, in agentRunInput, trace *llmTrace) (answer, string) {
	if h.factMode != "enforce" && h.factMode != "shadow" || !in.hasCatalog || len(trace.evidence) == 0 {
		return answer{}, ""
	}
	// A complete, scoped annual table can also be executed without a draft.
	// Keep the normal mixed-document and conflicting-row checks.
	if a, outcome := h.checkAnnualDraft(id, in, "", trace.evidence); outcome != "" {
		if outcome == "fact_render" {
			outcome = "fact_recovered"
		}
		return a, outcome
	}
	var plan recoveryPlan
	for _, d := range in.catalog {
		if !documentMatchesFilters(d, in.filters) {
			continue
		}
		if p, ok := planDisclosure(in.question, d); ok {
			if plan.extract != nil {
				return answer{}, ""
			}
			plan = p
		}
	}
	if plan.extract == nil {
		return answer{}, ""
	}
	items := trace.evidence
	proofs, conflict := plan.find(items)
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	if len(proofs) == 0 && plan.topic == "statement" {
		for _, item := range items {
			if item.DocumentID != plan.doc.DocumentID || item.LineStart <= 1 || item.Page < 1 || !strings.Contains(foldTraditional(item.Text), plan.rowLabel) {
				continue
			}
			trace.Tools = append(trace.Tools, "recover_header")
			r, err := h.readRetrievalPage(ctx, id, readRequest{DocumentID: item.DocumentID, Page: item.Page})
			if err == nil && r.DocumentID == item.DocumentID && r.Page == item.Page && r.LineStart == 1 {
				lines := strings.Split(strings.TrimSpace(r.Text), "\n")
				if item.LineEnd <= len(lines) && item.LineEnd >= item.LineStart && strings.Join(lines[item.LineStart-1:item.LineEnd], "\n") == item.Text {
					item.Text = strings.Join(lines[:item.LineEnd], "\n")
					item.LineStart = 1
					proofs, conflict = plan.find([]evidenceItem{item})
				}
			}
			break
		}
	}
	if len(proofs) == 0 && (plan.topic == "rd_growth" || plan.topic == "adjusted_profit") {
		filters := mergeScopedFilters(map[string]string{"document_id": plan.doc.DocumentID}, in.filters)
		trace.Tools = append(trace.Tools, "recover_search")
		hits, _, err := h.searchRetrieval(ctx, id, in.question, filters, 16)
		if err == nil {
			var extra []evidenceItem
			for _, hit := range filterVerifiedHits(hits) {
				extra = append(extra, evidenceFromHit(hit))
			}
			proofs, conflict = plan.find(extra)
		}
	}
	status := "no_proof"
	var result answer
	if conflict {
		status = "conflict"
		result = answer{Status: "conflicting_evidence", Answer: "同一报告内存在相互冲突的披露，无法确定答案。", Citations: h.citationsFor([]evidenceItem{proofs[0].item, proofs[1].item})}
	} else if len(proofs) == 1 {
		status = "recovered"
		result = answer{Status: "ok", Answer: proofs[0].answer, Citations: h.citationsFor([]evidenceItem{proofs[0].item})}
	}
	slog.Info("fact recovery", "trace_id", id, "mode", h.factMode, "topic", plan.topic, "decision", status, "document_id", plan.doc.DocumentID)
	if h.factMode == "shadow" || status == "no_proof" {
		return answer{}, ""
	}
	return result, "fact_" + status
}
