package agent

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"
)

func decimalText(v *big.Rat, digits int) string {
	s := v.FloatString(digits)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		return "0"
	}
	return s
}

func ratio(a, b *big.Rat) *big.Rat {
	if b.Sign() <= 0 {
		return nil
	}
	return new(big.Rat).Mul(new(big.Rat).Quo(a, b), big.NewRat(100, 1))
}

func (r factRequest) calculate() string {
	if len(r.choices) == 0 {
		return ""
	}
	unit := r.unit
	if unit == "" {
		unit = r.choices[0].Unit
	}
	dest := dimensions[unit]
	var values []*big.Rat
	var clauses []string
	for _, f := range r.choices {
		src := dimensions[f.Unit]
		if src.kind != dest.kind || dest.scale == 0 {
			return ""
		}
		v, ok := new(big.Rat).SetString(f.Value)
		if !ok {
			return ""
		}
		v.Mul(v, big.NewRat(src.scale, dest.scale))
		values = append(values, v)
		basis := ""
		if f.Basis == "restated" {
			basis = "（经重列）"
		}
		period := f.Period
		switch f.Metric {
		case "现金净额", "研发人员", "总资产", "总负债", "折合8吋月产能":
			period += "末"
		}
		label := f.issuer + period + f.Metric + basis + "为" + f.Value + f.Unit
		if unit != f.Unit {
			label += "（" + decimalText(v, 16) + unit + "）"
		}
		clauses = append(clauses, label)
	}
	prefix := strings.Join(clauses, "，") + "。"
	if r.op == "lookup" || r.op == "list" {
		return prefix
	}
	if len(values) < 2 {
		return ""
	}
	a, b := values[0], values[1]
	diff := new(big.Rat).Sub(a, b)
	var result *big.Rat
	label, suffix := "", "%"
	switch r.op {
	case "difference", "h2", "sum":
		label = "前者减后者的差额"
		result = diff
		if r.op == "h2" {
			label = r.choices[0].Period + "下半年" + r.choices[0].Metric
		}
		if r.op == "sum" {
			label = "合计"
			result = new(big.Rat).Add(a, b)
		}
		exact := decimalText(result, 16)
		approx := decimalText(result, 2)
		if exact != approx {
			return prefix + label + "为" + exact + unit + "，约" + approx + unit + "。"
		}
		return prefix + label + "为" + exact + unit + "。"
	case "margin":
		result = ratio(diff, a)
		label = "合并毛利率"
	case "debt_ratio":
		result = ratio(a, b)
		label = "资产负债率"
	case "growth":
		result = ratio(diff, b)
		label = "增长率"
	case "margin_delta":
		if len(values) != 4 {
			return ""
		}
		first := ratio(diff, a)
		second := ratio(new(big.Rat).Sub(values[2], values[3]), values[2])
		if first == nil || second == nil {
			return ""
		}
		result = new(big.Rat).Sub(first, second)
		prefix += fmt.Sprintf("两期毛利率分别为%s%%和%s%%。", first.FloatString(2), second.FloatString(2))
		label = "按原值计算的毛利率差"
		suffix = "个百分点"
	default:
		return ""
	}
	if result == nil {
		return ""
	}
	return prefix + label + "为" + result.FloatString(2) + suffix + "。"
}

// Resolve every leaf again through the authenticated retrieval service. A stale
// or unreadable snapshot cannot supply even a partial answer.
func (h *Handler) executeFacts(ctx context.Context, id string, r factRequest, plan *factPlan) (answer, string) {
	if h.factMode == "off" || len(r.choices) == 0 {
		return answer{}, ""
	}
	decision := "invalid_plan"
	defer func() {
		slog.Info("fact execution", "trace_id", id, "operation", r.op, "mode", h.factMode, "decision", decision, "leaves", len(r.choices))
	}()
	if r.conflict {
		decision = "ambiguous"
		return answer{}, ""
	}
	// In shadow mode do not change the planner prompt or its retrieval choices.
	// Probe deterministic executability only, not model plan acceptance.
	if h.factMode == "shadow" {
		plan = &factPlan{Op: r.op}
		for i := range r.choices {
			plan.Inputs = append(plan.Inputs, i+1)
		}
	}
	if plan == nil {
		decision = "no_plan"
		return answer{}, ""
	}
	if (plan.Op != r.op && !(plan.Op == "difference" && r.op == "h2")) || len(plan.Inputs) != len(r.choices) {
		return answer{}, ""
	}
	for i, ref := range plan.Inputs {
		if ref != i+1 {
			return answer{}, ""
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	var items []evidenceItem
	for _, f := range r.choices {
		resp, err := h.readRetrievalPage(ctx, id, readRequest{DocumentID: f.Doc, Page: f.Page, LineStart: &f.Start, LineEnd: &f.End})
		if err != nil || resp.DocumentID != f.Doc || resp.Page != f.Page || resp.LineStart != f.Start || resp.LineEnd != f.End ||
			strings.Count(resp.Text, "\n")+1 != f.End-f.Start+1 || len([]rune(resp.Text)) > 2000 ||
			fmt.Sprintf("%x", sha256.Sum256([]byte(resp.Text))) != f.Digest {
			decision = "unverified_source"
			return answer{}, ""
		}
		// A longer verified range can contain a previously cited shorter row.
		// Coalesce nested anchors without expanding beyond verified text.
		covered := false
		for i, item := range items {
			if item.DocumentID != f.Doc || item.Page != f.Page {
				continue
			}
			if item.LineStart <= f.Start && item.LineEnd >= f.End {
				covered = true
				break
			}
			if f.Start <= item.LineStart && f.End >= item.LineEnd {
				items = append(items[:i], items[i+1:]...)
				break
			}
		}
		if covered {
			continue
		}
		items = append(items, evidenceItem{DocumentID: f.Doc, Page: f.Page, LineStart: f.Start, LineEnd: f.End, Text: resp.Text, SourceURL: resp.SourceURL})
	}
	text := r.calculate()
	if text == "" {
		decision = "invalid_math"
		return answer{}, ""
	}
	decision = "verified"
	if h.factMode != "enforce" {
		return answer{}, ""
	}
	return answer{Answer: text, Status: "ok", TraceID: id, Citations: h.citationsFor(items)}, "fact_executed"
}
