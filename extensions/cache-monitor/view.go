package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	PageID     = "cache"
	OverviewID = "summary"

	chartLabelMost       = 40
	tableColumnTitleMost = 200
	maxMatrixEngines     = 7
	maxTableRows         = 100
)

func truncateRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	if limit == 1 {
		return "…"
	}
	n := 0
	for i := range s {
		if n == limit-1 {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

func engineLabel(engine string) string {
	if engine == "" {
		return "—"
	}
	return engine
}

func backSection(words labels) wire.Section {
	return wire.Section{Items: []wire.Component{{Type: wire.ComponentButton, Title: words["back"], Action: &wire.Action{ID: "back"}}}}
}

func view(params wire.UIParams, data *wire.MachineUsageSnapshot, problem string) *wire.View {
	selected, detail := strings.CutSuffix(params.State, ":detail")
	card := params.Contribution == OverviewID
	if params.Action == "window" {
		selected = params.Values["window"]
	}
	if params.Action == "detail" {
		detail = true // clients without push support call the action
	}
	if params.Action == "back" {
		detail = false
	}
	index := slices.IndexFunc(windows[:], func(w window) bool { return w.id == selected })
	if card || index < 0 {
		index = 1
	}
	words := labels(messages[language(params.Locale)])
	detail = detail && !card
	id := windows[index].id
	title := words["name"]
	if card {
		title = words["overview"]
	}
	v := &wire.View{Title: title, State: id, RefreshAfter: 60}
	if !card {
		v.Tabs = &wire.Tabs{Name: "window", Value: id, Action: wire.Action{ID: "window", Submit: true}}
		for _, w := range windows {
			v.Tabs.Items = append(v.Tabs.Items, wire.Tab{Value: w.id})
		}
	}
	if detail {
		v.Title = words["details"]
		v.State += ":detail"
	}
	if data == nil {
		text := words[problem]
		if text == "" {
			text = words["unavailable"]
		}
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: text}}}}
		if detail {
			v.Sections = append(v.Sections, backSection(words))
		}
		return v
	}
	s := aggregate(data.Entries, windows[index].size)
	clipped := false
	switch {
	case s.total.steps == 0:
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: words["empty"]}}}}
		if detail {
			v.Sections = append(v.Sections, backSection(words))
		}
	case detail:
		v.Sections, clipped = details(words, s)
	case card:
		v.Sections = []wire.Section{summary(words, s.total)}
	default:
		sum := summary(words, s.total)
		sum.Link = &wire.SectionLink{Title: words["details"], Action: wire.Action{
			ID: "detail", Push: &wire.Push{State: id + ":detail"},
		}}
		v.Sections = []wire.Section{sum}
		engineSections, engineClipped := engines(words, s, wire.ItemsMost-len(sum.Items))
		clipped = engineClipped
		v.Sections = append(v.Sections, engineSections...)
	}
	if data.Truncated || clipped {
		v.Sections[0].Footer = words["truncated"]
	}
	return v
}

func summary(words labels, m metrics) wire.Section {
	hit, hasInput := m.hit()
	label := words["hit"]
	value := wire.Component{Type: wire.ComponentMetric, Label: label, Value: percent(m)}
	steps := wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: words.format("summary", "{steps}", count(m.steps), "{cold}", count(m.cold))}
	items := []wire.Component{value, steps}
	if hasInput {
		badge, tone := words["at_target"], wire.TonePositive
		if hit < 0.9 {
			badge, tone = words["below_target"], wire.ToneDanger
		}
		items[0].Tone = tone
		items = append(items, wire.Component{Type: wire.ComponentRow, Title: words["target"],
			Badge: &wire.Badge{Text: badge, Tone: tone}})
	}
	return wire.Section{Items: items}
}

func percent(m metrics) string {
	ratio, ok := m.hit()
	if !ok {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", 100*ratio)
}

func count(n int64) string { return strconv.FormatInt(n, 10) }

func modelLabel(words labels, g group) string {
	if g.model == "" || g.model == string(wire.MachineUsageModelOther) {
		return words["other_models"]
	}
	return g.model
}

func progress(words labels, label string, m metrics) wire.Component {
	detail := words.format("steps", "{count}", count(m.steps))
	ratio, ok := m.hit()
	if !ok {
		return wire.Component{Type: wire.ComponentMetric, Label: label, Value: "—", Detail: detail}
	}
	tone := wire.TonePositive
	if ratio < 0.9 {
		tone = wire.ToneDanger
	}
	detail = words.format("progress", "{hit}", percent(m), "{steps}", count(m.steps))
	return wire.Component{Type: wire.ComponentProgress, Label: label, Detail: detail, Ratio: &ratio, Tone: tone}
}

func selectEngines(s sample, limit int) ([]string, bool) {
	names := slices.Sorted(maps.Keys(s.engines))
	if limit <= 0 {
		return nil, len(names) > 0
	}
	if len(names) <= limit {
		return names, false
	}
	slices.SortFunc(names, func(a, b string) int {
		if bySteps := cmp.Compare(s.engines[b].total.steps, s.engines[a].total.steps); bySteps != 0 {
			return bySteps
		}
		return cmp.Compare(a, b)
	})
	selected := slices.Clone(names[:limit])
	slices.Sort(selected)
	return selected, true
}

func engines(words labels, s sample, budget int) ([]wire.Section, bool) {
	if budget <= 1 {
		return nil, len(s.engines) > 0
	}
	names, clipped := selectEngines(s, min(wire.PointsMost, budget-1))
	if len(names) == 0 {
		return nil, clipped
	}
	shown := make(map[string]struct{}, len(names))
	for _, name := range names {
		shown[name] = struct{}{}
	}
	byEngine := make(map[string][]group, len(names))
	totalGroups := 0
	for _, g := range sortedGroups(s) {
		if _, ok := shown[g.engine]; ok {
			byEngine[g.engine] = append(byEngine[g.engine], g)
			totalGroups++
		}
	}
	modelBudget := budget - 1 - len(names)
	take := make(map[string]int, len(names))
	if totalGroups <= modelBudget {
		for _, engine := range names {
			take[engine] = len(byEngine[engine])
		}
	} else {
		clipped = true
		left := modelBudget
		for left > 0 {
			progressed := false
			for _, engine := range names {
				if take[engine] < len(byEngine[engine]) {
					take[engine]++
					left--
					progressed = true
					if left == 0 {
						break
					}
				}
			}
			if !progressed {
				break
			}
		}
	}

	chart := wire.Component{Type: wire.ComponentChart, Kind: wire.ChartKindBar, Series: []wire.ChartSeries{
		{Name: words["fresh_input"]},
		{Name: words["cache_write"]},
		{Name: words["cache_read"]},
	}}
	out := []wire.Section{{Title: words["by_engine"], Items: []wire.Component{chart}}}
	for _, engine := range names {
		total := s.engines[engine].total
		display := engineLabel(engine)
		chartLabel := truncateRunes(display, chartLabelMost)
		for i, value := range [...]int64{total.input, total.write, total.read} {
			series := &chart.Series[i]
			series.Points = append(series.Points, wire.ChartPoint{Label: chartLabel, Value: float64(value), Display: tokenCount(value)})
		}
		out[0].Items = append(out[0].Items, progress(words, truncateRunes(display, wire.StringMost), total))
		if n := take[engine]; n > 0 {
			section := wire.Section{Title: truncateRunes(display, wire.StringMost)}
			for _, g := range byEngine[engine][:n] {
				section.Items = append(section.Items, progress(words, truncateRunes(modelLabel(words, g), wire.StringMost), s.groups[g]))
			}
			out = append(out, section)
		}
	}
	out[0].Items[0] = chart
	return out, clipped
}

func splitDetailBudget(matrixNeed, coldNeed, budget int) (matrixLimit, coldLimit int, clipped bool) {
	if matrixNeed+coldNeed <= budget {
		return matrixNeed, coldNeed, false
	}
	half := budget / 2
	switch {
	case matrixNeed > half && coldNeed > budget-half:
		return half, budget - half, true
	case matrixNeed > half:
		return budget - coldNeed, coldNeed, true
	default:
		return matrixNeed, budget - matrixNeed, true
	}
}

func details(words labels, s sample) ([]wire.Section, bool) {
	intervals := [...]string{words["first_step"], "≤1m", "1–5m", "5–10m", "10–60m", ">60m"}
	all := wire.Component{Type: wire.ComponentTable, Columns: []wire.TableColumn{
		{Title: words["gap"]}, {Title: words["hit"]},
		{Title: words["step_count"]}, {Title: words["cold_wakes"]},
	}}
	for i, gap := range intervals {
		m := s.gaps[i]
		all.Rows = append(all.Rows, []string{gap, percent(m), count(m.steps), count(m.cold)})
	}
	cold := wire.Component{Type: wire.ComponentTable, Columns: []wire.TableColumn{
		{Title: words["engine"]}, {Title: words["model"]},
		{Title: words["cold_wakes"]}, {Title: words["fresh_input"]},
	}}
	for _, g := range sortedGroups(s) {
		if m := s.groups[g]; m.cold > 0 {
			cold.Rows = append(cold.Rows, []string{
				truncateRunes(engineLabel(g.engine), wire.StringMost),
				truncateRunes(modelLabel(words, g), wire.StringMost),
				count(m.cold),
				tokenCount(m.coldInput),
			})
		}
	}
	// The protocol limits each table to 8 columns and 100 rows, and each view to wire.ItemsMost items.
	coldRowChunks := slices.Collect(slices.Chunk(cold.Rows, maxTableRows))
	coldNeed := max(1, len(coldRowChunks))

	// Reserve 2 items for the overall intervals table and the back button.
	budget := wire.ItemsMost - 2
	totalMatrixTables := (len(s.engines) + maxMatrixEngines - 1) / maxMatrixEngines
	matrixLimit, coldLimit, clipped := splitDetailBudget(totalMatrixTables, coldNeed, budget)

	engineNames, enginesClipped := selectEngines(s, matrixLimit*maxMatrixEngines)
	clipped = clipped || enginesClipped

	intervalItems := []wire.Component{all}
	for chunk := range slices.Chunk(engineNames, maxMatrixEngines) {
		matrix := wire.Component{Type: wire.ComponentTable, Columns: []wire.TableColumn{{Title: words["gap"]}}}
		for _, engine := range chunk {
			matrix.Columns = append(matrix.Columns, wire.TableColumn{Title: truncateRunes(engineLabel(engine), tableColumnTitleMost)})
		}
		for i, gap := range intervals {
			row := make([]string, 0, 1+len(chunk))
			row = append(row, gap)
			for _, engine := range chunk {
				row = append(row, percent(s.engines[engine].gaps[i]))
			}
			matrix.Rows = append(matrix.Rows, row)
		}
		intervalItems = append(intervalItems, matrix)
	}

	var coldItems []wire.Component
	if len(coldRowChunks) == 0 {
		coldItems = []wire.Component{{Type: wire.ComponentText, Text: words["no_cold_wakes"]}}
	} else {
		for _, rows := range coldRowChunks[:min(len(coldRowChunks), coldLimit)] {
			table := cold
			table.Rows = rows
			coldItems = append(coldItems, table)
		}
	}
	return []wire.Section{
		{Title: words["intervals"], Items: intervalItems},
		{Title: words["cold_wakes"], Footer: words["cold_definition"], Items: coldItems},
		backSection(words),
	}, clipped
}
