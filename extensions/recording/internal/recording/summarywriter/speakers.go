package summarywriter

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	minutesalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// Who said what in the minutes (docs/assistant/meeting-minutes.md "Speakers
// (#17674)"): the model reads the speaker number of each line, and the hub works
// out who holds a position from the line it cites, never the model. It does so
// when the minutes are stored, and again when the speakers change.

// setSpeakers works out who holds each position of doc with the speakers sp, and writes its text anew.
func setSpeakers(doc *minutesDoc, sp *docwriter.Speakers) {
	m := toAlgoMinutes(doc)
	attributeDebates(m.Debates, sp)
	doc.Debates = nil
	for _, d := range m.Debates {
		doc.Debates = append(doc.Debates, toDebateDoc(d))
	}
	clock := func(sec float64) string {
		return "[" + doc.Start.Add(time.Duration(sec*float64(time.Second))).Format("15:04:05") + "] "
	}
	opts := minutesRenderOptions(doc.Language, clock, minutesalgo.EscapeStars, func(p minutesalgo.StoredPosition) string {
		return positionWho(p, sp, minuteLabelTable[langCode(doc.Language)])
	})
	if m.Overview != nil {
		doc.Markdown = minutesalgo.RenderOverview(m, opts)
	} else {
		doc.Markdown = minutesalgo.RenderMinutes(m, opts)
	}
}

// updateSpeakers is recording id's minutes.json after its speakers became sp. It asks no model, tells nobody and keeps
// the version, so that to-dos can still be confirmed. nil when nothing changes, and for minutes that do not say where
// their positions were said: those stay as they are until they are made again.
func (s *Service) updateSpeakers(ctx context.Context, id kbdoc.DomainID, sp *docwriter.Speakers) ([]byte, error) {
	raw, err := s.loadPart(ctx, id, kbdoc.DocMinutes)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var doc minutesDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(doc.Debates, func(d minuteDebate) bool {
		return slices.ContainsFunc(d.Positions, func(p minuteDebatePosition) bool { return p.Span != nil })
	}) {
		return nil, nil
	}
	before, err := encodeDoc(&doc)
	if err != nil {
		return nil, err
	}
	setSpeakers(&doc, sp)
	after, err := encodeDoc(&doc)
	if err != nil || bytes.Equal(before, after) {
		return nil, err
	}
	return after, nil
}

// attributeDebates sets the speaker of each position and of the lines that back
// it: that of the line cited. It is unsure when the line's is, when the model
// read another holder or named somebody else, and when one speaker would hold
// two positions of the same disagreement.
func attributeDebates(debates []minutesalgo.StoredDebate, sp *docwriter.Speakers) {
	if !sp.Possible() {
		minutesalgo.ClearDebateSpeakerData(debates)
		return
	}
	speakerOf := func(span *minutesalgo.Span, est bool, over *map[minutesalgo.SpeakerID]float64, saidBy minutesalgo.SpeakerID, who string) (minutesalgo.SpeakerID, bool) {
		if span == nil || est {
			return "", false
		}
		if heard, ok := sp.Heard(span[0], span[1]); ok {
			*over = speakerSeconds[minutesalgo.SpeakerID](heard)
		}
		id, unsure := sp.Holder(speakerSeconds[docwriter.SpeakerID](*over))
		if id == "" {
			return "", false
		}
		name := sp.Name(id)
		return minutesalgo.SpeakerID(id), unsure || saidBy != "" && sp.Merged(docwriter.SpeakerID(saidBy)) != id ||
			who != "" && name != "" && !strings.EqualFold(strings.TrimSpace(who), strings.TrimSpace(name))
	}
	for _, d := range debates {
		holds := map[minutesalgo.SpeakerID]int{} // in how many positions
		for i := range d.Positions {
			p := &d.Positions[i]
			p.Speaker, p.SpeakerUnsure = speakerOf(p.Span, p.Est, &p.Over, p.SaidBy, p.Who)
			here := []minutesalgo.SpeakerID{p.Speaker}
			for k := range p.Also {
				a := &p.Also[k]
				a.Speaker, a.SpeakerUnsure = speakerOf(a.Span, a.Est, &a.Over, a.SaidBy, "")
				here = append(here, a.Speaker)
			}
			slices.Sort(here)
			for _, id := range slices.Compact(here) {
				holds[id]++
			}
		}
		for i := range d.Positions {
			p := &d.Positions[i]
			p.SpeakerUnsure = p.SpeakerUnsure || p.Speaker != "" && holds[p.Speaker] > 1
			for k := range p.Also {
				a := &p.Also[k]
				a.SpeakerUnsure = a.SpeakerUnsure || a.Speaker != "" && holds[a.Speaker] > 1
			}
		}
	}
}

// speakerSeconds is over with the speakers' ids as another package names them.
func speakerSeconds[B, A ~string](over map[A]float64) map[B]float64 {
	if len(over) == 0 {
		return nil
	}
	out := make(map[B]float64, len(over))
	for id, seconds := range over {
		out[B(id)] = seconds
	}
	return out
}

// positionWho is who a position is shown to be held by: its sure speakers, by
// the owner's name or else their number, and without one of its own the name the
// words gave. Empty: nobody can be told.
func positionWho(p minutesalgo.StoredPosition, sp *docwriter.Speakers, lb minuteLabels) string {
	var shown []string
	add := func(name string) {
		if name != "" && !slices.Contains(shown, name) {
			shown = append(shown, name)
		}
	}
	sure := func(id minutesalgo.SpeakerID, unsure bool) string {
		if id == "" || unsure {
			return ""
		}
		if name := sp.Name(docwriter.SpeakerID(id)); name != "" {
			return minutesalgo.EscapeStars(name)
		}
		return lb.speakerF(strings.TrimPrefix(string(id), "s"))
	}
	if own := sure(p.Speaker, p.SpeakerUnsure); own != "" {
		add(own)
	} else {
		add(minutesalgo.EscapeStars(p.Who))
	}
	for _, a := range p.Also {
		add(sure(a.Speaker, a.SpeakerUnsure))
	}
	if len(shown) == 0 {
		return ""
	}
	return lb.whoF(strings.Join(shown, lb.listSep))
}
