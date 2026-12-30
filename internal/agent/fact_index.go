package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// The private snapshot is read-only. Values are never put in the planner prompt.
// Per-request document authorization and quote revalidation are still required.
type indexedFact struct {
	Doc, Company, Kind, Period, Metric, Basis, Unit, Value, Digest string
	Year, Page, Start, End                                         int
}
type factIndex struct {
	Version int
	Facts   []indexedFact
}
type dimension struct {
	kind  string
	scale int64
}

var dimensions = map[string]dimension{
	"元": {"CNY", 1}, "千元": {"CNY", 1000}, "万元": {"CNY", 10000}, "百万元": {"CNY", 1000000}, "亿元": {"CNY", 100000000},
	"美元": {"USD", 1}, "千美元": {"USD", 1000}, "百万美元": {"USD", 1000000}, "亿美元": {"USD", 100000000},
	"人": {"people", 1}, "片": {"wafer", 1}, "万片": {"wafer", 10000},
}
var (
	factAmount  = regexp.MustCompile(`^\d{1,18}(?:\.\d{1,8})?$`)
	factDigest  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	periodToken = regexp.MustCompile(`(?:19|20)\d{2}年(?:上半年末?|下半年|第[一二三四]季度|6月末|12月末|末|度|全年)?`)
	metricToken = regexp.MustCompile(`归属于母公司股东的净利润|期间利润|智能电动汽车及AI等创新业务分部收入|本公司权益持有人应占盈利|折合8吋月产能|销售及市场推广开支|销售及推广开支|经调整净利润|资产负债率|毛利率|现金净额|研发开支|研发人员|营业收入|销售收入|营业成本|经营盈利|总负债|总资产|毛利|收入`)
	askUnit     = regexp.MustCompile(`亿美元|百万美元|千美元|美元|亿元|百万元|万元|千元|元|万片|片|人`)
	// Reject unrecognized qualifiers, extra subjects and unsupported operations.
	queryWords = regexp.MustCompile(`^(?:请问|请|查询|对比|计算|分别|合并口径|合并|全年|年度|对应|的|是|为|约|多少|人数|人民币|比|与|和|及|、|,|，|？|\?|增长率|同比增长|同比|增幅|多出|多|增加了|增加|高出|相差|差额|变化|了|个百分点|合计|总和|按重述口径|重述后|经重列|[()]|（|）)*$`)
)

func (h *Handler) LoadFactIndex(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var idx factIndex
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&idx); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF || idx.Version != 1 || len(idx.Facts) == 0 {
		return fmt.Errorf("invalid fact snapshot")
	}
	for i, f := range idx.Facts {
		if f.Doc == "" || f.Company == "" || (f.Kind != "annual_report" && f.Kind != "interim_report") ||
			f.Year < 1900 || f.Year > 2099 || f.Page < 1 || f.Start < 1 || f.End < f.Start || f.End-f.Start > 100 ||
			!factDigest.MatchString(f.Digest) || !factAmount.MatchString(f.Value) || dimensions[f.Unit].scale == 0 ||
			metricToken.FindString(f.Metric) != f.Metric || f.Metric == "" || f.Period == "" || periodToken.FindString(f.Period) != f.Period ||
			!((f.Basis == "reported" && strings.HasPrefix(f.Period, strconv.Itoa(f.Year))) ||
				(f.Basis == "restated" && f.Period == strconv.Itoa(f.Year-1)+"年")) {
			return fmt.Errorf("invalid indexed fact %d", i)
		}
	}
	h.index = &idx
	return nil
}

type factChoice struct {
	indexedFact
	issuer string
}
type factPlan struct {
	Op     string `json:"op"`
	Inputs []int  `json:"inputs"`
}
type factRequest struct {
	choices  []factChoice
	op, unit string
	conflict bool
}

// No values, SQL, expressions or arbitrary document IDs are model inputs to
// execution. A plan selects lookup nodes and a typed reduction over those nodes.
func (r factRequest) prompt() string {
	if len(r.choices) == 0 || r.conflict {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nAvailable indexed facts (identifiers only):\n")
	for i, c := range r.choices {
		fmt.Fprintf(&b, "%d %s %s %s %s %s\n", i+1, c.issuer, c.Period, c.Metric, c.Unit, c.Basis)
	}
	return b.String()
}

func periodName(s string) string {
	return strings.NewReplacer("上半年末", "上半年", "6月末", "上半年", "12月末", "", "年度", "年", "年末", "年", "全年", "").Replace(s)
}

func sameMetric(a, b string) bool {
	norm := func(s string) string {
		switch s {
		case "营业收入", "销售收入":
			return "收入"
		case "销售及市场推广开支":
			return "销售及推广开支"
		}
		return s
	}
	return norm(a) == norm(b)
}

func (h *Handler) matchFacts(question string, filters map[string]string, catalog []documentSummary) factRequest {
	var none factRequest
	if h.index == nil || h.factMode == "off" || len(catalog) == 0 {
		return none
	}
	raw := disclosureText(question)
	q := strings.NewReplacer("8寸", "8吋", "资产总计", "总资产", "负债合计", "总负债", "研发人员人数", "研发人员", "研发人员数量", "研发人员", "人民币", "").Replace(raw)
	docs := map[string]documentSummary{}
	issuers := map[string]string{}
	names := map[string]bool{}
	for _, d := range catalog {
		if !documentMatchesFilters(d, filters) || d.Company == "" {
			continue
		}
		title := disclosureText(d.Title)
		loc := reportYear.FindStringIndex(title)
		if loc == nil || loc[0] == 0 {
			continue
		}
		name := title[:loc[0]]
		docs[d.DocumentID] = d
		issuers[d.DocumentID] = name
		names[name] = true
	}
	// Resolve names in surface order, with longest prefix winning.
	var subjects []string
	for {
		pos, name := len(q), ""
		for n := range names {
			if i := strings.Index(q, n); i >= 0 && (i < pos || i == pos && len(n) > len(name)) {
				pos, name = i, n
			}
		}
		if name == "" {
			break
		}
		subjects = append(subjects, name)
		q = q[:pos] + q[pos+len(name):]
	}
	if len(subjects) == 0 && len(names) == 1 {
		for name := range names {
			subjects = []string{name}
		}
	}
	if len(subjects) < 1 || len(subjects) > 2 {
		return none
	}
	periods := periodToken.FindAllString(q, -1)
	metrics := metricToken.FindAllString(q, -1)
	rest := metricToken.ReplaceAllString(periodToken.ReplaceAllString(q, ""), "")
	units := askUnit.FindAllString(rest, -1)
	rest = askUnit.ReplaceAllString(rest, "")
	if !queryWords.MatchString(rest) || len(periods) < 1 || len(metrics) < 1 || len(metrics) > 2 || len(units) > 1 {
		return none
	}
	for i, p := range periods {
		if strings.HasSuffix(p, "末") {
			for _, metric := range metrics {
				switch metric {
				case "现金净额", "研发人员", "总资产", "总负债", "折合8吋月产能", "资产负债率":
				default:
					return none
				}
			}
		}
		periods[i] = periodName(p)
	}
	r := factRequest{op: "lookup"}
	if len(units) == 1 {
		r.unit = units[0]
	}
	has := func(s string) bool { return strings.Contains(rest, s) }
	switch {
	case len(periods) == 3 && periods[1] == periods[0]+"上半年" && periods[2] == periods[0]+"下半年" && len(subjects) == 1 && len(metrics) == 2 && metrics[0] == metrics[1]:
		if metrics[0] != "经调整净利润" && metrics[0] != "研发开支" && metrics[0] != "收入" && metrics[0] != "毛利" {
			return none
		}
		periods = periods[:2]
		r.op = "h2"
	case len(periods) > 2:
		return none
	case metrics[0] == "毛利率" || metrics[0] == "资产负债率":
		if len(metrics) != 1 || len(subjects) != 1 || r.unit != "" || has("同比") {
			return none
		}
		if metrics[0] == "毛利率" {
			metrics = []string{"营业收入", "营业成本"}
			r.op = "margin"
			if len(periods) == 2 && has("个百分点") {
				r.op = "margin_delta"
			}
		} else {
			metrics = []string{"总负债", "总资产"}
			r.op = "debt_ratio"
		}
		if len(periods) != 1 && r.op != "margin_delta" {
			return none
		}
	case has("增长率") || has("增幅") || has("同比"):
		if len(metrics) != 1 || len(subjects) != 1 || r.unit != "" || has("分别") || has("和") || has("及") {
			return none
		}
		r.op = "growth"
		if len(periods) == 1 {
			if !has("同比") {
				return none
			}
			y, _ := strconv.Atoi(periods[0][:4])
			periods = append(periods, strconv.Itoa(y-1)+periods[0][4:])
		}
		if has("同比") {
			y, _ := strconv.Atoi(periods[0][:4])
			if periods[1][:4] != strconv.Itoa(y-1) {
				return none
			}
		}
		if periods[0][4:] != periods[1][4:] {
			return none
		}
	case strings.Contains(strings.ReplaceAll(rest, "多少", ""), "多") || has("高出") || has("增加") || has("相差") || has("差额"):
		r.op = "difference"
	case has("合计") || has("总和"):
		r.op = "sum"
	case has("分别") || has("和") || has("与") || has("及") || has("、"):
		r.op = "list"
	case len(periods)+len(subjects)+len(metrics) != 3:
		return none
	}
	n := 1
	if r.op != "lookup" {
		n = 2
	}
	if r.op == "margin_delta" {
		n = 4
	}
	if n == 2 && len(subjects) == 1 && len(periods) == 1 && len(metrics) == 1 {
		return none
	}
	if r.op == "difference" || r.op == "sum" || r.op == "growth" {
		if len(metrics) == 2 && !sameMetric(metrics[0], metrics[1]) {
			return none
		}
	}
	for i := 0; i < n; i++ {
		name := subjects[i%len(subjects)]
		period := periods[i%len(periods)]
		if n == 4 {
			period = periods[i/2]
		}
		metric := metrics[i%len(metrics)]
		var found *factChoice
		for _, f := range h.index.Facts {
			d, ok := docs[f.Doc]
			if !ok || d.Company != f.Company || d.DocType != f.Kind || d.Year != f.Year || issuers[f.Doc] != name || f.Period != period || f.Metric != metric {
				continue
			}
			if (has("重述") || has("重列")) && f.Basis != "restated" {
				continue
			}
			if f.Basis == "restated" && r.op != "growth" && r.op != "margin_delta" && !has("重述") && !has("重列") {
				continue
			}
			if strings.Contains(raw, "人民币") && dimensions[f.Unit].kind != "CNY" {
				continue
			}
			if r.unit != "" && dimensions[f.Unit].kind != dimensions[r.unit].kind {
				continue
			}
			if found != nil {
				if found.Value != f.Value || found.Unit != f.Unit || found.Basis != f.Basis || found.Company != f.Company {
					r.conflict = true
				}
				continue
			}
			found = &factChoice{f, name}
		}
		if found == nil {
			return none
		}
		for _, prev := range r.choices {
			if prev.indexedFact == found.indexedFact {
				return none
			}
		}
		if n > 1 && len(r.choices) > 0 && dimensions[r.choices[0].Unit].kind != dimensions[found.Unit].kind {
			return none
		}
		r.choices = append(r.choices, *found)
	}
	return r
}
