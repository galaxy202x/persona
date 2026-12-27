package summarywriter

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	livealgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	minutesalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
	swprompt "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter/prompts"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// listRecordingIDs pages through every domain id. The List snapshot only
// carries DomainID/Revision in the mem store; production returns snapshots.
func (s *Service) listRecordingIDs(ctx context.Context) ([]kbdoc.DomainID, error) {
	var out []kbdoc.DomainID
	cursor := ""
	for {
		page, err := s.store.List(ctx, kbdoc.ListQuery{Cursor: cursor, Limit: kbdoc.MaxListLimit})
		if err != nil {
			return nil, err
		}
		for _, snap := range page.Items {
			if snap.DomainID != "" {
				out = append(out, snap.DomainID)
			}
		}
		if !page.More || page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

type dueItem struct {
	id kbdoc.DomainID
	m  *Meta
}

func sortDueNewest(todo []dueItem) {
	sort.SliceStable(todo, func(i, j int) bool {
		return todo[i].m.StartedAt.After(todo[j].m.StartedAt)
	})
}

func calendarTitle(m *Meta) string {
	if m.Calendar != nil && m.Calendar.Title != "" {
		return m.Calendar.Title
	}
	if m.Meeting != nil {
		return m.Meeting.Name
	}
	return ""
}

func meetingName(m *Meta) string {
	if m.Meeting != nil {
		return m.Meeting.Name
	}
	return ""
}

func calendarLocation(m *Meta) string {
	if m.Calendar != nil {
		return m.Calendar.Location
	}
	return ""
}

func calendarAttendees(m *Meta) []string {
	if m.Calendar != nil {
		return m.Calendar.Attendees
	}
	return nil
}

func (s *Service) recordingTitle(m *Meta) string {
	if m.Title != "" {
		return m.Title
	}
	return calendarTitle(m)
}

// nameOf is what m is called now, by the rule and in the words of the writer of uploads.
func (s *Service) nameOf(m *Meta) string {
	return docwriter.RecordingName(m, s.zoneFor(m), s.owner().Language)
}

func (s *Service) promptOwner(m *Meta, lang string, photos *materialalgo.PhotoBook, arts *materialalgo.ArtifactBook) swprompt.Owner {
	return swprompt.Owner{
		Owner:     s.ownerNameOrDefault(),
		Language:  languagePromptName(s.languageOf(m)),
		Artifacts: arts != nil && len(arts.Artifacts) > 0,
		Online:    m.Device == "lark",
	}
}

// minutesPeople is who attended: the people the meeting platform says joined, else the calendar's attendees; joined
// says which.
func minutesPeople(st *docwriter.RecordingState) (people []string, joined bool) {
	return minutesalgo.MinutesPeople(minutesalgo.PeopleInput{CaptureParticipants: st.Joined(),
		HasCalendar: st.Meta.Calendar != nil, CalendarAttendees: calendarAttendees(st.Meta)})
}

func referenceSources(arts *materialalgo.ArtifactBook) []minutesalgo.ReferenceSource {
	if arts == nil {
		return nil
	}
	out := make([]minutesalgo.ReferenceSource, 0, len(arts.Artifacts))
	for _, a := range arts.Artifacts {
		out = append(out, minutesalgo.ReferenceSource{
			N: a.N, Kind: minutesalgo.ArtifactKind(a.Kind), Title: a.Title, URL: a.URL,
			Sharer: a.Sharer, At: a.At, HasImage: a.HasImage, UnreadableReason: a.UnreadableReason,
		})
	}
	return out
}

func citedSet(m *minutesalgo.Minutes) map[int]bool {
	out := map[int]bool{}
	add := func(n int) {
		if n > 0 {
			out[n] = true
		}
	}
	for _, p := range m.Points {
		add(p.Artifact)
	}
	for _, d := range m.Decisions {
		add(d.Artifact)
	}
	for _, a := range m.Actions {
		add(a.Artifact)
	}
	for _, o := range m.Open {
		add(o.Artifact)
	}
	if o := m.Overview; o != nil {
		for _, c := range o.Conclusions {
			add(c.Artifact)
		}
		for _, g := range o.Groups {
			for _, t := range g.Topics {
				for _, b := range t.Bullets {
					add(b.Artifact)
				}
			}
		}
	}
	return out
}

// keepTodosOnBuilt maps confirmed to-do ids from the previous minutes onto the
// new actions by task key and returns them keyed by new action index.
func keepTodosOnBuilt(built *minutesalgo.Minutes, old *minutesDoc) []string {
	oldActions := make([]minutesalgo.TodoAction, 0, len(old.Actions))
	for _, a := range old.Actions {
		oldActions = append(oldActions, minutesalgo.TodoAction{Who: a.Who, What: a.What, TodoID: minutesalgo.TodoID(a.TodoID)})
	}
	newActions := make([]minutesalgo.TodoAction, 0, len(built.Actions))
	for _, a := range built.Actions {
		newActions = append(newActions, minutesalgo.TodoAction{Who: a.Who, What: a.What})
	}
	minutesalgo.KeepTodos(newActions, oldActions)
	out := make([]string, len(newActions))
	for i := range newActions {
		out[i] = string(newActions[i].TodoID)
	}
	return out
}

func livealgoTitleLine(s string) string { return livealgo.TitleLine(s) }

func mergePartToPrompt(p minutesalgo.MergePart) swprompt.MinutesPart {
	out := swprompt.MinutesPart{Part: p.Part, From: p.From, To: p.To, Where: p.Where, Attendees: p.Attendees}
	note := func(n minutesalgo.MergeNote) swprompt.Note {
		return swprompt.Note{Line: n.Line, Photo: n.Photo, Artifact: n.Artifact, Text: n.Text,
			Who: n.Who, By: n.By, DueDate: n.DueDate, Topic: n.Topic, Speaker: n.Speaker}
	}
	for _, n := range p.Points {
		out.Points = append(out.Points, note(n))
	}
	for _, n := range p.Decisions {
		out.Decisions = append(out.Decisions, note(n))
	}
	for _, n := range p.Actions {
		out.Actions = append(out.Actions, note(n))
	}
	for _, n := range p.Open {
		out.Open = append(out.Open, note(n))
	}
	for _, d := range p.Debates {
		out.Debates = append(out.Debates, mergeDebateToPrompt(d))
	}
	return out
}

func mergeDebateToPrompt(d minutesalgo.MergeDebate) swprompt.Debate {
	out := swprompt.Debate{Question: d.Question, Topic: d.Topic, Settled: d.Settled,
		OutcomeText: d.OutcomeText, OutcomeLine: d.OutcomeLine}
	for _, p := range d.Positions {
		pd := swprompt.DebatePosition{Line: p.Line, Stance: p.Stance, Who: p.Who, Speaker: p.Speaker, Holder: p.Holder}
		for _, a := range p.Also {
			pd.Also = append(pd.Also, swprompt.DebateAlso{Line: a.Line, Speaker: a.Speaker, Holder: a.Holder})
		}
		out.Positions = append(out.Positions, pd)
	}
	return out
}

func mergePartsToAlgo(parts []swprompt.MinutesPart) []minutesalgo.NotedPart {
	// NotedLines needs the merge parts in algorithm shape; NotesForMerge output
	// already is that shape, but the prompt slice is a rendering DTO. Rebuild a
	// minimal noted projection from the prompt notes' citations.
	out := make([]minutesalgo.NotedPart, 0, len(parts))
	for _, p := range parts {
		np := minutesalgo.NotedPart{}
		add := func(n swprompt.Note) {
			np.Points = append(np.Points, minutesalgo.NotedCitation{Line: n.Line, Photo: n.Photo, Artifact: n.Artifact})
		}
		for _, n := range p.Points {
			add(n)
		}
		for _, n := range p.Decisions {
			add(n)
		}
		for _, n := range p.Actions {
			add(n)
		}
		for _, n := range p.Open {
			add(n)
		}
		for _, d := range p.Debates {
			nd := minutesalgo.NotedDebate{OutcomeLine: d.OutcomeLine}
			for _, pos := range d.Positions {
				npos := minutesalgo.NotedPosition{Line: pos.Line}
				for _, al := range pos.Also {
					npos.Also = append(npos.Also, minutesalgo.NotedAlso{Line: al.Line})
				}
				nd.Positions = append(nd.Positions, npos)
			}
			np.Debates = append(np.Debates, nd)
		}
		out = append(out, np)
	}
	return out
}

func algoParts(collected []collectedPart) []minutesalgo.Part {
	out := make([]minutesalgo.Part, 0, len(collected))
	for _, c := range collected {
		out = append(out, minutesalgo.Part{Lines: c.lines, Answer: c.answer})
	}
	return out
}

var errMinutesTodosNoop = errors.New("minutes todos unchanged")

// SetMinutesTodos records confirmed to-do ids against minutes version. When
// version matches the stored minutes the action ids are used directly;
// otherwise byTask maps "who\x00what" keys for a newer minutes generation.
func (s *Service) SetMinutesTodos(ctx context.Context, id string, version int, todos, byTask map[string]string) (*minutesDoc, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	var updated minutesDoc
	_, err = s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		raw, rerr := s.loadPart(ctx, did, kbdoc.DocMinutes)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if len(raw) == 0 {
			return kbdoc.Commit{}, ErrNotFound
		}
		var doc minutesDoc
		if uerr := json.Unmarshal(raw, &doc); uerr != nil {
			return kbdoc.Commit{}, uerr
		}
		changed := false
		switch {
		case doc.Version == version:
			for i := range doc.Actions {
				if t := todos[doc.Actions[i].ID]; t != "" && doc.Actions[i].TodoID != t {
					doc.Actions[i].TodoID, changed = t, true
				}
			}
		case byTask != nil:
			for i := range doc.Actions {
				key := minutesalgo.TodoKey(doc.Actions[i].Who, doc.Actions[i].What)
				if t := byTask[key]; t != "" && doc.Actions[i].TodoID == "" {
					doc.Actions[i].TodoID, changed = t, true
				}
			}
		default:
			return kbdoc.Commit{}, ErrMinutesStale
		}
		updated = doc
		if !changed {
			return kbdoc.Commit{}, errMinutesTodosNoop
		}
		// Re-render is not needed for todo ids. meta.json goes with the minutes:
		// it moves the record's number, so that a change of the speakers that read
		// them before is saved over them with the to-dos, not without.
		docRaw, eerr := encodeDoc(&doc)
		if eerr != nil {
			return kbdoc.Commit{}, eerr
		}
		metaRaw, eerr := encodeMeta(cur)
		if eerr != nil {
			return kbdoc.Commit{}, eerr
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMinutes, Content: docRaw}, {Kind: kbdoc.DocMeta, Content: metaRaw}},
		}, nil
	})
	if err != nil && !errors.Is(err, errMinutesTodosNoop) {
		return nil, err
	}
	return &updated, nil
}
