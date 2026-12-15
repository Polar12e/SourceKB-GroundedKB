package agent

import (
	"fmt"
	"log/slog"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// SetFactMode configures a post-generation check. Shadow never changes the
// answer or the original validator's inputs, including the evidence pool.
func (h *Handler) SetFactMode(mode string) error {
	switch mode {
	case "off", "shadow", "enforce":
		h.factMode = mode
		return nil
	default:
		return fmt.Errorf("FACT_ENGINE_MODE must be off, shadow or enforce")
	}
}

var (
	annualAsk    = regexp.MustCompile(`^([\p{Han}]{2,24}(?:集团|公司|控股))?((?:19|20)[0-9]{2})年(度|末)?的?(?:合并口径|整体)?(毛利率|资产负债率|营业收入同比增长率|营业收入同比增长)(?:是|为)?(?:多少)?[?？]?$`)
	annualColumn = regexp.MustCompile(`((?:19|20)[0-9]{2})年(度|12月31日)?`)
	metricRow    = regexp.MustCompile(`^(?:[一二三四五六七八九十]+、|其中[:：]|减[:：])?(营业收入|营业成本|总负债|负债合计|总资产|资产总计)\s*(.*)$`)
	rowNote      = regexp.MustCompile(`^(?:[一二三四五六七八九十]+\([0-9]+\),?\s*)+`)
	amountCell   = regexp.MustCompile(`^(?:[0-9]+|[0-9]{1,3}(?:,[0-9]{3})+)(?:\.[0-9]+)?$`)
	draftPercent = regexp.MustCompile(`[-+]?[0-9]+(?:\.[0-9]+)?[%％]`)
)

type ratioProof struct {
	source, conflict    evidenceItem
	left, right         string
	leftLine, rightLine int
	result, formula     string
}

func cellAmount(s string, cost bool) (string, bool) {
	if cost && strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		s = s[1 : len(s)-1]
	}
	if len(s) > 40 || !amountCell.MatchString(s) {
		return "", false
	}
	return strings.ReplaceAll(s, ",", ""), true
}

// Bind only an entire two-year row, never the first number after a keyword.
// Four-column statements must explicitly label group and parent columns.
func annualRow(lines []string, start, width int, metric string) ([]string, int, bool) {
	var values []string
	var row int
	for i := start; i < len(lines); i++ {
		match := metricRow.FindStringSubmatch(lines[i])
		if match == nil {
			continue
		}
		label := match[1]
		if label == "负债合计" {
			label = "总负债"
		}
		if label == "资产总计" {
			label = "总资产"
		}
		if label != metric {
			continue
		}
		if values != nil {
			return nil, 0, false
		}
		tail := match[2]
		j := i
		for {
			tail = rowNote.ReplaceAllString(tail, "")
			if tail != "" || j+1 >= len(lines) || j-i >= 2 {
				break
			}
			j++
			tail = lines[j]
		}
		cells := strings.Fields(tail)
		if len(cells) != width {
			return nil, 0, false
		}
		for _, cell := range cells[:2] {
			value, ok := cellAmount(cell, metric == "营业成本")
			if !ok {
				return nil, 0, false
			}
			values = append(values, value)
		}
		row = j
	}
	return values, row, values != nil
}

// Narrow table grammar: one annual header, one scope, two periods, no
// intervening section or unit change. Ratios cancel the common table scale.
func proveRatio(item evidenceItem, year, metric string) (ratioProof, bool) {
	var empty ratioProof
	lines := strings.Split(foldChineseYears(foldTraditional(item.Text)), "\n")
	if item.DocumentID == "" || item.Page < 1 || item.LineStart < 1 || len(lines) != item.LineEnd-item.LineStart+1 || len([]rune(item.Text)) > 2000 {
		return empty, false
	}
	start, width := 0, 0
	y, _ := strconv.Atoi(year)
	prior := strconv.Itoa(y - 1)
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
		compact := strings.Join(strings.Fields(line), "")
		cols := annualColumn.FindAllStringSubmatch(compact, -1)
		if len(cols) != 2 && len(cols) != 4 {
			continue
		}
		prefix := annualColumn.ReplaceAllString(compact, "")
		if prefix != "" && prefix != "项目" && prefix != "项目附注" {
			continue
		}
		if width != 0 {
			return empty, false
		}
		for j, col := range cols {
			if col[1] != []string{year, prior}[j%2] || col[2] != cols[0][2] {
				return empty, false
			}
		}
		if (cols[0][2] == "12月31日" && metric != "资产负债率") || (cols[0][2] == "度" && metric == "资产负债率") {
			return empty, false
		}
		start, width = i+1, len(cols)
	}
	if width == 0 || start >= len(lines) {
		return empty, false
	}
	if width == 4 {
		if strings.Join(strings.Fields(lines[start]), "") != "合并合并公司公司" {
			return empty, false
		}
		start++
	} else {
		heading := strings.Join(lines[:start], "")
		if !strings.Contains(heading, "合并利润表") && !strings.Contains(heading, "合并资产负债表") && !strings.Contains(heading, "本集团的资产负债率") {
			return empty, false
		}
		if strings.Contains(heading, "母公司") {
			return empty, false
		}
	}
	for i := start; i < len(lines); i++ {
		if annualColumn.MatchString(lines[i]) || extractHeaderUnit(lines[i]) != "" || strings.Contains(lines[i], "单位") || strings.Contains(lines[i], "母公司") || strings.Contains(lines[i], "币种") {
			lines = lines[:i]
			break
		}
	}
	lhs, rhs := "营业收入", "营业成本"
	if metric == "资产负债率" {
		lhs, rhs = "总负债", "总资产"
	}
	a, ai, ok := annualRow(lines, start, width, lhs)
	if !ok {
		return empty, false
	}
	b, bi := a, ai
	if strings.HasPrefix(metric, "营业收入同比") {
		b = a[1:]
	} else {
		b, bi, ok = annualRow(lines, start, width, rhs)
		if !ok {
			return empty, false
		}
	}
	p := ratioProof{source: item, left: a[0], right: b[0], leftLine: item.LineStart + ai, rightLine: item.LineStart + bi}
	x, _ := new(big.Rat).SetString(p.left)
	z, _ := new(big.Rat).SetString(p.right)
	num, den := x, z
	switch metric {
	case "毛利率":
		num, den = new(big.Rat).Sub(x, z), x
		p.formula = fmt.Sprintf("（营业收入 − 营业成本）÷ 营业收入 =（%s − %s）÷ %s", p.left, p.right, p.left)
	case "资产负债率":
		p.formula = fmt.Sprintf("总负债 ÷ 总资产 = %s ÷ %s", p.left, p.right)
	default:
		num = new(big.Rat).Sub(x, z)
		p.formula = fmt.Sprintf("（本年营业收入 − 上年营业收入）÷ 上年营业收入 =（%s − %s）÷ %s", p.left, p.right, p.right)
	}
	if den.Sign() == 0 {
		return empty, false
	}
	pct := new(big.Rat).Quo(num, den)
	p.result = pct.Mul(pct, big.NewRat(100, 1)).FloatString(2) + "%"
	return p, true
}

func (h *Handler) checkAnnualDraft(requestID string, input agentRunInput, draft string, chosen []evidenceItem) (answer, string) {
	if h.factMode != "shadow" && h.factMode != "enforce" {
		return answer{}, ""
	}
	q := annualAsk.FindStringSubmatch(strings.Join(strings.Fields(foldTraditional(input.question)), ""))
	if q == nil || len(chosen) == 0 {
		return answer{}, ""
	}
	company, year, metric := q[1], q[2], q[4]
	if q[3] == "末" && metric != "资产负债率" {
		return answer{}, ""
	}
	if metric == "营业收入同比增长" {
		metric = "营业收入同比增长率"
	}
	doc := chosen[0].DocumentID
	proof, decision, origin := findAnnualProof(input, chosen, company, year, metric)
	if decision == "render" {
		claims := draftPercent.FindAllString(draft, -1)
		if len(claims) == 1 && len(claims[0]) <= 40 {
			claim, valid := new(big.Rat).SetString(strings.TrimRight(claims[0], "%％"))
			if valid && claim.FloatString(2)+"%" == proof.result {
				decision = "verified"
			} else {
				decision = "repaired"
			}
		}
	}
	slog.Info("fact check", "trace_id", requestID, "mode", h.factMode, "metric", metric, "year", year, "decision", decision,
		"source", origin, "document_id", doc, "page", proof.source.Page, "left_line", proof.leftLine, "right_line", proof.rightLine)
	if h.factMode == "shadow" {
		return answer{}, ""
	}
	switch decision {
	case "conflict":
		return answer{Status: "conflicting_evidence", Answer: "引用的合并报表数据不一致，无法确认该比率。", Citations: h.citationsFor([]evidenceItem{proof.source, proof.conflict})}, "fact_conflict"
	case "verified", "repaired", "render":
		text := fmt.Sprintf("%s%s年合并口径%s为%s。按同表原值计算，%s。", company, year, metric, proof.result, proof.formula)
		return answer{Status: "ok", Answer: text, Citations: h.citationsFor([]evidenceItem{proof.source})}, "fact_" + decision
	}
	return answer{}, ""
}

// Never join rows across citations. If the model cited a partial table,
// try verified initial hits from the same document, without another search.
func findAnnualProof(input agentRunInput, chosen []evidenceItem, company, year, metric string) (ratioProof, string, string) {
	doc := chosen[0].DocumentID
	var proof ratioProof
	if !annualScope(input, doc, company, year) {
		return proof, "unscoped", "none"
	}
	for _, item := range chosen {
		if item.DocumentID != doc {
			return proof, "mixed_documents", "none"
		}
	}
	candidates := chosen
	for _, origin := range []string{"cited", "initial"} {
		if origin == "initial" {
			candidates = nil
			for _, hit := range input.hits {
				if hit.DocumentID == doc && verifyHit(hit) {
					candidates = append(candidates, evidenceFromHit(hit))
				}
			}
		}
		for _, item := range candidates {
			p, ok := proveRatio(item, year, metric)
			if !ok {
				continue
			}
			if proof.result != "" && (proof.left != p.left || proof.right != p.right) {
				proof.conflict = item
				return proof, "conflict", origin
			}
			proof = p
		}
		if proof.result != "" {
			return proof, "render", origin
		}
	}
	return proof, "no_proof", "none"
}

// Require an explicit caller scope or an issuer bound to the document catalog.
// A company mentioned incidentally in a footnote cannot establish ownership.
func annualScope(input agentRunInput, doc, company, year string) bool {
	filters := input.filters
	if y := filters["year"]; y != "" && y != year {
		return false
	}
	if id := filters["document_id"]; id != "" && id != doc {
		return false
	}
	if kind := filters["doc_type"]; kind != "" && kind != "annual_report" {
		return false
	}
	scoped := filters["company"] != "" || filters["document_id"] != ""
	for _, d := range input.catalog {
		if d.DocumentID != doc {
			continue
		}
		if (d.DocType != "" && d.DocType != "annual_report") || (d.Year != 0 && strconv.Itoa(d.Year) != year) {
			return false
		}
		if c := filters["company"]; c != "" && c != d.Company {
			return false
		}
		if company != "" {
			return strings.HasPrefix(foldTraditional(strings.TrimSpace(d.Title)), company)
		}
		return scoped || len(input.catalog) == 1
	}
	return !input.hasCatalog && company == "" && scoped
}

// Audit only standalone, exact two-term +/- equations. Approximation, ratios,
// chained expressions and conversions with units inside the equation are
// outside this grammar. Never evaluate model text as executable code.
var exactEquation = regexp.MustCompile(`([0-9][0-9,.]*)\s*([-+])\s*([0-9][0-9,.]*)\s*=\s*(-?[0-9][0-9,.]*)`)

func contradictoryEquation(text string) bool {
	text = strings.NewReplacer("−", "-", "＝", "=", "＋", "+", "－", "-").Replace(text)
	for _, loc := range exactEquation.FindAllStringSubmatchIndex(text, -1) {
		before := strings.TrimSpace(text[:loc[0]])
		after := strings.TrimSpace(text[loc[1]:])
		// Avoid matching a suffix of a longer calculation.
		if strings.ContainsAny(lastRune(before), "+-*/×÷^.,0123456789") || strings.ContainsAny(firstRune(after), "+-*/×÷^0123456789%％") {
			continue
		}
		var operands [3]*big.Rat
		for j, k := range []int{2, 6, 8} {
			raw := text[loc[k]:loc[k+1]]
			v, ok := cellAmount(strings.TrimPrefix(raw, "-"), false)
			if !ok {
				break
			}
			operands[j], _ = new(big.Rat).SetString(v)
			if strings.HasPrefix(raw, "-") {
				operands[j].Neg(operands[j])
			}
		}
		if operands[2] == nil {
			continue
		}
		if text[loc[4]:loc[5]] == "-" {
			operands[1].Neg(operands[1])
		}
		if new(big.Rat).Add(operands[0], operands[1]).Cmp(operands[2]) != 0 {
			return true
		}
	}
	return false
}

func lastRune(text string) string {
	r, _ := utf8.DecodeLastRuneInString(text)
	return string(r)
}
func firstRune(text string) string {
	r, _ := utf8.DecodeRuneInString(text)
	return string(r)
}
