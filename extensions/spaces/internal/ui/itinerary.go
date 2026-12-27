package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var tripTabs = []string{"days", "review", "costs", "packing"}

const tripRows = 12

// Keep navigation and the two change guards in page state. There is no
// client-side copy of the itinerary and no persistent selection.
type journeyState struct {
	Tab       string `json:"tab,omitempty"`
	Page      int    `json:"page,omitempty"`
	Moving    bool   `json:"moving,omitempty"`
	Draft     string `json:"draft,omitempty"`
	Preview   string `json:"preview,omitempty"`
	UndoStart string `json:"undo_start,omitempty"`
	Undo      string `json:"undo,omitempty"`
}

func (j *journeyState) clean() {
	if !slices.Contains(tripTabs, j.Tab) {
		j.Tab = "days"
	}
	j.Page = min(max(0, j.Page), kernel.MaxEntities/tripRows)
	j.Draft = cut(j.Draft, 32)
	if len(j.Preview) != 64 {
		j.Preview = ""
	}
	if len(j.Undo) != 64 || len(j.UndoStart) != 10 {
		j.Undo, j.UndoStart = "", ""
	}
}

func (c *ctx) tr(key string, args ...any) string {
	s := travel.Label(c.r.Locale, key)
	if len(args) > 0 {
		return fmt.Sprintf(s, args...)
	}
	return s
}

func (c *ctx) itineraryEntry(e *kernel.Entity) wire.Section {
	title := c.tr("title")
	action := ext.Open("itinerary:open", PageUI, state{S: c.sp.ID, E: e.ID, J: &journeyState{Tab: "days"}}, title)
	return wire.Section{Items: []wire.Component{
		{Type: wire.ComponentRow, Title: title, Subtitle: c.tr("entry"), Action: action},
	}}
}

func (c *ctx) trip() (*travel.Trip, error) {
	if c.st.J == nil || !travel.Visible(c.sp, c.e) {
		return nil, travel.ErrDisabled
	}
	return travel.Open(c.sp, c.e.ID)
}

func (c *ctx) itinerary() *wire.View {
	v := &wire.View{Title: c.tr("title")}
	t, err := c.trip()
	if err != nil {
		v.Sections = []wire.Section{{Items: []wire.Component{caption(c.tr("missing"))}}}
		return v
	}
	j := c.st.J
	if j.Moving {
		return c.movePage(v, t)
	}
	r := t.Report()
	choices := make([]wire.Choice, 0, len(tripTabs))
	for _, tab := range tripTabs {
		choices = append(choices, wire.Choice{Value: tab, Title: c.tr(tab)})
	}
	top := wire.Section{Items: []wire.Component{
		{Type: wire.ComponentHeader, Title: r.Title, Subtitle: cut(parts(r.Destination, dateRange(r.Start, r.End)), maxText)},
		{Type: wire.ComponentSegmented, Name: "trip_tab", Value: j.Tab, Choices: choices, Action: &wire.Action{ID: "itinerary"}},
	}}
	if j.Undo != "" {
		top.Items = append(top.Items, button(c.tr("undo"), &wire.Action{ID: "trip_undo:" + j.Undo}, wire.ButtonRoleNormal))
	}
	for _, problem := range r.Warnings {
		top.Items = append(top.Items, caption(c.tr(string(problem))))
	}
	v.Sections = append(v.Sections, top)
	switch j.Tab {
	case "packing":
		c.packing(v, r)
	case "costs":
		c.costs(v, r)
		if t.CostsVisible() {
			c.sharedCosts(v, t)
		}
	case "review":
		issues := slices.DeleteFunc(r.Plans, func(p travel.Plan) bool { return !p.NeedsReview() })
		if r.Totals.DateOnly > 0 {
			v.Sections[0].Items = append(v.Sections[0].Items, caption(c.tr("coverage_time", r.Totals.DateOnly)))
		}
		if r.Buffer > 0 {
			v.Sections[0].Items = append(v.Sections[0].Items, caption(c.tr("minimum", r.Buffer)))
		}
		if len(issues) == 0 && len(r.Warnings) == 0 {
			c.emptyTrip(v, "no_review")
		} else {
			c.days(v, issues)
		}
	default:
		counts := r.Totals
		v.Sections[0].Items = append(v.Sections[0].Items, statGrid([]wire.Stat{
			{Label: c.tr("plans"), Value: strconv.Itoa(counts.Plans)},
			{Label: c.tr("recorded"), Value: r.Spending.Recorded + r.Spending.Unit},
			{Label: c.tr("packed"), Value: fmt.Sprintf("%d/%d", counts.Packed, counts.Bags)},
		}))
		v.Sections[0].Footer = c.tr("local")
		if len(r.Plans) == 0 {
			c.emptyTrip(v, "no_plans")
		} else {
			c.days(v, r.Plans)
		}
		if r.Start != "" {
			v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{button(c.tr("move"), &wire.Action{ID: "itinerary:move"}, wire.ButtonRoleNormal)}})
		}
	}
	return v
}

func (c *ctx) emptyTrip(v *wire.View, k string) {
	v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{
		{Type: wire.ComponentEmpty, Title: c.tr(k), Detail: c.tr(k + "_detail")},
	}})
}

func dateRange(start, end string) string {
	if start == "" || end == "" || start == end {
		return cmp.Or(start, end)
	}
	return start + " – " + end
}

func parts(values ...string) string {
	return strings.Join(slices.DeleteFunc(values, func(s string) bool { return s == "" }), " · ")
}

func (c *ctx) window(n int) (int, int) {
	j := c.st.J
	j.Page = min(j.Page, max(n-1, 0)/tripRows)
	start := j.Page * tripRows
	return start, min(n, start+tripRows)
}

func (c *ctx) pager(v *wire.View, n int) {
	if n <= tripRows {
		return
	}
	start, end := c.window(n)
	section := wire.Section{Footer: c.tr("range", start+1, end, n)}
	for _, key := range []string{"prev", "next"} {
		if key == "prev" && start == 0 || key == "next" && end == n {
			continue
		}
		section.Items = append(section.Items, button(c.tr(key), &wire.Action{ID: "itinerary:" + key}, wire.ButtonRoleNormal))
	}
	v.Sections = append(v.Sections, section)
}

func (c *ctx) days(v *wire.View, plans []travel.Plan) {
	start, end := c.window(len(plans))
	for i, p := range plans[start:end] {
		if i == 0 || p.Date != plans[start+i-1].Date {
			v.Sections = append(v.Sections, wire.Section{Title: cmp.Or(p.Date, c.tr("undated"))})
		}
		s := &v.Sections[len(v.Sections)-1]
		row, detail := c.planRow(p)
		s.Items = append(s.Items, row)
		// Native row subtitles are limited to two lines. Keep the peer
		// and the amount of a conflict readable at large text sizes.
		if detail != "" {
			s.Items = append(s.Items, caption(detail))
		}
	}
	c.pager(v, len(plans))
}

func zoneTitle(name string) string {
	// Keep named cities compact. Etc/GMT identifiers use reversed signs,
	// so do not strip the prefix and accidentally suggest a UTC offset.
	if i := strings.LastIndexByte(name, '/'); i >= 0 && !strings.HasPrefix(name, "Etc/") {
		return strings.ReplaceAll(name[i+1:], "_", " ")
	}
	return name
}

func (c *ctx) duration(minutes int64) string {
	if minutes < 60 {
		return c.tr("duration", minutes)
	}
	if minutes%60 == 0 {
		return c.tr("hours", minutes/60)
	}
	return c.tr("hours_minutes", minutes/60, minutes%60)
}

func (c *ctx) planRow(p travel.Plan) (wire.Component, string) {
	var timing, info, detail string
	var badge *wire.Badge
	if p.Timed() {
		from, to := p.StartClock, p.EndClock
		if p.StartZone != p.EndZone {
			from += " " + zoneTitle(p.StartZone)
		}
		if p.Date != p.EndDate {
			to = p.EndDate + " " + to
		}
		timing = from + " → " + to + " " + zoneTitle(p.EndZone)
		info = c.duration(p.Duration)
		if p.AllowOverlap {
			info = parts(info, c.tr("allow_overlap"))
		}
	} else if p.TimeProblem != "" {
		timing = c.tr(string(p.TimeProblem))
		if p.TimeProblem == travel.Undated {
			timing = c.tr("add_date")
		}
		if p.ProblemAt != "" {
			timing = parts(c.tr(p.ProblemAt), timing)
		}
		badge = &wire.Badge{Text: c.tr("checking"), Tone: wire.ToneCaution}
	} else {
		timing = c.tr("date_only")
		if p.EndDate != "" && p.EndDate != p.Date {
			timing = parts(timing, dateRange(p.Date, p.EndDate))
		}
	}
	if p.Outside {
		timing = parts(timing, c.tr(string(travel.Outside)))
		badge = &wire.Badge{Text: c.tr("checking"), Tone: wire.ToneCaution}
	}
	if gap := p.Connection; gap != nil && gap.Problem != "" {
		info = ""
		badge = &wire.Badge{Text: c.tr(string(gap.Problem)), Tone: wire.ToneCaution}
		if gap.Problem == travel.Overlap {
			badge.Tone = wire.ToneDanger
			detail = c.tr("overlap_detail", gap.AfterTitle, gap.OverlapMinutes)
		} else {
			detail = c.tr("gap_detail", gap.Minutes, gap.AfterTitle)
		}
	}
	row := c.linkRow(c.w.Entity(p.ID), cut(parts(timing, info, p.Place), maxText))
	row.Badge = badge
	return row, detail
}

func (c *ctx) packing(v *wire.View, r travel.Report) {
	if len(r.Bags) == 0 {
		c.emptyTrip(v, "no_packing")
		return
	}
	ratio := float64(r.Totals.Packed) / float64(r.Totals.Bags)
	v.Sections[0].Items = append(v.Sections[0].Items, wire.Component{Type: wire.ComponentProgress, Label: c.tr("packed"),
		Ratio: &ratio, Detail: fmt.Sprintf("%d/%d", r.Totals.Packed, r.Totals.Bags)})
	v.Sections[0].Footer = c.tr("pack_hint")
	start, end := c.window(len(r.Bags))
	for i, item := range r.Bags[start:end] {
		if i == 0 || item.Kind != r.Bags[start+i-1].Kind {
			v.Sections = append(v.Sections, wire.Section{Title: cmp.Or(item.Kind, c.tr("other"))})
		}
		s := &v.Sections[len(v.Sections)-1]
		row := c.linkRow(c.w.Entity(item.ID), "")
		action := "trip_pack:" + item.ID + ":" + item.Revision
		if c.r.UIVersion >= 6 {
			row.Key = "pack_" + item.ID
			row.Control = &wire.RowControl{Kind: wire.RowControlKindSwitch, Name: row.Key, On: item.Packed, Action: wire.Action{ID: action}}
			s.Items = append(s.Items, row)
		} else {
			label := "pack"
			if item.Packed {
				label = "unpack"
				row.Badge = &wire.Badge{Text: c.tr("packed"), Tone: wire.TonePositive}
			}
			s.Items = append(s.Items, row, button(c.tr(label), &wire.Action{ID: action + ":" + strconv.FormatBool(!item.Packed)}, wire.ButtonRoleNormal))
		}
	}
	c.pager(v, len(r.Bags))
}

func (c *ctx) costs(v *wire.View, r travel.Report) {
	if len(r.Plans) == 0 {
		c.emptyTrip(v, "no_plans")
		return
	}
	money := r.Spending
	stats := []wire.Stat{{Label: c.tr("recorded"), Value: money.Recorded + money.Unit}}
	if money.Budget != "" {
		balance := wire.Stat{Label: c.tr("remaining"), Value: money.Remaining + money.Unit}
		if money.Over {
			balance.Label, balance.Value, balance.Tone = c.tr("over"), strings.TrimPrefix(money.Remaining, "-")+money.Unit, wire.ToneDanger
		}
		stats = append(stats, wire.Stat{Label: c.tr("budget"), Value: money.Budget + money.Unit}, balance)
	}
	v.Sections[0].Items = append(v.Sections[0].Items, statGrid(stats))
	v.Sections[0].Footer = c.tr("coverage", money.Priced, money.Unpriced)
	if money.Unpriced > 0 {
		v.Sections[0].Footer = parts(v.Sections[0].Footer, c.tr("cost_hint"))
	}
	section := wire.Section{Title: c.tr("kind")}
	for _, g := range money.ByKind {
		amount := g.Recorded + money.Unit
		if g.Priced == 0 {
			amount = c.tr("no_cost")
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Title: cut(cmp.Or(g.Kind, c.tr("other")), maxTitle),
			Subtitle: c.tr("coverage", g.Priced, g.Unpriced), Value: amount})
	}
	v.Sections = append(v.Sections, section)
	if money.Unpriced > 0 {
		missing := slices.DeleteFunc(r.Plans, func(p travel.Plan) bool { return p.Cost != "" })
		start, end := c.window(len(missing))
		prices := wire.Section{Title: c.tr("unpriced")}
		for _, p := range missing[start:end] {
			prices.Items = append(prices.Items, c.linkRow(c.w.Entity(p.ID), p.Date))
		}
		v.Sections = append(v.Sections, prices)
		c.pager(v, len(missing))
	}
}
