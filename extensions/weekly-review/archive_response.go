package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

type historyWriter struct {
	lang string
	body strings.Builder
}

func (w *historyWriter) label(key string, args ...arguments) string {
	return textFor(w.lang, "history_"+key, args...)
}

func (w *historyWriter) line(s string) {
	if w.body.Len() > 0 {
		w.body.WriteByte('\n')
	}
	w.body.WriteString(s)
}

func metricText(w *historyWriter, m metric) string {
	if m.known() {
		return strconv.Itoa(m.value)
	}
	return w.label(string(m.coverage))
}

func signed(n float64) string {
	value := strconv.FormatFloat(n, 'f', -1, 64)
	if n > 0 {
		return "+" + value
	}
	return value
}

func (w *historyWriter) period(p reviewPoint) string {
	if p.state != "ready" {
		return p.id.String() + " · " + w.label(p.state)
	}
	return p.id.String() + " · " + p.window.label()
}

func (w *historyWriter) peakText(p reviewPoint) string {
	if p.peak == nil {
		return ""
	}
	return w.label("peak", arguments{
		"start": fmt.Sprintf("%02d:00", p.peak.start), "end": fmt.Sprintf("%02d:00", p.peak.start+rhythmWindow),
		"count": strconv.Itoa(p.peak.count),
	})
}

func (w *historyWriter) compare(a, b reviewPoint) {
	result := comparePoints(a, b)
	w.line(w.label("compare"))
	w.line(w.period(a))
	w.line(w.period(b))
	w.line(w.label(string(result.alignment)))
	for _, key := range trendMeasures {
		before, after := a.value(key), b.value(key)
		description := w.label(string(key)) + " · " + metricText(w, before) + " → " + metricText(w, after)
		if delta, ok := result.differences[key]; ok {
			description += " (" + signed(float64(delta)) + ")"
		}
		w.line(description)
	}
	for _, p := range []reviewPoint{a, b} {
		if peak := w.peakText(p); peak != "" {
			w.line(p.id.String() + " · " + peak)
		}
	}
	w.line(w.label("definitions"))
}

func (w *historyWriter) trends(points []reviewPoint) {
	summary := describeHistory(points)
	w.line(w.label("trends", arguments{"ready": strconv.Itoa(summary.ready), "total": strconv.Itoa(len(points))}))
	if summary.unavailable > 0 {
		w.line(w.label("gaps", arguments{"count": strconv.Itoa(summary.unavailable)}))
	}
	if summary.unaligned > 0 && points[len(points)-1].state == "ready" {
		w.line(w.label("different", arguments{"count": strconv.Itoa(summary.unaligned)}))
	}
	for _, p := range points {
		w.line(w.period(p))
		if p.state != "ready" {
			continue
		}
		var row []string
		for _, key := range trendMeasures {
			row = append(row, w.label(string(key))+" "+metricText(w, p.value(key)))
		}
		w.line(strings.Join(row, " · "))
		if peak := w.peakText(p); peak != "" {
			w.line(peak)
		}
	}
	w.line(w.label("baselines", arguments{"week": points[len(points)-1].id.String()}))
	for _, key := range trendMeasures {
		base, ok := priorBaseline(points, key)
		if !ok {
			w.line(w.label(string(key)) + " · " + w.label("insufficient", arguments{"count": strconv.Itoa(summary.coverage[key])}))
			continue
		}
		w.line(w.label("median", arguments{
			"metric": w.label(string(key)), "samples": strconv.Itoa(base.samples),
			"median": strconv.FormatFloat(base.median, 'f', -1, 64), "change": signed(base.difference),
			"min": strconv.Itoa(base.min), "max": strconv.Itoa(base.max),
		}))
	}
	w.line(w.label("definitions"))
}

func (w *historyWriter) followups(points []reviewPoint, show, views bool) []wire.View {
	current := points[len(points)-1]
	w.line(w.label("followups"))
	w.line(w.period(current))
	if !current.value(stalled).known() {
		w.line(w.label("no_latest"))
		return nil
	}
	result := recurringLabels(points)
	w.line(w.label("repeated", arguments{
		"shown": strconv.Itoa(len(current.visible)), "stalled": strconv.Itoa(current.value(stalled).value),
		"repeated": strconv.Itoa(len(result.recurring)), "weeks": strconv.Itoa(len(points)),
	}))
	if result.partial {
		w.line(w.label("partial_list"))
	}
	if result.ambiguous > 0 {
		w.line(w.label("ambiguous", arguments{"count": strconv.Itoa(result.ambiguous)}))
	}
	w.line(w.label("caution"))
	if len(result.recurring) == 0 {
		return nil
	}
	sections := []wire.Section{}
	for i, item := range result.recurring {
		weeks := make([]string, len(item.weeks))
		for j, id := range item.weeks {
			weeks[j] = id.String()
		}
		detail := w.label("seen", arguments{"count": strconv.Itoa(len(weeks)), "weeks": strings.Join(weeks, ", ")})
		w.line(strconv.Itoa(i+1) + ". " + detail)
		if !show || !views {
			continue
		}
		// The text continues to contain only counts, ranges and caveats.
		// Owner-entered labels are plain native row text, never Markdown,
		// tool instructions, actions or model-readable fallbacks.
		sections = append(sections, wire.Section{
			Items:  []wire.Component{{Type: wire.ComponentRow, Title: item.label.title, Subtitle: item.label.project}},
			Footer: detail,
		})
	}
	if !show {
		w.line(w.label("titles_private"))
		return nil
	}
	if len(sections) > 0 {
		if view, ok := w.privateView("followups", sections); ok {
			w.line(w.label("titles_attached"))
			return []wire.View{view}
		}
	}
	w.line(w.label("titles_unavailable"))
	return nil
}

// Private labels belong in an explicitly requested, display-only view.
// Keep the fallback generic and make the client caching policy part of
// construction, including when a different report reuses this renderer.
func (w *historyWriter) privateView(titleKey string, sections []wire.Section) (wire.View, bool) {
	view := wire.View{Title: w.label(titleKey), Fallback: w.label("fallback"), Sections: sections, NoCache: true}
	if len(sections) == 0 || len(wire.Actions(&view)) != 0 || wire.CheckAssistantView(&view) != nil {
		return wire.View{}, false
	}
	return view, true
}

func renderHistory(lang string, tool historyTool, points []reviewPoint, show, views bool) wire.MCPToolCallResult {
	if len(points) < 2 {
		return wire.MCPToolCallResult{Text: textFor(lang, "history_empty")}
	}
	w := &historyWriter{lang: lang}
	var cards []wire.View
	switch tool {
	case compareTool:
		w.compare(points[0], points[len(points)-1])
	case trendsTool:
		w.trends(points)
	case followupTool:
		cards = w.followups(points, show, views)
	case projectTool:
		cards = w.projectFocus(points, show, views)
	}
	return wire.MCPToolCallResult{Text: w.body.String(), Views: cards}
}
