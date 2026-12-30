package agent

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	quantityPattern  = regexp.MustCompile(`(-?[0-9][0-9,]*(?:\.[0-9]+)?)\s*(个百分点|个百分點|百分點|百分点|百万美元|百萬美元|千美元|万美元|萬美元|亿美元|億美元|美元|百萬港元|百万港元|萬港元|万港元|億港元|亿港元|港元|百万元|百萬元|千元|万元|萬元|亿元|億元|元|千片|[万萬]片|片|[千万萬]人|人|[千万萬][辆輛]|[辆輛]|[千万萬]台|台|[%％])?`)
	unitPattern      = regexp.MustCompile(`(亿美元|億美元|百[万萬]美元|[万萬]美元|千美元|美元|[亿億]港元|百[万萬]港元|[万萬]港元|港元|[亿億]元|百[万萬]元|[万萬]元|千元|元)`)
	bareUnitPattern  = regexp.MustCompile(`(亿美元|億美元|百[万萬]美元|[万萬]美元|千美元|美元|[亿億]港元|百[万萬]港元|[万萬]港元|港元|[亿億]元|百[万萬]元|[万萬]元|千元|元|百[万萬]|[万萬])`)
	countUnitPattern = regexp.MustCompile(`^(千片|[万萬]片|片|[千万萬]人|人|[千万萬][辆輛]|[辆輛]|[千万萬]台|台)`)
	yearPattern      = regexp.MustCompile(`(?:19|20)[0-9]{2}\s*(?:年|旧版|新版|版|现行)`)
	columnYear       = regexp.MustCompile(`^((?:19|20)[0-9]{2})\s*年(?:度)?$`)
	tableCell        = regexp.MustCompile(`^-?[0-9][0-9,]*(?:\.[0-9]+)?$`)
	tableNote        = regexp.MustCompile(`^(?:附注\s*)?[一二三四五六七八九十]+[、.][0-9]+$`)
	issuerPattern    = regexp.MustCompile(`^[\p{Han}A-Za-z·]{1,24}?(?:股份有限公司|有限责任公司|有限公司|公司|集团|銀行|银行)`)

	traditionalReplacer = strings.NewReplacer(
		"發", "发", "開", "开", "業", "业", "務", "务", "網", "网", "聯", "联", "聨", "联",
		"機", "机", "電", "电", "動", "动", "車", "车", "產", "产", "銷", "销", "額", "额",
		"營", "营", "總", "总", "潤", "润", "淨", "净", "損", "损", "費", "费", "資", "资",
		"負", "负", "債", "债", "權", "权", "擁", "拥", "屬", "属", "於", "于", "應", "应",
		"佔", "占", "帳", "账", "賬", "账", "戶", "户", "數", "数", "計", "计", "單", "单",
		"幣", "币", "種", "种", "萬", "万", "億", "亿", "％", "%", "視", "视", "頻", "频",
		"樂", "乐", "會", "会", "員", "员", "終", "终", "躍", "跃", "傳", "传", "體", "体",
		"廣", "广", "稅", "税", "舊", "旧", "攤", "摊", "經", "经", "調", "调", "報", "报",
		"實", "实", "現", "现", "較", "较", "長", "长", "減", "减", "達", "达", "創", "创",
		"歷", "历", "流", "流", "價", "价", "股", "股", "團", "团", "國", "国", "際", "际",
		"騰", "腾", "訊", "讯", "銀", "银", "製", "制", "導", "导", "積", "积", "碩", "硕",
		"學", "学", "結", "结", "構", "构", "內", "内", "處", "处", "師", "师", "勞", "劳",
		"別", "别", "與", "与", "常", "常", "歸", "归", "來", "来", "購", "购", "預", "预",
		"項", "项", "採", "采", "儲", "储", "備", "备", "設", "设", "約", "约", "綜", "综",
		"財", "财", "註", "注", "頁", "页", "條", "条", "關", "关", "當", "当", "則", "则",
		"準", "准", "確", "确", "對", "对", "統", "统", "給", "给", "為", "为", "無", "无",
		"問", "问", "題", "题", "說", "说", "顯", "显", "變", "变", "點", "点", "標", "标",
		"記", "记", "錄", "录", "轉", "转", "虧", "亏", "補", "补", "貼", "贴", "裝", "装",
		"鐵", "铁", "廠", "厂", "礦", "矿", "貨", "货", "運", "运", "類", "类", "組", "组",
		"織", "织", "並", "并", "個", "个", "隻", "只", "輛", "辆", "台", "台", "吋", "寸",
		"（", "(", "）", ")", "：", ":", "，", ",",
	)
)

func foldTraditional(text string) string {
	return traditionalReplacer.Replace(text)
}

func extractHeaderUnit(line string) string {
	trimmed := strings.TrimSpace(foldTraditional(line))
	if trimmed == "" {
		return ""
	}
	isHeader := strings.Contains(trimmed, "单位") ||
		strings.Contains(trimmed, "币种") ||
		strings.Contains(trimmed, "另有指明") ||
		strings.Contains(trimmed, "除非另有") ||
		strings.Contains(trimmed, "计值") ||
		strings.Contains(trimmed, "金额") ||
		(strings.Contains(trimmed, "列示") && unitPattern.MatchString(trimmed))
	if !isHeader {
		// Standalone unit header such as "千美元" or "(百万元)" or "(人民百万元)"
		compact := strings.TrimPrefix(strings.TrimSuffix(trimmed, ")"), "(")
		compact = strings.TrimPrefix(strings.TrimPrefix(compact, "人民币"), "人民")
		if matched := bareUnitPattern.FindString(compact); matched == compact {
			return matched
		}
		return ""
	}
	if u := unitPattern.FindString(trimmed); u != "" {
		return u
	}
	return bareUnitPattern.FindString(trimmed)
}

type unit struct {
	dimension string
	scale     float64
}

func measurementUnit(label string) unit {
	label = strings.NewReplacer("萬", "万", "億", "亿", "％", "%", "點", "点", "輛", "辆").Replace(label)
	switch label {
	case "":
		return unit{scale: 1}
	case "%":
		return unit{"percent", 1}
	case "个百分点", "百分点":
		return unit{"percentage_point", 1}
	}
	for _, noun := range []string{"片", "人", "辆", "台"} {
		if strings.HasSuffix(label, noun) {
			scale := 1.0
			if strings.HasPrefix(label, "万") {
				scale = 1e4
			} else if strings.HasPrefix(label, "千") {
				scale = 1e3
			}
			return unit{"count:" + noun, scale}
		}
	}
	dimension := "CNY"
	if strings.HasSuffix(label, "美元") {
		dimension = "USD"
	} else if strings.HasSuffix(label, "港元") {
		dimension = "HKD"
	}
	for _, scale := range []struct {
		prefix string
		value  float64
	}{{"亿", 1e8}, {"百万", 1e6}, {"万", 1e4}, {"千", 1e3}} {
		if strings.HasPrefix(label, scale.prefix) {
			return unit{dimension, scale.value}
		}
	}
	return unit{dimension, 1}
}

func scaleFactorsForDimension(dimension string) []float64 {
	switch {
	case dimension == "CNY" || dimension == "USD" || dimension == "HKD":
		return []float64{1, 1e3, 1e4, 1e6, 1e8}
	case strings.HasPrefix(dimension, "count:"):
		return []float64{1, 1e3, 1e4}
	default:
		return nil
	}
}

func extractUnitLabel(tail string) string {
	if u := unitPattern.FindStringIndex(tail); u != nil && u[0] == 0 {
		return tail[u[0]:u[1]]
	}
	if u := countUnitPattern.FindStringIndex(tail); u != nil {
		matched := tail[u[0]:u[1]]
		if matched != "人" || (!strings.HasPrefix(tail, "人民") && !strings.HasPrefix(tail, "人均")) {
			return matched
		}
	}
	switch {
	case strings.HasPrefix(tail, "亿") || strings.HasPrefix(tail, "億"):
		return "亿元"
	case strings.HasPrefix(tail, "万") || strings.HasPrefix(tail, "萬"):
		return "万元"
	case strings.HasPrefix(tail, "%") || strings.HasPrefix(tail, "％"):
		return "%"
	case strings.HasPrefix(tail, "个百分点") || strings.HasPrefix(tail, "个百分點") || strings.HasPrefix(tail, "個百分點"):
		return "个百分点"
	case strings.HasPrefix(tail, "百分点") || strings.HasPrefix(tail, "百分點"):
		return "百分点"
	default:
		return ""
	}
}

type quantity struct {
	raw   string
	value float64
	label string
}

func quantities(text string) []quantity {
	var values []quantity
	for _, match := range quantityPattern.FindAllStringSubmatchIndex(text, -1) {
		if after := strings.TrimSpace(text[match[3]:]); strings.HasPrefix(after, "年") || strings.HasPrefix(after, "版") || strings.HasPrefix(after, "旧版") {
			continue
		}
		raw := text[match[2]:match[3]]
		value, ok := parseNumber(raw)
		if !ok {
			continue
		}
		label := ""
		if match[4] != -1 {
			candidate := text[match[4]:match[5]]
			rest := text[match[5]:]
			if candidate != "人" || (!strings.HasPrefix(rest, "民") && !strings.HasPrefix(rest, "均")) {
				label = candidate
			}
		}
		values = append(values, quantity{raw, value, label})
	}
	return values
}

var financialMetrics = [][]string{
	{"营业收入", "營業收入"},
	{"营业总收入", "營業總收入", "总收入", "總收入", "总营收", "總營收"},
	{"研发费用", "研發費用", "研究及开发费用", "研究及開發費用"},
	{"归属于母公司股东净利润", "歸屬於母公司股東淨利潤", "归母净利润", "歸母淨利潤"},
}

func mentionedYears(text string) []string {
	var years []string
	for _, match := range yearPattern.FindAllString(foldChineseYears(text), -1) {
		year := match[:4]
		if len(years) == 0 || years[len(years)-1] != year {
			years = append(years, year)
		}
	}
	return years
}

type financialIntent struct {
	metric []string
	issuer string
	year   string
	prior  string
	unit   string
}

func financialQuestion(question string) (financialIntent, bool) {
	var intent financialIntent
	years := mentionedYears(question)
	if len(years) == 0 {
		return intent, false
	}
	for _, skip := range []string{"为什么", "为何", "原因", "分别", "占比", "比例", "比重", "毛利率", "净利率", "资产负债率", "研发", "多出", "高出", "差额"} {
		if strings.Contains(question, skip) {
			return intent, false
		}
	}
	for _, metric := range financialMetrics {
		if metricPosition(question, metric) == -1 {
			continue
		}
		if intent.metric != nil {
			return intent, false
		}
		intent.metric = metric
	}
	if intent.metric == nil {
		return intent, false
	}
	intent.issuer = issuerPattern.FindString(question)
	intent.year = years[0]
	intent.unit = unitPattern.FindString(question)
	if strings.Contains(question, "同比") {
		year, _ := strconv.Atoi(intent.year)
		intent.prior = strconv.Itoa(year - 1)
		if len(years) > 1 {
			intent.prior = years[1]
		}
	} else if len(years) != 1 {
		return financialIntent{}, false
	}
	return intent, true
}

func metricPosition(text string, aliases []string) int {
	for _, alias := range aliases {
		if index := strings.Index(text, alias); index >= 0 {
			return index + len(alias)
		}
	}
	return -1
}

type financialFact struct {
	quantity
	evidence evidenceItem
	issuer   string
}

func financialFacts(items []evidenceItem, intent financialIntent, year string) []financialFact {
	var facts []financialFact
	for _, item := range items {
		var headerUnit string
		var columns []string
		issuer := issuerPattern.FindString(item.Title)
		lines := strings.Split(foldChineseYears(item.Text), "\n")
		for index, raw := range lines {
			line := strings.TrimSpace(raw)
			if u := extractHeaderUnit(line); u != "" {
				headerUnit = u
				if strings.HasPrefix(line, "单位") || strings.HasPrefix(line, "單位") || strings.Contains(line, "金额单位") {
					columns = nil
				}
				continue
			}
			if strings.HasPrefix(line, "币种") || strings.HasPrefix(line, "幣種") {
				if currency := unitPattern.FindString(line); currency == "美元" || currency == "港元" {
					headerUnit = strings.TrimSuffix(headerUnit, "元") + currency
				}
				continue
			}
			if strings.Contains(line, "报告") || strings.Contains(line, "報告") {
				if named := issuerPattern.FindString(line); named != "" {
					issuer = named
				}
			}
			if yearColumn := columnYear.FindStringSubmatch(line); yearColumn != nil {
				if index == 0 || !columnYear.MatchString(strings.TrimSpace(lines[index-1])) {
					columns = nil
				}
				columns = append(columns, yearColumn[1])
				continue
			}
			if rowYears := mentionedYears(line); len(rowYears) >= 2 && (strings.Contains(line, "项目") || strings.Contains(line, "年度") || strings.Contains(line, "截至")) {
				columns = rowYears
				continue
			}
			rowIssuer := issuer
			if named := issuerPattern.FindString(line); named != "" {
				rowIssuer = named
			}
			if !compatibleIssuer(intent.issuer, rowIssuer) {
				continue
			}
			if value, ok := columnQuantity(line, lines[index+1:], intent.metric, columns, year, headerUnit); ok {
				facts = append(facts, financialFact{value, item, rowIssuer})
			} else if value, ok := horizontalRowQuantity(line, lines[index+1:], intent.metric, columns, year, headerUnit); ok {
				facts = append(facts, financialFact{value, item, rowIssuer})
			}
			// Compact statements can repeat the period while sharing the metric label on the same line.
			continuesMetric := false
			for _, part := range strings.FieldsFunc(line, func(r rune) bool { return r == '；' || r == '。' }) {
				part = strings.TrimSpace(part)
				position := metricPosition(part, intent.metric)
				if position == -1 && continuesMetric {
					if period := yearPattern.FindStringIndex(part); period != nil && period[0] == 0 {
						if amount := quantityPattern.FindStringIndex(strings.TrimSpace(part[period[1]:])); amount != nil && amount[0] == 0 {
							position = period[1]
						}
					}
				}
				continuesMetric = position != -1
				if continuesMetric && !strings.Contains(part, "某一时点") && !strings.Contains(part, "某一时段") {
					if value, ok := lineQuantity(part, position, year, headerUnit); ok {
						facts = append(facts, financialFact{value, item, rowIssuer})
					}
				}
			}
		}
	}
	return facts
}

func extractCellTokens(text string) []string {
	var cells []string
	for _, field := range strings.Fields(text) {
		cell := strings.TrimSpace(field)
		if cell == "-" || cell == "—" || tableCell.MatchString(cell) {
			cells = append(cells, cell)
		}
	}
	return cells
}

func horizontalRowQuantity(line string, following, aliases, columns []string, year, label string) (quantity, bool) {
	column := -1
	for i, candidate := range columns {
		if candidate == year {
			column = i
			break
		}
	}
	if column == -1 || len(columns) < 2 || label == "" {
		return quantity{}, false
	}
	pos := metricPosition(line, aliases)
	if pos == -1 {
		return quantity{}, false
	}
	cells := extractCellTokens(line[pos:])
	if len(cells) < len(columns) {
		for i := 0; i < min(2, len(following)); i++ {
			next := strings.TrimSpace(following[i])
			if next == "" {
				continue
			}
			if strings.Contains(next, "。") {
				break
			}
			candidate := extractCellTokens(next)
			if len(candidate) >= len(columns) {
				cells = candidate
				break
			}
		}
	}
	if len(cells) < len(columns) || column >= len(cells) {
		return quantity{}, false
	}
	raw := cells[column]
	if raw == "-" || raw == "—" {
		return quantity{}, false
	}
	value, ok := parseNumber(raw)
	return quantity{raw, value, label}, ok
}

func columnQuantity(line string, following, aliases, columns []string, year, label string) (quantity, bool) {
	column := -1
	for i, candidate := range columns {
		if candidate == year {
			column = i
			break
		}
	}
	if column == -1 || len(columns) < 2 || label == "" || metricPosition(line, aliases) != len(line) {
		return quantity{}, false
	}
	if len(following) > 0 && tableNote.MatchString(strings.TrimSpace(following[0])) {
		following = following[1:]
	}
	if len(following) < len(columns) {
		return quantity{}, false
	}
	for _, cell := range following[:len(columns)] {
		cell = strings.TrimSpace(cell)
		if cell != "-" && cell != "—" && !tableCell.MatchString(cell) {
			return quantity{}, false
		}
	}
	if len(following) > len(columns) && tableCell.MatchString(strings.TrimSpace(following[len(columns)])) {
		return quantity{}, false
	}
	raw := strings.TrimSpace(following[column])
	value, ok := parseNumber(raw)
	return quantity{raw, value, label}, ok
}

func lineQuantity(line string, position int, year, headerUnit string) (quantity, bool) {
	years := mentionedYears(line)
	if len(years) != 1 || years[0] != year {
		return quantity{}, false
	}
	values := quantities(line[position:])
	if len(values) == 0 {
		return quantity{}, false
	}
	value := values[0]
	if value.label == "" {
		value.label = headerUnit
	}
	kind := measurementUnit(value.label).dimension
	if kind == "percent" || kind == "percentage_point" {
		return quantity{}, false
	}
	return value, true
}

func uniqueFinancialFact(facts []financialFact) (financialFact, bool) {
	var first financialFact
	if len(facts) == 0 {
		return first, false
	}
	first = facts[0]
	reference := measurementUnit(first.label)
	for _, other := range facts[1:] {
		u := measurementUnit(other.label)
		if !sameIssuer(first, other) || u.dimension != reference.dimension || !nearlyEqual(other.value*u.scale, first.value*reference.scale) {
			return financialFact{}, false
		}
	}
	return first, true
}

func compatibleIssuer(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	na, nb := foldTraditional(a), foldTraditional(b)
	return na == nb || strings.HasPrefix(na, nb) || strings.HasPrefix(nb, na)
}

func sameIssuer(a, b financialFact) bool {
	if a.issuer != "" && b.issuer != "" {
		return compatibleIssuer(a.issuer, b.issuer)
	}
	return a.evidence.DocumentID == b.evidence.DocumentID
}

func sameQuantity(claim, source quantity) bool {
	dest, origin := measurementUnit(claim.label), measurementUnit(source.label)
	if origin.dimension != dest.dimension {
		return false
	}
	if origin.scale == dest.scale {
		return nearlyEqual(claim.value, source.value)
	}
	return roundedMatch(claim.raw, claim.value, source.value*origin.scale/dest.scale)
}

func validateFinancialAnswer(intent financialIntent, reply string, items []evidenceItem) error {
	return validateFinancialAnswerWithTools(intent, reply, items, nil)
}

func validateFinancialAnswerWithTools(intent financialIntent, reply string, items []evidenceItem, toolNumbers []float64) error {
	if metricPosition(reply, intent.metric) == -1 {
		for _, metric := range financialMetrics {
			if metricPosition(reply, metric) >= 0 {
				return fmt.Errorf("answer names a different financial metric")
			}
		}
	}
	if issuer := issuerPattern.FindString(reply); issuer != "" {
		if !compatibleIssuer(intent.issuer, issuer) {
			return fmt.Errorf("answer names a different issuer")
		}
		if intent.issuer == "" {
			intent.issuer = issuer
		}
	}
	fact, ok := uniqueFinancialFact(financialFacts(items, intent, intent.year))
	if !ok {
		return fmt.Errorf("missing cited evidence for the financial metric and period")
	}
	claims := quantities(foldChineseYears(reply))
	if len(claims) == 0 {
		return fmt.Errorf("answer is missing the requested financial amount")
	}
	if intent.prior != "" {
		percent, prior, ok := financialGrowth(items, intent, fact)
		if !ok {
			return fmt.Errorf("missing compatible operands for the year-over-year comparison")
		}
		found := false
		for _, claim := range claims {
			if measurementUnit(claim.label).dimension == "percent" {
				if claim.value > 0 && strings.Contains(reply, "下降") {
					claim.value = -claim.value
				}
				if !roundedMatch(claim.raw, claim.value, percent) {
					return fmt.Errorf("reported percentage does not match the cited periods")
				}
				found = true
				continue
			}
			if claim.label != "" && !sameQuantity(claim, fact.quantity) && !sameQuantity(claim, prior.quantity) {
				return fmt.Errorf("reported amount does not match the cited comparison operands")
			}
		}
		if !found {
			return fmt.Errorf("answer is missing the requested comparison result")
		}
		for clause := range strings.FieldsFuncSeq(reply, func(r rune) bool { return strings.ContainsRune("，；。\n", r) }) {
			periods := mentionedYears(clause)
			position := metricPosition(clause, intent.metric)
			if len(periods) != 1 || position == -1 {
				continue
			}
			expected := fact
			if periods[0] == intent.prior {
				expected = prior
			} else if periods[0] != intent.year {
				return fmt.Errorf("answer names a different financial period")
			}
			if value, ok := lineQuantity(clause, position, periods[0], ""); ok && value.label != "" && !sameQuantity(value, expected.quantity) {
				return fmt.Errorf("answer attributes a comparison operand to the wrong period")
			}
		}
		return nil
	}
	if years := mentionedYears(reply); len(years) > 0 {
		hasTargetYear := false
		for _, y := range years {
			if y == intent.year {
				hasTargetYear = true
				break
			}
		}
		if !hasTargetYear {
			return fmt.Errorf("answer names a different financial period")
		}
		if len(years) == 1 {
			for _, claim := range claims {
				if intent.unit != "" && measurementUnit(claim.label) != measurementUnit(intent.unit) {
					return fmt.Errorf("answer unit does not match the question")
				}
				if !sameQuantity(claim, fact.quantity) {
					return fmt.Errorf("answer value or unit does not match the cited financial row")
				}
			}
			return nil
		}
		// When comparative periods are also mentioned alongside intent.year,
		// verify at least one primary claim matches fact.quantity and all
		// numbers/years in reply appear in the cited evidence.
		matchedPrimary := false
		for _, claim := range claims {
			if sameQuantity(claim, fact.quantity) {
				if intent.unit == "" || measurementUnit(claim.label) == measurementUnit(intent.unit) {
					matchedPrimary = true
					break
				}
			}
		}
		if !matchedPrimary {
			return fmt.Errorf("answer value or unit does not match the cited financial row")
		}
		var citedBuilder strings.Builder
		for _, item := range items {
			citedBuilder.WriteByte('\n')
			citedBuilder.WriteString(item.Text)
		}
		groundedText := citedBuilder.String() + "\n" + foldChineseDates(foldTraditional(citedBuilder.String()))
		for _, loc := range numberPattern.FindAllStringIndex(reply, -1) {
			number := reply[loc[0]:loc[1]]
			tail := strings.TrimSpace(reply[loc[1]:])
			unitLabel := extractUnitLabel(tail)
			if !numberSupportedWithUnit(number, unitLabel, groundedText, items, toolNumbers) {
				return fmt.Errorf("answer number %q is not present in cited evidence", number)
			}
		}
		return nil
	}
	for _, claim := range claims {
		if intent.unit != "" && measurementUnit(claim.label) != measurementUnit(intent.unit) {
			return fmt.Errorf("answer unit does not match the question")
		}
		if !sameQuantity(claim, fact.quantity) {
			return fmt.Errorf("answer value or unit does not match the cited financial row")
		}
	}
	return nil
}

func financialGrowth(items []evidenceItem, intent financialIntent, fact financialFact) (float64, financialFact, bool) {
	prior, ok := uniqueFinancialFact(financialFacts(items, intent, intent.prior))
	current, baseline := measurementUnit(fact.label), measurementUnit(prior.label)
	if !ok || prior.value == 0 || !sameIssuer(fact, prior) || current.dimension != baseline.dimension {
		return 0, financialFact{}, false
	}
	return (fact.value*current.scale/(prior.value*baseline.scale) - 1) * 100, prior, true
}

type resolvedCalc struct {
	value float64
	extra []evidenceItem
}

func scaleMatchWithBounds(raw string, operand, target float64) bool {
	if nearlyEqual(operand, target) {
		return true
	}
	if target == 0 {
		return nearlyEqual(operand, 0)
	}
	if operand == 0 || raw == "" {
		return false
	}
	return roundedMatch(raw, operand, target) && math.Abs(operand-target) <= 0.2*math.Abs(target)
}

func operandMatchesQuantities(operand float64, raw string, evQuantities []quantity) bool {
	for _, value := range evQuantities {
		if nearlyEqual(operand, value.value) || nearlyEqual(operand, math.Abs(value.value)) {
			return true
		}
		u := measurementUnit(value.label)
		if u.dimension == "percent" && nearlyEqual(operand, value.value/100) {
			return true
		}
		if value.label == "" {
			continue
		}
		for _, destScale := range scaleFactorsForDimension(u.dimension) {
			converted := math.Abs(value.value) * u.scale / destScale
			if scaleMatchWithBounds(raw, operand, converted) {
				return true
			}
		}
	}
	return false
}

func resolveGroundedCalculations(results []calculation, chosen, pool []evidenceItem) []resolvedCalc {
	chosenQuantities := evidenceQuantitiesWithHeaders(chosen)
	chosenIDs := make(map[string]bool, len(chosen))
	for _, item := range chosen {
		chosenIDs[item.ID] = true
	}
	type poolCandidate struct {
		item       evidenceItem
		quantities []quantity
	}
	var candidates []poolCandidate
	if len(pool) > 0 {
		for _, item := range pool {
			if chosenIDs[item.ID] {
				continue
			}
			candidates = append(candidates, poolCandidate{
				item:       item,
				quantities: evidenceQuantitiesWithHeaders([]evidenceItem{item}),
			})
		}
	}

	var resolved []resolvedCalc
	var priorValues []float64
	for _, result := range results {
		if len(result.operands) == 0 {
			continue
		}
		supported := true
		var needed []evidenceItem
		neededSeen := map[string]bool{}
		for idx, operand := range result.operands {
			raw := ""
			if idx < len(result.operandRaws) {
				raw = result.operandRaws[idx]
			}
			found := false
			for _, prev := range priorValues {
				if nearlyEqual(operand, prev) || nearlyEqual(operand, math.Abs(prev)) {
					found = true
					break
				}
			}
			if !found {
				found = operandMatchesQuantities(operand, raw, chosenQuantities)
			}
			if !found {
				for _, cand := range candidates {
					if operandMatchesQuantities(operand, raw, cand.quantities) {
						found = true
						if !neededSeen[cand.item.ID] {
							neededSeen[cand.item.ID] = true
							needed = append(needed, cand.item)
						}
						break
					}
				}
			}
			if !found {
				supported = false
				break
			}
		}
		if supported {
			resolved = append(resolved, resolvedCalc{value: result.value, extra: needed})
			priorValues = append(priorValues, result.value)
		}
	}
	return resolved
}

func groundedCalculations(results []calculation, citedText string) []float64 {
	resolved := resolveGroundedCalculations(results, []evidenceItem{{ID: "_cited", Text: citedText}}, nil)
	values := make([]float64, 0, len(resolved))
	for _, rc := range resolved {
		values = append(values, rc.value)
	}
	return values
}

func normalizeForSubjectMatch(text string) string {
	cleaned := strings.ToLower(foldChineseYears(foldTraditional(text)))
	return strings.NewReplacer(" ", "", "\t", "", "\n", "", "\r", "", "(", "", ")", "", "「", "", "」", "", "《", "", "》", "", "\"", "").Replace(cleaned)
}

func subjectSupported(subject string, normItems []string) bool {
	for _, nt := range normItems {
		if strings.Contains(nt, subject) {
			return true
		}
	}
	runes := []rune(subject)
	if len(runes) < 4 {
		return false
	}
	bigrams := make([]string, 0, len(runes)-1)
	for i := 0; i < len(runes)-1; i++ {
		bigrams = append(bigrams, string(runes[i:i+2]))
	}
	for _, nt := range normItems {
		matched := 0
		for _, bg := range bigrams {
			if strings.Contains(nt, bg) {
				matched++
			}
		}
		if matched*2 >= len(bigrams) {
			return true
		}
	}
	return false
}

func missingRequestedSubjects(question string, items []evidenceItem) bool {
	head, _, multiple := strings.Cut(question, "分别")
	if !multiple {
		return false
	}
	parts := strings.FieldsFunc(head, func(r rune) bool {
		return r == '和' || r == '与' || r == '、'
	})
	if len(parts) < 2 {
		return false
	}
	normItems := make([]string, 0, len(items))
	for _, item := range items {
		normItems = append(normItems, normalizeForSubjectMatch(item.Text))
	}
	for _, part := range parts {
		if start := strings.LastIndexAny(part, "，,：:"); start >= 0 {
			part = part[start+len(string([]rune(part[start:])[0])):]
		}
		if before, after, hasDe := strings.Cut(part, "的"); hasDe {
			if len([]rune(strings.TrimSpace(after))) >= 3 && (strings.ContainsAny(before, "0123456789") || strings.HasSuffix(before, "集团") || strings.HasSuffix(before, "公司") || strings.HasSuffix(before, "控股") || strings.HasSuffix(before, "国际")) {
				part = after
			} else {
				part = before
			}
		}
		for _, suffix := range []string{"上限", "限额", "标准", "金额"} {
			part = strings.TrimSuffix(part, suffix)
		}
		normPart := normalizeForSubjectMatch(part)
		runes := []rune(normPart)
		if len(runes) < 3 {
			continue
		}
		subject := string(runes[max(0, len(runes)-6):])
		if !subjectSupported(subject, normItems) {
			return true
		}
	}
	return false
}

// A later board approval or payment date is not the dividend's fiscal year.
// Only reject explicit period mismatches. Unstructured tables still go
// through the usual numeric grounding checks.
var (
	finalDividendPeriod = regexp.MustCompile(`((?:19|20)[0-9]{2})年(?:[0-9]{1,2}月[0-9]{1,2}日止)?(?:度|财政年度)?(?:的|派发|的拟派)?末期股息`)
	finalDividendFiscal = regexp.MustCompile(`截至\s*((?:19|20)[0-9]{2})年[^。；;，,]{0,80}?末期股息`)
)

func dividendFiscalYears(text string) []string {
	text = strings.Join(strings.Fields(foldChineseDates(foldTraditional(text))), "")
	seen := map[string]bool{}
	var years []string
	for _, pattern := range []*regexp.Regexp{finalDividendFiscal, finalDividendPeriod} {
		for _, match := range pattern.FindAllStringSubmatch(text, -1) {
			if len(match) > 1 && !seen[match[1]] {
				seen[match[1]] = true
				years = append(years, match[1])
			}
		}
	}
	return years
}

func mismatchedDividendPeriod(question string, items []evidenceItem) bool {
	q := strings.Join(strings.Fields(foldChineseDates(foldTraditional(question))), "")
	askedYears := mentionedYears(q)
	if len(askedYears) != 1 || !strings.Contains(q, "末期股息") || !strings.Contains(q, "每股") {
		return false
	}
	for _, item := range items {
		if fiscalYears := dividendFiscalYears(item.Text); len(fiscalYears) > 0 {
			for _, year := range fiscalYears {
				if year == askedYears[0] {
					return false
				}
			}
			return true
		}
	}
	return false
}
