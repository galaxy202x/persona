package main

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

func percentText(tenths int) string {
	return strconv.FormatFloat(float64(tenths)/10, 'f', -1, 64) + "%"
}

func (w *historyWriter) workload(p reviewPoint) string {
	if p.state != "ready" {
		return w.period(p)
	}
	total := p.value(workedOn)
	if !total.known() {
		return w.period(p) + " · " + metricText(w, total)
	}
	return w.period(p) + " · " + w.label("project_totals", arguments{
		"tasks": strconv.Itoa(total.value), "groups": strconv.Itoa(len(p.projects.labels)),
		"remainder": strconv.Itoa(p.projects.withheld),
	})
}

func (w *historyWriter) projectDetail(change projectChange) string {
	var parts []string
	if change.delta.known() {
		parts = append(parts, w.label("project_delta", arguments{"delta": signed(float64(change.delta.value))}))
	}
	if change.to.tenths.known() {
		parts = append(parts, w.label("project_share", arguments{"share": percentText(change.to.tenths.value)}))
	}
	if change.shareDelta.known() {
		parts = append(parts, w.label("project_shift", arguments{"change": signed(float64(change.shareDelta.value) / 10)}))
	}
	if change.samples >= 2 {
		parts = append(parts, w.label("project_baseline", arguments{
			"n": strconv.Itoa(change.samples), "low": strconv.Itoa(change.low), "high": strconv.Itoa(change.high),
			"median": strconv.FormatFloat(change.median, 'f', -1, 64),
		}))
	}
	return strings.Join(parts, " · ")
}

// Always return enough anonymous information to use the response without
// the card. Names never cross into the model text, even if the client cannot
// render a view. Rank numbers are local to this report.
func (w *historyWriter) projectFocus(points []reviewPoint, show, views bool) []wire.View {
	report := compareProjects(points)
	w.line(w.label("project_heading"))
	w.line(w.workload(report.earlier))
	w.line(w.workload(report.later))
	w.line(w.label(string(report.alignment)))
	w.line(w.label("project_coverage", arguments{"read": strconv.Itoa(report.measuredWeeks), "total": strconv.Itoa(len(points))}))
	if report.incompleteWeeks > 0 {
		w.line(w.label("project_grouped", arguments{"weeks": strconv.Itoa(report.incompleteWeeks)}))
	}
	if len(report.rows) == 0 {
		w.line(w.label("project_empty"))
		return nil
	}
	w.line(w.label("project_moves", arguments{
		"up": strconv.Itoa(report.increasing), "down": strconv.Itoa(report.decreasing),
		"same": strconv.Itoa(report.steady), "unknown": strconv.Itoa(report.unknown),
	}))
	var rows []wire.Component
	for i, entry := range report.rows {
		pair := metricText(w, entry.from.count) + " → " + metricText(w, entry.to.count)
		detail := w.projectDetail(entry)
		line := strconv.Itoa(i+1) + ". " + pair
		if detail != "" {
			line += " · " + detail
		}
		w.line(line)
		if show && views {
			rows = append(rows, wire.Component{Type: wire.ComponentRow, Title: entry.name, Value: pair, Subtitle: detail})
		}
	}
	if report.more != 0 {
		w.line(w.label("project_more", arguments{"count": strconv.Itoa(report.more)}))
	}
	w.line(w.label("project_definition"))
	if !show {
		w.line(w.label("project_hidden"))
		return nil
	}
	if len(rows) > 0 {
		dates := report.earlier.id.String() + " → " + report.later.id.String()
		section := wire.Section{Title: dates, Items: rows, Footer: w.label("project_definition")}
		if view, ok := w.privateView("project_heading", []wire.Section{section}); ok {
			w.line(w.label("project_attached"))
			return []wire.View{view}
		}
	}
	w.line(w.label("project_unavailable"))
	return nil
}
