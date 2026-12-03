package agent

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	quantityPattern = regexp.MustCompile(`(-?[0-9][0-9,]*(?:\.[0-9]+)?)\s*(个百分点|百分點|百万美元|百萬美元|千美元|万美元|萬美元|亿美元|億美元|美元|百萬港元|百万港元|萬港元|万港元|億港元|亿港元|港元|百万元|百萬元|千元|万元|萬元|亿元|億元|元|[%％])?`)
	unitPattern     = regexp.MustCompile(`(亿美元|百[万萬]美元|[万萬]美元|千美元|美元|[亿億]港元|百[万萬]港元|[万萬]港元|港元|[亿億]元|百[万萬]元|[万萬]元|千元|元)`)
	yearPattern     = regexp.MustCompile(`(?:19|20)[0-9]{2}\s*(?:年|旧版|新版|版|现行)`)
	columnYear      = regexp.MustCompile(`^((?:19|20)[0-9]{2})\s*年(?:度)?$`)
	tableCell       = regexp.MustCompile(`^-?[0-9][0-9,]*(?:\.[0-9]+)?$`)
	tableNote       = regexp.MustCompile(`^(?:附注\s*)?[一二三四五六七八九十]+[、.][0-9]+$`)
	issuerPattern   = regexp.MustCompile(`^[\p{Han}A-Za-z·]{1,24}?(?:股份有限公司|有限责任公司|有限公司|公司|集团|銀行|银行)`)
)

type unit struct {
	dimension string
	scale     float64
}

func measurementUnit(label string) unit {
	label = strings.NewReplacer("萬", "万", "億", "亿", "％", "%", "點", "点").Replace(label)
	switch label {
	case "":
		return unit{scale: 1}
	case "%":
		return unit{"percent", 1}
	case "个百分点", "百分点":
		return unit{"percentage_point", 1}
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
			label = text[match[4]:match[5]]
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
	if len(years) == 0 || strings.Contains(question, "为什么") || strings.Contains(question, "为何") {
		return intent, false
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
			if strings.HasPrefix(line, "单位") || strings.HasPrefix(line, "單位") {
				headerUnit = unitPattern.FindString(line)
				columns = nil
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
			rowIssuer := issuer
			if named := issuerPattern.FindString(line); named != "" {
				rowIssuer = named
			}
			if intent.issuer != "" && rowIssuer != intent.issuer {
				continue
			}
			if value, ok := columnQuantity(line, lines[index+1:], intent.metric, columns, year, headerUnit); ok {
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
				if continuesMetric {
					if value, ok := lineQuantity(part, position, year, headerUnit); ok {
						facts = append(facts, financialFact{value, item, rowIssuer})
					}
				}
			}
		}
	}
	return facts
}

func columnQuantity(line string, following, aliases, columns []string, year, label string) (quantity, bool) {
	column := -1
	for i, candidate := range columns {
		if candidate == year {
			column = i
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

func sameIssuer(a, b financialFact) bool {
	if a.issuer != "" && b.issuer != "" {
		return a.issuer == b.issuer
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
	if metricPosition(reply, intent.metric) == -1 {
		for _, metric := range financialMetrics {
			if metricPosition(reply, metric) >= 0 {
				return fmt.Errorf("answer names a different financial metric")
			}
		}
	}
	if issuer := issuerPattern.FindString(reply); issuer != "" {
		if intent.issuer != "" && issuer != intent.issuer {
			return fmt.Errorf("answer names a different issuer")
		}
		intent.issuer = issuer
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
	if years := mentionedYears(reply); len(years) > 0 && (len(years) != 1 || years[0] != intent.year) {
		return fmt.Errorf("answer names a different financial period")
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

func groundedCalculations(results []calculation, citedText string) []float64 {
	values := quantities(citedText)
	var grounded []float64
	for _, result := range results {
		supported := len(result.operands) > 0
		for _, operand := range result.operands {
			found := false
			for _, value := range values {
				normalized := value.value
				if measurementUnit(value.label).dimension == "percent" {
					normalized /= 100
				}
				if nearlyEqual(operand, value.value) || nearlyEqual(operand, normalized) {
					found = true
					break
				}
			}
			if !found {
				supported = false
				break
			}
		}
		if supported {
			grounded = append(grounded, result.value)
		}
	}
	return grounded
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
	for _, part := range parts {
		if start := strings.LastIndexAny(part, "，,：:"); start >= 0 {
			part = part[start+len(string([]rune(part[start:])[0])):]
		}
		part, _, _ = strings.Cut(part, "的")
		for _, suffix := range []string{"上限", "限额", "标准", "金额"} {
			part = strings.TrimSuffix(part, suffix)
		}
		runes := []rune(strings.TrimSpace(part))
		if len(runes) < 3 {
			continue
		}
		subject := string(runes[max(0, len(runes)-6):])
		found := false
		for _, item := range items {
			if strings.Contains(item.Text, subject) {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}
