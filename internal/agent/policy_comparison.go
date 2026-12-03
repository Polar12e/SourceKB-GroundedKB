package agent

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
)

type lodgingLimit struct {
	value    float64
	evidence evidenceItem
}

func (h *Handler) compareLodging(ctx context.Context, requestID, question string, hits []searchHit) (answer, bool) {
	if !strings.Contains(question, "住宿") || !strings.Contains(question, "相比") {
		return answer{}, false
	}
	var tier string
	for _, name := range []string{"一线城市", "二线城市", "三线城市"} {
		if strings.Contains(question, name) {
			if tier != "" {
				return answer{}, false
			}
			tier = name
		}
	}
	years := mentionedYears(question)
	if tier == "" || len(years) != 2 || years[0] == years[1] {
		return answer{}, false
	}
	slices.Sort(years)
	type pageKey struct {
		document string
		page     int
	}
	read := make(map[pageKey]bool)
	limits := make(map[string]lodgingLimit)
	for _, hit := range hits {
		key := pageKey{hit.DocumentID, hit.Locator.Page}
		if read[key] {
			continue
		}
		read[key] = true
		page, err := h.readRetrievalPage(ctx, requestID, readRequest{DocumentID: key.document, Page: key.page})
		if err != nil || page.DocumentID != key.document || page.Page != key.page {
			continue
		}
		versions := mentionedYears(page.Title)
		if len(versions) != 1 || !slices.Contains(years, versions[0]) || !strings.Contains(page.Category, "policy") {
			continue
		}
		year := versions[0]
		if year == years[1] && strings.Contains(question, "现行") && page.LifecycleStatus != "active" {
			continue
		}
		limit, ok := limitOnPage(page, tier)
		if !ok {
			continue
		}
		if other, exists := limits[year]; exists && !nearlyEqual(other.value, limit.value) {
			return insufficientAnswer(), true
		}
		limits[year] = limit
	}
	old, hasOld := limits[years[0]]
	current, hasCurrent := limits[years[1]]
	if !hasOld || !hasCurrent {
		return insufficientAnswer(), true
	}
	difference := current.value - old.value
	direction := "提高"
	if difference < 0 {
		direction = "降低"
	}
	return answer{
		Answer: fmt.Sprintf("%s版%s住宿上限为%g元/晚，%s版为%g元/晚，相比%s版%s%g元/晚。",
			years[1], tier, current.value, years[0], old.value, years[0], direction, math.Abs(difference)),
		Status: "ok", Citations: h.citationsFor([]evidenceItem{current.evidence, old.evidence}),
	}, true
}

func limitOnPage(page readResponse, tier string) (lodgingLimit, bool) {
	lines := strings.Split(page.Text, "\n")
	header, column := -1, -1
	for i, line := range lines {
		makeLimit := func(value float64, from int) lodgingLimit {
			return lodgingLimit{value, evidenceItem{
				DocumentID: page.DocumentID, Page: page.Page, LineStart: page.LineStart + from,
				LineEnd: page.LineStart + i, Text: strings.Join(lines[from:i+1], "\n"), SourceURL: page.SourceURL,
			}}
		}
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "|") {
			cells := strings.Split(strings.Trim(trimmed, "|"), "|")
			for index, cell := range cells {
				if strings.Contains(cell, "住宿") && strings.Contains(cell, "元/晚") {
					header, column = i, index
				}
			}
			if header >= 0 && column > 0 && column < len(cells) && strings.TrimSpace(cells[0]) == tier {
				if n, ok := parseNumber(strings.TrimSpace(cells[column])); ok {
					return makeLimit(n, header), true
				}
			}
			continue
		}
		header, column = -1, -1
		if !strings.Contains(line, "住宿") || !strings.Contains(line, "每晚") {
			continue
		}
		if _, rest, found := strings.Cut(line, tier); found {
			rest, _, _ = strings.Cut(rest, "，")
			for _, value := range quantities(rest) {
				if value.label == "元" {
					return makeLimit(value.value, i), true
				}
			}
		}
	}
	return lodgingLimit{}, false
}
