package summarywriter

import (
	"time"

	minutesalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
)

// toMinutesDoc maps the pure built minutes onto the tagged minutes.json shape,
// carrying the version/revision/timestamps the orchestration assigns.
func toMinutesDoc(m *minutesalgo.Minutes, version, revision int64, generatedAt time.Time, lang string) *minutesDoc {
	d := &minutesDoc{
		Version: int(version), Revision: revision, GeneratedAt: generatedAt,
		Title: m.Title, When: m.When, Where: m.Where, Attendees: m.Attendees,
		Partial: m.Partial, MaterialsTruncated: m.MaterialsTruncated, Language: lang,
		Markdown: m.Markdown, Start: m.Start, End: m.End,
	}
	for _, p := range m.Points {
		d.Points = append(d.Points, minutePoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, p := range m.Decisions {
		d.Decisions = append(d.Decisions, minutePoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, a := range m.Actions {
		d.Actions = append(d.Actions, minuteAction{
			ID: string(a.ID), Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate,
			At: a.At, Photo: a.Photo, Artifact: a.Artifact,
		})
	}
	for _, o := range m.Open {
		d.Open = append(d.Open, minuteItem{Text: o.Text, At: o.At, Photo: o.Photo, Artifact: o.Artifact})
	}
	if m.Overview != nil {
		d.Overview = toOverviewDoc(m.Overview)
	}
	for _, db := range m.Debates {
		d.Debates = append(d.Debates, toDebateDoc(db))
	}
	for _, r := range m.References {
		d.References = append(d.References, minuteReference{
			N: r.N, Kind: string(r.Kind), Title: r.Title, URL: r.URL, Sharer: r.Sharer, At: r.At,
			Cited: r.Cited, HasImage: r.HasImage, UnreadableReason: r.UnreadableReason,
		})
	}
	return d
}

func toOverviewDoc(o *minutesalgo.Overview) *minuteOverview {
	d := &minuteOverview{Headline: o.Headline}
	for _, c := range o.Conclusions {
		d.Conclusions = append(d.Conclusions, minuteConclusion{
			Text: c.Text, Strong: c.Strong, At: c.At, Photo: c.Photo, Artifact: c.Artifact,
		})
	}
	for _, g := range o.Groups {
		gd := minuteGroup{Title: g.Title}
		for _, t := range g.Topics {
			td := minuteTopic{Title: t.Title, Icon: t.Icon}
			for _, b := range t.Bullets {
				td.Bullets = append(td.Bullets, minuteBullet{
					Text: b.Text, Strong: b.Strong, At: b.At, Photo: b.Photo, Artifact: b.Artifact,
					Who: b.Who, Decision: b.Decision,
				})
			}
			gd.Topics = append(gd.Topics, td)
		}
		d.Groups = append(d.Groups, gd)
	}
	return d
}

func toDebateDoc(db minutesalgo.StoredDebate) minuteDebate {
	d := minuteDebate{Question: db.Question, Topic: db.Topic, Status: string(db.Status), At: db.At}
	for _, p := range db.Positions {
		pd := minuteDebatePosition{
			Stance: p.Stance, At: p.At, Span: p.Span, Est: p.Est, Over: p.Over, SaidBy: string(p.SaidBy),
			Speaker: string(p.Speaker), SpeakerUnsure: p.SpeakerUnsure, Who: p.Who,
		}
		for _, a := range p.Also {
			pd.Also = append(pd.Also, minuteDebateAlso{
				At: a.At, Span: a.Span, Est: a.Est, Over: a.Over, SaidBy: string(a.SaidBy),
				Speaker: string(a.Speaker), SpeakerUnsure: a.SpeakerUnsure,
			})
		}
		d.Positions = append(d.Positions, pd)
	}
	if db.Outcome != nil {
		d.Outcome = &minuteDebateOutcome{Text: db.Outcome.Text, At: db.Outcome.At, Decision: db.Outcome.Decision}
	}
	return d
}

// toAlgoMinutes maps a minutesDoc back to the shape the algorithm renders.
func toAlgoMinutes(d *minutesDoc) *minutesalgo.Minutes {
	m := &minutesalgo.Minutes{
		Title: d.Title, When: d.When, Where: d.Where, Attendees: d.Attendees,
		Language: d.Language, Start: d.Start, End: d.End, Markdown: d.Markdown,
		Partial: d.Partial, MaterialsTruncated: d.MaterialsTruncated,
	}
	for _, p := range d.Points {
		m.Points = append(m.Points, minutesalgo.BuiltPoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, p := range d.Decisions {
		m.Decisions = append(m.Decisions, minutesalgo.BuiltPoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, a := range d.Actions {
		m.Actions = append(m.Actions, minutesalgo.BuiltAction{
			ID: minutesalgo.ActionID(a.ID), Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate,
			At: a.At, Photo: a.Photo, Artifact: a.Artifact,
		})
	}
	for _, o := range d.Open {
		m.Open = append(m.Open, minutesalgo.BuiltItem{Text: o.Text, At: o.At, Photo: o.Photo, Artifact: o.Artifact})
	}
	if d.Overview != nil {
		m.Overview = toAlgoOverview(d.Overview)
	}
	for _, db := range d.Debates {
		m.Debates = append(m.Debates, toAlgoDebate(db))
	}
	for _, r := range d.References {
		m.References = append(m.References, minutesalgo.MinutesReference{
			N: r.N, Kind: minutesalgo.ArtifactKind(r.Kind), Title: r.Title, URL: r.URL, Sharer: r.Sharer, At: r.At,
			Cited: r.Cited, HasImage: r.HasImage, UnreadableReason: r.UnreadableReason,
		})
	}
	return m
}

func toAlgoOverview(d *minuteOverview) *minutesalgo.Overview {
	o := &minutesalgo.Overview{Headline: d.Headline}
	for _, c := range d.Conclusions {
		o.Conclusions = append(o.Conclusions, minutesalgo.CardConclusion{
			Text: c.Text, Strong: c.Strong, At: c.At, Photo: c.Photo, Artifact: c.Artifact,
		})
	}
	for _, gd := range d.Groups {
		g := minutesalgo.CardGroup{Title: gd.Title}
		for _, td := range gd.Topics {
			t := minutesalgo.CardTopic{Title: td.Title, Icon: td.Icon}
			for _, b := range td.Bullets {
				t.Bullets = append(t.Bullets, minutesalgo.CardBullet{
					Text: b.Text, Strong: b.Strong, At: b.At, Photo: b.Photo, Artifact: b.Artifact,
					Who: b.Who, Decision: b.Decision,
				})
			}
			g.Topics = append(g.Topics, t)
		}
		o.Groups = append(o.Groups, g)
	}
	return o
}

func toAlgoDebate(d minuteDebate) minutesalgo.StoredDebate {
	db := minutesalgo.StoredDebate{Question: d.Question, Topic: d.Topic, Status: minutesalgo.DebateStatus(d.Status), At: d.At}
	for _, pd := range d.Positions {
		p := minutesalgo.StoredPosition{
			Stance: pd.Stance, At: pd.At, Span: pd.Span, Est: pd.Est, Over: pd.Over, SaidBy: minutesalgo.SpeakerID(pd.SaidBy),
			Speaker: minutesalgo.SpeakerID(pd.Speaker), SpeakerUnsure: pd.SpeakerUnsure, Who: pd.Who,
		}
		for _, a := range pd.Also {
			p.Also = append(p.Also, minutesalgo.StoredAlso{
				At: a.At, Span: a.Span, Est: a.Est, Over: a.Over, SaidBy: minutesalgo.SpeakerID(a.SaidBy),
				Speaker: minutesalgo.SpeakerID(a.Speaker), SpeakerUnsure: a.SpeakerUnsure,
			})
		}
		db.Positions = append(db.Positions, p)
	}
	if d.Outcome != nil {
		db.Outcome = &minutesalgo.StoredOutcome{Text: d.Outcome.Text, At: d.Outcome.At, Decision: d.Outcome.Decision}
	}
	return db
}
