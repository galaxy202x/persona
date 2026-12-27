package summarywriter

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	recapalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/recapalgo"
	swprompt "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter/prompts"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// DayRecapResult reports one generated recap.
type dayRecapResult struct {
	ID      kbdoc.DomainID
	Version int
	Final   bool
	Recap   *recapDoc
}

// DayRecapResult is the exported alias of the unexported result record.
type DayRecapResult = dayRecapResult

// WithPushChannels sets the destination channels a recap is delivered to
// (for example ["push", "room"]). Delivery receipts dedupe against them.
func WithPushChannels(channels ...string) Option {
	return func(s *Service) { s.pushChannels = channels }
}

// errDayChanged: the all-day recording a round read was deleted, trimmed or repaired since: its next round reads it again.
var errDayChanged = errors.New("the all-day recording changed under its recap")

// WriteDayRecaps is a round over the all-day recordings: it makes due what became due (recapsArmed), sends the notices
// that are due, then reads the finished hours that have no notes yet and writes the recaps that are due, for at most
// max recordings. It returns the number of recaps written. Text that keeps arriving costs one call an hour.
func (s *Service) WriteDayRecaps(ctx context.Context, max int) (int, error) {
	if max <= 0 {
		max = 10
	}
	ids, err := s.listRecordingIDs(ctx)
	if err != nil {
		return 0, err
	}
	var all []dueItem
	for _, id := range ids {
		m, _, exists, err := s.loadMeta(ctx, id)
		if err != nil {
			return 0, err
		}
		if exists {
			all = append(all, dueItem{id, m})
		}
	}
	s.keepOnly(all)
	now, days := s.clock(), dayMetas(all)
	for _, d := range days {
		s.uploads.last(d.m) // before this round saves anything
	}
	var first error // the round goes on after one that failed, unless every other would fail alike
	failed := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for i, d := range days {
		others := dayPushOf(days, d.id, d.m.Day)
		if probe := *d.m; !s.recapsArmed(&probe, now, others) {
			continue
		}
		var saved *Meta
		if _, err := s.commitMeta(ctx, d.id, func(cur *Meta) {
			if cur.Kind == KindDay && !cur.Trimmed() {
				s.recapsArmed(cur, now, others)
			}
			saved = cur
		}); err != nil {
			failed(err)
			continue
		}
		days[i].m = saved
		s.later.drop(d.id) // something new is due: it does not sit out the waits of what was before
	}
	_, err = s.PushDayRecaps(ctx, 0)
	failed(err)
	var todo []dueItem
	for _, d := range days {
		if s.later.waiting(d.id, d.m, now) {
			continue
		}
		if recapIsDue(d.m, now) || d.m.Chars > 0 && d.m.RecapNotedText < d.m.TextRev {
			todo = append(todo, d)
		}
	}
	sort.SliceStable(todo, func(i, j int) bool {
		if a, b := recapIsDue(todo[i].m, now), recapIsDue(todo[j].m, now); a != b {
			return a
		}
		return todo[i].m.StartedAt.After(todo[j].m.StartedAt)
	})
	n, worked := 0, 0
	for _, d := range todo {
		if worked >= max || ctx.Err() != nil {
			break
		}
		res, called, err := s.runDay(ctx, d.id)
		if called {
			worked++
		}
		if res != nil {
			n++
		}
		if isModelOutage(err) {
			return n, nil
		}
		if !errors.Is(err, errDayChanged) {
			failed(err)
		}
	}
	return n, first
}

func recapIsDue(m *Meta, now time.Time) bool {
	return m.RecapDue != nil && !recapTargetFailed(m.RecapDue) && !recapWaiting(m.RecapDue, now)
}

// AskDayRecap arms and immediately writes a day recap (manual ask). Silent
// keeps a historical refresh from arming a push; it never downgrades a
// non-silent due.
func (s *Service) AskDayRecap(ctx context.Context, id string, silent bool) (*DayRecapResult, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	if err := s.armDayRecap(ctx, id, silent); err != nil {
		return nil, err
	}
	res, _, err := s.runDay(ctx, did)
	if err == nil && res == nil {
		return nil, ErrRecordingIncomplete // an hour the model could not read yet: the round goes on with it
	}
	return res, err
}

// RecapTarget is the meta.json due marker (same fields as the wire mirror).
type RecapTarget = matwire.RecapTarget

// coverageTo is how far the recording's text reaches: coverage.to when the
// phone sent one, duration otherwise (recordingwire.CoverageTo).
func coverageTo(m *Meta) float64 {
	if m.Coverage != nil {
		return m.Coverage.To
	}
	return m.Duration
}

func recapTargetFailed(t *RecapTarget) bool {
	return t.Fails >= sUnusableTries || t.Timeouts >= sTimeoutTries
}

func recapWaiting(t *RecapTarget, now time.Time) bool {
	return !t.RetryAt.IsZero() && t.RetryAt.After(now)
}

func planRecap(m *Meta) {
	switch {
	case m.Trimmed():
		m.RecapDue = nil
	case m.RecapDue != nil && recapTargetFailed(m.RecapDue):
		m.RecapState = stateFailed
	case m.RecapDue != nil:
		m.RecapState = statePending
	case m.RecapVersion > 0:
		m.RecapState = stateReady
	default:
		m.RecapState = ""
	}
}

// runDay reads the finished hours of an all-day recording that have no notes yet, and writes its recap when one is due:
// one more call over the notes of the hours, the one in progress read as well then. called: the model was asked.
func (s *Service) runDay(ctx context.Context, did kbdoc.DomainID) (res *dayRecapResult, called bool, err error) {
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, ErrNotFound
	}
	if m.Kind != KindDay {
		return nil, false, errors.New("not an all-day recording")
	}
	if m.Trimmed() {
		return nil, false, ErrTranscriptExpired
	}
	segRaw, err := s.loadPart(ctx, did, kbdoc.DocSegments)
	if err != nil {
		return nil, false, err
	}
	var segs []matwire.RecordingSegment
	if len(segRaw) > 0 {
		if err := json.Unmarshal(segRaw, &segs); err != nil {
			return nil, false, err
		}
	}

	now, zone := s.clock(), s.zoneFor(m)
	lang := langCode(s.languageOf(m))
	start := m.StartedAt
	target, due := m.RecapDue, recapIsDue(m, now)
	lines, to := recapalgo.RecapLines(toRecapSegments(segs), coverageTo(m), m.Coverage != nil)
	gaps := recapCoverageGaps(m)
	held := recapalgo.PendingGaps(gaps, m.Coverage != nil && !m.Complete && now.Before(s.dayCutoff(m)))
	chunks := recapalgo.DayChunks(lines, start, zone, to, held)
	selected, partial := recapalgo.SelectChunks(chunks)
	notes, _, err := s.readDayNotes(ctx, did)
	if err != nil {
		return nil, false, err
	}
	if notes.Base != m.Base && len(notes.Chunks) > 0 { // one written while the owner changed the text may still quote it
		if notes, err = s.changeDayNotes(ctx, did, m.Base, chunks, func(*recapalgo.Notes) {}); err != nil {
			return nil, false, err
		}
	}
	if len(lines) == 0 {
		if due { // no text to recap: none
			err = s.changeTarget(ctx, did, target, func(cur *Meta) { cur.RecapDue = nil })
		}
		return nil, false, err
	}

	owner := swprompt.Owner{Owner: s.ownerNameOrDefault(), Language: languagePromptName(s.languageOf(m))}
	day := swprompt.Day{
		Pinned: m.Tagging.Pinned, Title: m.Title, Day: m.Day,
		Zone: zone.String(), Language: m.Language,
	}
	if d, err := time.Parse(time.DateOnly, m.Day); err == nil {
		day.Weekday = weekdayZH[d.Weekday()]
	}
	if m.Part > 1 {
		day.Part = m.Part
	}
	settled := true // every finished hour has its notes, or was given up
	for _, c := range selected {
		note := notes.Chunk(c.Hash)
		switch {
		case !c.Finished && !due: // the hour in progress: read only for a recap
			continue
		case note != nil && (note.Noted || note.GaveUp(m.Base, sUnusableTries, sTimeoutTries)):
			continue
		case note.Waiting(m.Base, now):
			settled = false
			continue
		}
		called = true
		from, toClock := chunkClocks(c, start, zone)
		var made recapalgo.ChunkNote
		err := s.askPart(ctx, did, PurposeCompress, swprompt.DaySystem(owner), swprompt.DayUser(swprompt.DayInput{
			Day: day, From: from, To: toClock, Transcript: recapalgo.RenderDayLines(c.Lines, start, zone),
		}), recapNoteTokens, func(raw []byte) error {
			ans, err := decodeRecapAnswer(raw)
			made = recapalgo.ChunkNotes(ans, c)
			return err
		})
		timedOut := false
		switch {
		case err == nil:
		case isModelOutage(err) || errors.Is(err, context.Canceled) || errors.Is(err, ErrModelFailed):
			s.waitForModel(did, m, notes, err)
			return nil, called, err
		default: // the model read this hour and failed on it: counted for the hour
			settled = false
			_, timedOut = classifyMinutesError(err)
			made = recapalgo.ChunkNote{Hash: c.Hash, FromN: c.Lines[0].N, ToN: c.Lines[len(c.Lines)-1].N, Base: m.Base}
			made.Fails, made.Timeouts = note.Tries(m.Base)
			if note != nil && note.Base == m.Base {
				made.RetryAt = note.RetryAt
			}
			if timedOut {
				made.Timeouts++
				made.RetryAt = now.Add(minutesRetryBackoff(made.Timeouts)).UTC()
			} else {
				made.Fails++
			}
		}
		if notes, err = s.changeDayNotes(ctx, did, m.Base, chunks, func(n *recapalgo.Notes) {
			if old := n.Chunk(c.Hash); old != nil {
				*old = made
				return
			}
			n.Chunks = append(n.Chunks, made)
		}); errors.Is(err, errDayChanged) {
			s.parts.drop(did)
			return nil, called, err
		} else if err != nil {
			s.tryLater(did, m, "", nil, err) // the answer is kept: it is only stored again
			return nil, called, err
		}
		s.parts.drop(did)    // they are stored
		if timedOut && due { // slow, not wrong: the recap waits with the hour, and it counts against both
			return nil, called, s.recapFailed(ctx, did, target, true, ErrModelTimeout)
		}
	}
	if settled && m.RecapNotedText < m.TextRev {
		if _, err := s.changeDayNotes(ctx, did, m.Base, chunks, func(*recapalgo.Notes) {}); err != nil { // those of the hours it has now
			return nil, called, err
		}
		if err := s.changeTarget(ctx, did, nil, func(cur *Meta) {
			if cur.Base == m.Base {
				cur.RecapNotedText = max(cur.RecapNotedText, m.TextRev)
			}
		}); err != nil {
			return nil, called, err
		}
	}
	if !due {
		return nil, called, nil
	}

	// The recap is made of every hour's notes: one that still waits holds it back, one given up is left out.
	var read []recapalgo.Line
	var kept []recapalgo.ChunkNote
	for _, c := range selected {
		note := notes.Chunk(c.Hash)
		switch {
		case note != nil && note.Noted:
			read, kept = append(read, c.Lines...), append(kept, *note)
		case note != nil && note.GaveUp(m.Base, sUnusableTries, sTimeoutTries):
			partial = true
		default:
			return nil, called, nil
		}
	}
	if len(kept) == 0 {
		return nil, called, s.recapFailed(ctx, did, target, false, ErrModelNoObject)
	}
	meetings := s.dayMeetings(ctx, m, now)
	points, actions := max(3, recapMergePoints/len(kept)), max(2, recapMergeActions/len(kept))
	noted, bounds := map[int]bool{}, map[int]bool{} // lines the notes' items cite, and their entries' spans
	mergeIn := swprompt.DayMergeInput{Day: day, Meetings: promptMeetings(meetings), Partial: partial}
	for _, note := range kept {
		part := recapalgo.NotesForDay(note, points, actions)
		from, toClock := chunkClocks(recapalgo.FindChunk(selected, note.Hash), start, zone)
		dc := swprompt.DayChunk{From: from, To: toClock, Summary: part.Summary}
		for _, e := range part.Entries {
			bounds[e.FromLine], bounds[e.ToLine] = true, true
			de := swprompt.DayEntry{FromLine: e.FromLine, ToLine: e.ToLine, Kind: string(e.Kind), Title: e.Title}
			for _, p := range e.Points {
				noted[p.Line] = true
				de.Points = append(de.Points, swprompt.Note{Line: p.Line, Text: p.Text, Who: p.Who})
			}
			dc.Entries = append(dc.Entries, de)
		}
		for _, a := range part.Actions {
			noted[a.Line] = true
			dc.Actions = append(dc.Actions, swprompt.Note{Line: a.Line, Text: a.Text, Who: a.Who, By: a.By, DueDate: a.DueDate})
		}
		mergeIn.Chunks = append(mergeIn.Chunks, dc)
	}
	called = true
	var rc *recapalgo.Recap
	if err := s.askPart(ctx, did, PurposeCompress, swprompt.DayMergeSystem(owner), swprompt.DayMergeUser(mergeIn), recapMergeTokens, func(raw []byte) error {
		ans, err := decodeRecapAnswer(raw)
		if err != nil {
			return err
		}
		rc, err = recapalgo.BuildDayRecap(recapalgo.BuildInput{
			Day: m.Day, StartedAt: start, CoverageGaps: gaps, CoverTo: recapalgo.FindChunk(selected, kept[len(kept)-1].Hash).End,
			Answer: ans, Read: read, Noted: noted, Bounds: bounds, Meetings: meetings,
		})
		return err
	}); err != nil {
		if isModelOutage(err) || errors.Is(err, context.Canceled) || errors.Is(err, ErrModelFailed) {
			s.waitForModel(did, m, notes, err)
			return nil, called, err
		}
		_, timedOut := classifyMinutesError(err)
		return nil, called, s.recapFailed(ctx, did, target, timedOut, err)
	}
	rc.Partial = partial
	finalReason := ""
	switch {
	case m.Complete:
		finalReason = dueComplete
	case target.Reason == dueCutoff || !now.Before(s.dayCutoff(m)):
		finalReason = dueCutoff
	}
	rc.Final = finalReason != ""
	if _, err := s.changeDayNotes(ctx, did, m.Base, chunks, func(*recapalgo.Notes) {}); err != nil {
		s.tryLater(did, m, "", nil, err)
		return nil, called, err
	}
	res, err = s.storeDayRecap(ctx, did, m, target, rc, finalReason, lang, now)
	return res, called, err
}

// waitForModel has recording id wait longer each time after a call that failed without a reason; hours that got their
// notes since the last one start the waits over.
func (s *Service) waitForModel(id kbdoc.DomainID, m *Meta, notes recapalgo.Notes, err error) {
	if !errors.Is(err, ErrModelFailed) {
		return
	}
	noted := 0
	for _, c := range notes.Chunks {
		if c.Noted {
			noted++
		}
	}
	s.later.put(id, m, "", nil, err, s.clock(), noted)
}

// changeTarget changes recording id's meta with fn, for target only while that is still the one due (nil: always).
func (s *Service) changeTarget(ctx context.Context, id kbdoc.DomainID, target *RecapTarget, fn func(*Meta)) error {
	_, err := s.commitMeta(ctx, id, func(cur *Meta) {
		if target == nil || cur.RecapDue != nil && cur.RecapDue.N == target.N {
			fn(cur)
			planRecap(cur)
		}
	})
	return err
}

// recapFailed counts a try of target that the model failed on, and returns cause. After three answers nothing could be
// read from, or four that did not come in time, the recap has failed; the page says so, no notice does.
func (s *Service) recapFailed(ctx context.Context, id kbdoc.DomainID, target *RecapTarget, timedOut bool, cause error) error {
	now := s.clock()
	if err := s.changeTarget(ctx, id, target, func(cur *Meta) {
		due := *cur.RecapDue
		if timedOut {
			due.Timeouts++
			due.RetryAt = now.Add(minutesRetryBackoff(due.Timeouts)).UTC()
		} else {
			due.Fails++
		}
		cur.RecapDue = &due
	}); err != nil {
		if m, _, exists, lerr := s.loadMeta(ctx, id); lerr == nil && exists {
			s.tryLater(id, m, "", nil, err) // it could not be counted, so it waits: the call was paid for
		}
		return err
	}
	return cause
}

// storeDayRecap stores rc, made from m for target, with the day's notice when it is due with it, and sends that.
func (s *Service) storeDayRecap(ctx context.Context, did kbdoc.DomainID, m *Meta, target *RecapTarget, rc *recapalgo.Recap, finalReason, lang string, now time.Time) (*dayRecapResult, error) {
	start, zone, final := m.StartedAt, s.zoneFor(m), rc.Final
	others, err := s.otherPushes(ctx, did, m.Day)
	if err != nil {
		return nil, err
	}

	clock := func(sec float64) string {
		return start.Add(time.Duration(sec * float64(time.Second))).In(zone).Format("15:04")
	}
	markdown := recapalgo.RenderDayRecap(rc, recapRenderOptions(lang, clock))

	// Version carry-forward.
	var oldDoc *recapDoc
	if raw, err := s.loadPart(ctx, did, kbdoc.DocRecap); err != nil {
		s.tryLater(did, m, "", nil, err)
		return nil, err
	} else if len(raw) > 0 {
		var old recapDoc
		if json.Unmarshal(raw, &old) == nil {
			oldDoc = &old
		}
	}
	version := m.RecapVersion + 1
	if oldDoc != nil && oldDoc.Version+1 > version {
		version = oldDoc.Version + 1
	}
	generatedAt := s.clock().UTC()

	// summary.md: the recap summary owns it unless the user locked the field.
	lockedSummary := containsString(m.Tagging.LockedFields, "summary")
	var summaryPart *kbdoc.DocPart
	var deleteSummary []kbdoc.DocKind
	if strings.TrimSpace(rc.Summary) != "" && !lockedSummary {
		summaryPart = &kbdoc.DocPart{Kind: kbdoc.DocSummary, Content: []byte(strings.TrimSpace(rc.Summary) + "\n")}
	} else if strings.TrimSpace(rc.Summary) == "" && !lockedSummary {
		deleteSummary = []kbdoc.DocKind{kbdoc.DocSummary}
	}

	var doc *recapDoc
	_, err = s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		if cur.Trimmed() {
			return kbdoc.Commit{}, ErrTranscriptExpired
		}
		if cur.Base != m.Base {
			return kbdoc.Commit{}, errDayChanged
		}
		nextVersion := max(version, cur.RecapVersion+1)
		rcCopy := *rc
		rcCopy.Actions = append([]recapalgo.Action(nil), rc.Actions...)
		keepRecapTodos(&rcCopy, cur)
		attemptDoc := toRecapDoc(&rcCopy, markdown, nextVersion, m.Revision, generatedAt, lang, finalReason)
		docRaw, err := encodeDoc(attemptDoc)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		doc = attemptDoc
		s.pushWithRecap(cur, target, final, now, others) // before the version says that the day has a recap
		cur.RecapVersion = nextVersion
		cur.RecapRev = m.Revision
		cur.RecapText = m.TextRev
		cur.RecapFinal = final
		if cur.RecapDue != nil && cur.RecapDue.N == target.N {
			cur.RecapDue = nil // else another became due meanwhile
		}
		planRecap(cur)
		if final && cur.RecapFinalAt.IsZero() {
			cur.RecapFinalAt = generatedAt
		}
		cur.Updated = generatedAt
		cur.Name = s.nameOf(cur)
		rawMeta, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		docs := []kbdoc.DocPart{
			{Kind: kbdoc.DocRecap, Content: docRaw},
			{Kind: kbdoc.DocMeta, Content: rawMeta},
		}
		if summaryPart != nil {
			docs = append(docs, *summaryPart)
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         docs,
			DeleteDocs:   deleteSummary,
		}, nil
	})
	if err != nil {
		s.tryLater(did, m, "", nil, err)
		return nil, err
	}
	s.later.drop(did)
	s.parts.drop(did)

	_, _ = s.PushDayRecaps(ctx, 0) // one that fails is sent again by a later round
	return &dayRecapResult{ID: did, Version: doc.Version, Final: final, Recap: doc}, nil
}

const (
	recapNoteTokens  = 6000
	recapMergeTokens = 8000
	recapNotePoints  = 20
	recapNoteActions = 12

	recapMergePoints  = 300 // what the last call reads of all the hours' notes
	recapMergeActions = 100
)

func recapCoverageGaps(m *Meta) []recapalgo.Gap {
	if m.Coverage == nil {
		return nil
	}
	out := make([]recapalgo.Gap, 0, len(m.Coverage.Gaps))
	for _, g := range m.Coverage.Gaps {
		out = append(out, recapalgo.Gap{From: g.From, To: g.To, Reason: recapalgo.GapReason(g.Reason)})
	}
	return out
}

func toRecapSegments(in []matwire.RecordingSegment) []recapalgo.Segment {
	out := make([]recapalgo.Segment, len(in))
	for i, sg := range in {
		out[i] = recapalgo.Segment{N: sg.N, Start: sg.Start, End: sg.End, Text: sg.Text}
	}
	return out
}

func chunkClocks(c recapalgo.Chunk, start time.Time, zone *time.Location) (string, string) {
	return recapalgo.RecapClock(start, c.Lines[0].At, zone), recapalgo.RecapClock(start, c.Lines[len(c.Lines)-1].At, zone)
}

func promptMeetings(in []recapalgo.Meeting) []swprompt.DayMeeting {
	out := make([]swprompt.DayMeeting, 0, len(in))
	for i, m := range in {
		out = append(out, swprompt.DayMeeting{
			N: i + 1, Kind: string(m.Ref.Kind), Title: m.Ref.Name, From: m.From, To: m.To,
		})
	}
	return out
}

func toRecapDoc(rc *recapalgo.Recap, markdown string, version int, revision int64, at time.Time, lang, finalReason string) *recapDoc {
	d := &recapDoc{
		Version: version, Revision: revision, GeneratedAt: at, Day: rc.Day,
		Covers: recapSpan{From: rc.Covers.From, To: rc.Covers.To}, Final: finalReason != "", FinalReason: finalReason,
		Summary: rc.Summary, Partial: rc.Partial, Language: lang, Markdown: markdown,
	}
	for _, g := range rc.Gaps {
		d.Gaps = append(d.Gaps, recapGap{From: g.From, To: g.To, Reason: string(g.Reason)})
	}
	for _, e := range rc.Timeline {
		en := recapEntry{From: e.From, To: e.To, Kind: string(e.Kind), Title: e.Title}
		if e.Meeting != nil {
			en.Meeting = &recapMeetingRef{Kind: string(e.Meeting.Kind), ID: string(e.Meeting.ID), Name: e.Meeting.Name}
		}
		for _, p := range e.Points {
			en.Points = append(en.Points, recapPoint{Text: p.Text, At: p.At, Who: p.Who})
		}
		d.Timeline = append(d.Timeline, en)
	}
	for _, a := range rc.Actions {
		d.Actions = append(d.Actions, recapAction{
			ID: string(a.ID), Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate, At: a.At, TodoID: string(a.TodoID),
		})
	}
	return d
}

func keepRecapTodos(rc *recapalgo.Recap, m *Meta) {
	todos := make([]recapalgo.Todo, 0, len(m.RecapTodos))
	for _, t := range m.RecapTodos {
		todos = append(todos, recapalgo.Todo{Task: t.Task, At: t.At, Todo: recapalgo.TodoID(t.Todo)})
	}
	recapalgo.KeepRecapTodos(rc.Actions, todos)
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func (s *Service) ownerNameOrDefault() string { return s.owner().Name }

// otherPushes is what the other recordings of day say of its notice.
func (s *Service) otherPushes(ctx context.Context, id kbdoc.DomainID, day string) (dayPush, error) {
	ids, err := s.listRecordingIDs(ctx)
	if err != nil {
		return dayPush{}, err
	}
	var days []dueItem
	for _, other := range ids {
		m, _, exists, err := s.loadMeta(ctx, other)
		if err != nil {
			return dayPush{}, err
		}
		if exists && m.Kind == KindDay {
			days = append(days, dueItem{other, m})
		}
	}
	return dayPushOf(days, id, day), nil
}

// pendingChannels returns configured channels not yet in the persistent receipt.
func (s *Service) pendingChannels(m *Meta) []string {
	var out []string
	for _, c := range s.pushChannels {
		if !containsString(m.RecapPushTook, c) {
			out = append(out, c)
		}
	}
	return out
}

// PushDayRecaps tells the notices that are due, the one waiting longest first, at most max of them (0: all) and
// starting no more once a minute went by. The channels that took one are kept with it, so a later try goes only to the
// others; one still not taken by all a day after it became due is given up.
func (s *Service) PushDayRecaps(ctx context.Context, max int) (int, error) {
	if s.notify.OnDayRecapWritten == nil || len(s.pushChannels) == 0 {
		return 0, nil
	}
	ids, err := s.listRecordingIDs(ctx)
	if err != nil {
		return 0, err
	}
	start := s.clock()
	var todo []dueItem
	for _, id := range ids {
		m, _, exists, err := s.loadMeta(ctx, id)
		if err != nil {
			return 0, err
		}
		if exists && m.Kind == KindDay && m.RecapPush && !m.RecapPushAt.After(start) {
			todo = append(todo, dueItem{id, m})
		}
	}
	sort.SliceStable(todo, func(i, j int) bool { return todo[i].m.RecapPushAt.Before(todo[j].m.RecapPushAt) })
	n := 0
	var first error
	for _, d := range todo {
		if max > 0 && n >= max || ctx.Err() != nil || s.clock().Sub(start) >= dayPushBudget {
			break
		}
		if err := s.pushDayRecap(ctx, d.id, d.m); err != nil {
			first = cmp.Or(first, err)
			continue
		}
		n++
	}
	return n, first
}

func (s *Service) pushDayRecap(ctx context.Context, id kbdoc.DomainID, m *Meta) error {
	raw, err := s.loadPart(ctx, id, kbdoc.DocRecap)
	if err != nil {
		return err
	}
	var rc recapDoc
	readable := len(raw) > 0 && json.Unmarshal(raw, &rc) == nil
	var took []string
	var pushErr error
	if readable {
		took, pushErr = s.notify.OnDayRecapWritten(ctx, DayRecapWrittenEvent{
			ID: id, Revision: m.Revision, Version: rc.Version, PendingChannels: s.pendingChannels(m),
		})
	}
	now := s.clock() // the wait is from the end of the call
	_, err = s.commitMeta(ctx, id, func(cur *Meta) {
		cur.RecapPushTook = recapalgo.TookPush(cur.RecapPushTook, took)
		if cur.RecapPushSince.IsZero() {
			cur.RecapPushSince = now.UTC()
		}
		switch {
		case !readable: // the recap is gone meanwhile: another part of the day may be told
			cur.RecapPush = false
		case pushErr == nil && len(s.pendingChannels(cur)) == 0:
			cur.RecapPush, cur.RecapPushed = false, true
		case now.Sub(cur.RecapPushSince) >= dayPushGiveUp:
			cur.RecapPush, cur.RecapPushed, cur.RecapPushFailed = false, true, true
		default:
			cur.RecapPushTries++
			cur.RecapPushAt = now.Add(time.Minute << min(cur.RecapPushTries-1, 4)).UTC()
			return
		}
		cur.RecapPushTries, cur.RecapPushAt, cur.RecapPushSince = 0, time.Time{}, time.Time{}
	})
	return err
}
