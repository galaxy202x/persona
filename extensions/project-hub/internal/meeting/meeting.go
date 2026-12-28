// Package meeting turns completed KB meetings and recordings into structured topics anchored to original excerpts.
package meeting

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

type Line struct {
	Text, Kind, Anchor, Who string
	Owned                   bool
}

type Meeting struct {
	ID, Title, CleanTitle, URL, Version, RawRev, Number string
	HasBody                                             bool
	Projects, People, Refs                              []string
	At                                                  time.Time
	Lines                                               []Line
}

type meta struct {
	Title, Name, URL, Note, Content, Where, Kind string
	Sensitive                                    bool
	RecordingKind                                string `json:"recording_kind"`
	MeetingID                                    string `json:"meeting_id"`
	EventID                                      string `json:"event_id"`
	Number                                       string `json:"meeting_number"`
	Updated                                      time.Time
	Revision                                     int64
	MinutesVersion                               int `json:"minutes_version"`
	At                                           time.Time
	Start                                        time.Time `json:"started_at"`
	End                                          time.Time `json:"ended_at"`
	Duration                                     float64
	Projects, Attendees                          []string
	Calendar                                     struct {
		Title     string
		Attendees []string
	}
	Meeting struct{ Kind, ID, Name string }
}

var (
	endTime     = regexp.MustCompile(`结束\s*[:：]\s*(\d{4}-\d\d-\d\d \d\d:\d\d)`)
	correlation = regexp.MustCompile(`(?i)\b(meeting_number|meeting_id|event_id)\b[^\w\n]{1,16}([a-zA-Z0-9_-]+)`)
	checkbox    = regexp.MustCompile(`^[-*+]\s+\[([ xX])\]\s*(.*)$`)
	assignee    = regexp.MustCompile(`@([^@，,。；;]+)[，,。；;]*$`)
)

// Decode is only for on-demand backfill scans; event notifications never guess meeting completion from history windows or list timestamps.
func Decode(e wire.KBEntry, d wire.KBDetail, now time.Time, owner wire.KBOwner) (Meeting, bool) {
	return decode(e, d, now, owner, false)
}
func Changed(e wire.KBEntry, d wire.KBDetail, now time.Time, owner wire.KBOwner) (Meeting, bool) {
	return decode(e, d, now, owner, true)
}
func decode(e wire.KBEntry, d wire.KBDetail, now time.Time, owner wire.KBOwner, changed bool) (Meeting, bool) {
	var x meta
	if e.Sensitive || json.Unmarshal(d.Meta, &x) != nil || x.Sensitive || d.Kind != "" && d.Kind != e.Kind || d.ID != "" && d.ID != e.ID {
		return Meeting{}, false
	}
	if e.Kind == "recordings" {
		if !changed && x.End.IsZero() && x.Duration <= 0 && len(d.Minutes) == 0 {
			return Meeting{}, false
		}
		for _, kind := range []string{e.RecordingKind, x.RecordingKind, x.Kind} {
			if kind != "" && kind != "meeting" && kind != "recordings" {
				return Meeting{}, false
			}
		}
		if changed && x.Kind != "meeting" && x.RecordingKind != "meeting" && e.RecordingKind != "meeting" && x.Meeting.ID == "" && x.MeetingID == "" && len(d.Minutes) == 0 {
			return Meeting{}, false
		}
	}
	cleanTitle := ""
	for _, cand := range []string{x.Title, x.Name, e.Name, x.Calendar.Title, x.Meeting.Name} {
		if t := strings.TrimSpace(cand); t != "" {
			cleanTitle = t
			break
		}
	}
	m := Meeting{
		ID:         e.Kind + "/" + e.ID,
		Title:      e.Name + " " + x.Name + " " + x.Title + " " + x.Calendar.Title + " " + x.Meeting.Name,
		CleanTitle: cleanTitle,
		URL:        x.URL,
		Projects:   x.Projects,
		People:     append(x.Attendees, x.Calendar.Attendees...),
		At:         x.At,
		Number:     x.Number,
	}
	if m.At.IsZero() {
		m.At = x.Start
	}
	end := x.End
	if end.IsZero() && e.Kind == "events" {
		if match := endTime.FindStringSubmatch(x.Content); match != nil {
			end, _ = time.ParseInLocation("2006-01-02 15:04", match[1], time.FixedZone("CST", 8*3600))
		}
		if end.IsZero() && (changed || x.Content != "") {
			// Calendar events without an end time cannot trigger dispatch alone, but can enrich already-ingested meetings with context.
			if changed {
				return m, false
			}
			return Meeting{}, false
		}
	}
	if end.IsZero() && !m.At.IsZero() && x.Duration > 0 {
		end = m.At.Add(time.Duration(x.Duration * float64(time.Second)))
	}
	if m.At.IsZero() {
		m.At = end
	}
	if m.At.IsZero() {
		m.At = x.Updated
	}
	if m.At.IsZero() {
		m.At = e.Updated
	}
	if changed {
		if end.After(now) || m.At.After(now) {
			return Meeting{}, false
		}
	} else {
		if end.IsZero() {
			end = m.At.Add(time.Duration(x.Duration * float64(time.Second)))
			if x.Duration == 0 && e.Kind == "events" {
				end = end.Add(30 * time.Minute)
			}
		}
		if m.At.IsZero() || end.After(now) || end.Before(now.AddDate(0, 0, -7)) {
			return Meeting{}, false
		}
	}
	// Meeting numbers may be reused across recurring events and must not serve as KB IDs; trust only explicit association fields.
	link := func(kind, id string) {
		ref := kind + "/" + id
		if (kind != "events" && kind != "meetings") || id == "" || ref == m.ID || slices.Contains(m.Refs, ref) {
			return
		}
		for _, l := range d.Removed {
			if l.Kind == kind && l.ID == id {
				return
			}
		}
		for _, l := range d.Links {
			if l.Kind == kind && l.ID == id && l.Sensitive {
				return
			}
		}
		m.Refs = append(m.Refs, ref)
	}
	for _, l := range d.Links {
		if l.Sensitive {
			continue
		}
		link(l.Kind, l.ID)
		switch l.Kind {
		case "docs":
			m.URL += " " + l.ID
		case "projects":
			m.Projects = append(m.Projects, l.ID)
		case "people":
			m.People = append(m.People, l.ID)
		}
	}
	link(x.Meeting.Kind, x.Meeting.ID)
	link("meetings", e.MeetingID)
	link("events", x.EventID)
	if e.Kind == "meetings" && x.MeetingID != e.ID {
		link("events", x.MeetingID)
	} else {
		link("meetings", x.MeetingID)
	}
	if _, part, ok := strings.Cut(x.Content, "## Meeting Correlation"); ok {
		part, _, _ = strings.Cut(part, "\n## ")
		for _, match := range correlation.FindAllStringSubmatch(part, -1) {
			switch strings.ToLower(match[1]) {
			case "meeting_number":
				m.Number = match[2]
			case "meeting_id":
				link("meetings", match[2])
			case "event_id":
				link("events", match[2])
			}
		}
	}
	add := func(kind, text, anchor, who string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		if kind == "" {
			if match := checkbox.FindStringSubmatch(text); match != nil {
				if match[1] != " " {
					return
				}
				kind, text = "action", strings.TrimSpace(match[2])
				// A speaker is not an action-item owner; require an explicit, unambiguous trailing attribution.
				who = ""
				if tail := assignee.FindStringSubmatch(text); tail != nil {
					who = strings.TrimSpace(tail[1])
					text = strings.TrimSpace(strings.TrimSuffix(text, tail[0]))
					if strings.Contains(text, "@") {
						who = ""
					}
				}
				if text == "" {
					return
				}
			}
		}
		owned := false
		if kind == "action" {
			owned = who != "" && (who == owner.Name || slices.Contains(owner.Aliases, who) || who == "我" || who == "本人")
		} else if kind == "" {
			kind = Kind(text)
			owned = kind == "action" && (who == "" || who == owner.Name || who == "我" || who == "本人" || slices.Contains(owner.Aliases, who)) && (strings.HasPrefix(text, "我负责") || strings.HasPrefix(text, "我来") || strings.HasPrefix(text, "行动项：我负责") || strings.HasPrefix(text, "待办：我负责"))
		}
		m.Lines = append(m.Lines, Line{text, kind, anchor, who, owned})
	}
	var minutes wire.KBRecordingMinutes
	_ = json.Unmarshal(d.Minutes, &minutes)
	m.People = append(m.People, minutes.Attendees...)
	m.Title += " " + minutes.Title
	if t := strings.TrimSpace(minutes.Title); t != "" && m.CleanTitle == "" {
		m.CleanTitle = t
	}
	for _, p := range minutes.Points {
		add("", p.Text, fmt.Sprintf("%.1fs", p.At), p.Who)
	}
	for _, p := range minutes.Decisions {
		add("decisions", p.Text, fmt.Sprintf("%.1fs", p.At), "")
	}
	for _, p := range minutes.Actions {
		if p.TodoID == "" {
			add("action", p.What, fmt.Sprintf("%.1fs", p.At), p.Who)
		}
	}
	if len(m.Lines) == 0 && len(minutes.Actions) == 0 {
		body := strings.Join([]string{minutes.Markdown, x.Content, x.Note, d.Summary, d.Recent}, "\n")
		section := ""
		for i, s := range strings.Split(body, "\n") {
			s = strings.TrimSpace(s)
			if strings.HasPrefix(s, "#") {
				section = strings.ToLower(strings.TrimSpace(strings.TrimLeft(s, "#")))
				continue
			}
			if s == "" || endTime.MatchString(s) || strings.HasPrefix(s, "开始：") {
				continue
			}
			if section == "meeting correlation" && !checkbox.MatchString(s) {
				continue
			}
			if e.Kind == "events" && !checkbox.MatchString(s) && !slices.Contains([]string{"summary", "会议纪要", "纪要", "会议摘要", "会议总结", "decisions", "action items"}, section) && !policy.Has(s, "决定：", "决策：", "结论：", "行动项：", "待办：", "我负责", "我来") {
				continue
			}
			if !checkbox.MatchString(s) && policy.Has(s, "/minutes/", "/minute/") {
				m.URL += " " + s
				continue
			}
			add("", s, fmt.Sprintf("L%d", i+1), "")
		}
		if len(m.Lines) == 0 {
			for _, seg := range d.Segments {
				add("", seg.Text, fmt.Sprintf("%.1fs", seg.Start), "未核实发言者")
			}
		}
	}
	m.HasBody = len(m.Lines) > 0
	m.RawRev = store.Hash("meta", m.ID, m.CleanTitle, e.Revision, e.MinutesVersion, x.Revision, x.MinutesVersion, e.Updated.Unix(), x.Updated.Unix())[:16]
	m.Version = store.Hash(m, e.Revision, e.MinutesVersion, x.Revision, x.MinutesVersion)
	if m.At.IsZero() {
		m.At = now
	}
	return m, true
}

func Kind(text string) string {
	switch {
	case policy.Has(text, "待办", "行动项", "我负责", "我来"):
		return "action"
	case policy.Has(text, "拍板", "决定", "决策", "结论", "定为"):
		return "decisions"
	case policy.Has(text, "指标", "口径", "基线", "采样", "目标值", "%"):
		return "metrics"
	case policy.Has(text, "反馈", "评审", "返工"):
		return "stage"
	case policy.Has(text, "https://", "定稿", "方案链接"):
		return "pinned"
	}
	return "facts"
}

func (m *Meeting) Link(index map[string]Meeting) {
	for _, ref := range m.Refs {
		if parent, ok := index[ref]; ok {
			m.Title += " " + parent.Title
			if m.CleanTitle == "" && parent.CleanTitle != "" {
				m.CleanTitle = parent.CleanTitle
			}
			m.People = append(m.People, parent.People...)
			m.Projects = append(m.Projects, parent.Projects...)
			m.URL += " " + parent.URL
		}
	}
	m.Version = store.Hash(m.Version, m.Title, m.People, m.URL, m.Projects)
}

// Route restricts model output to returning existing project IDs per line number and forbids rewriting body text, owners, or generating actions.
func Route(m Meeting, ps []policy.Profile, s *store.State, hints map[int]string) []string {
	candidates := map[string]bool{}
	var defaults []string
	for _, p := range ps {
		hit := slices.ContainsFunc(p.LinkedKBProjects, func(id string) bool { return slices.Contains(m.Projects, id) }) || policy.Has(m.Title, p.Words()...)
		for _, person := range m.People {
			if slices.Contains(p.People, person) {
				hit = true
			}
		}
		if local := s.Projects[p.ID]; local != nil {
			for _, r := range local.Records {
				if r.Column == "pinned" && r.Status == "active" && policy.Has(m.URL, r.Content) {
					hit = true
				}
			}
			for _, name := range m.People {
				if slices.Contains(local.Settings.Contacts, name) {
					hit = true
				}
			}
		}
		if hit {
			defaults = append(defaults, p.ID)
			candidates[p.ID] = true
		}
		for _, l := range m.Lines {
			if policy.Has(l.Text, p.Words()...) {
				candidates[p.ID] = true
			}
		}
	}
	current := ""
	if len(defaults) == 1 {
		current = defaults[0]
	}
	out := make([]string, len(m.Lines))
	for i, l := range m.Lines {
		var hits []string
		for _, p := range ps {
			if policy.Has(l.Text, p.Words()...) {
				hits = append(hits, p.ID)
			}
		}
		switch {
		case len(hits) > 1:
			current = ""
		case len(hits) == 1:
			current = hits[0]
		case candidates[hints[i]]:
			current = hints[i]
		}
		out[i] = current
	}
	return out
}
