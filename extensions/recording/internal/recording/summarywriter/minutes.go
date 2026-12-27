package summarywriter

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	minutesalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
	swprompt "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter/prompts"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// MinutesResult reports one successful minutes generation.
type minutesResult struct {
	ID       kbdoc.DomainID
	Version  int
	Revision int64
	Quiet    bool
	Minutes  *minutesDoc
}

// MinutesResult is the exported alias of the unexported result record.
type MinutesResult = minutesResult

// minutes tuning, mirroring the legacy writers' call sizes.
const (
	minutesOneCall       = 16000
	minutesChunk         = 12000
	minutesMaxChunks     = 40
	minutesTokens        = 6000
	minutesMergeTokens   = 8000
	minutesMergeItems    = 100
	minutesMergeDebate   = 24
	minutesMaxSplitDepth = 3 // halvings of a part whose answer was too long
	minutesJobLimit      = 45 * time.Minute
)

// WriteMinutes generates minutes for up to max due meetings, newest first.
// It returns the number of minutes documents written. A model outage that is
// neither an unusable answer nor a timeout stops the round (the records stay
// pending) so the host does not burn the queue against a paused model.
func (s *Service) WriteMinutes(ctx context.Context, max int) (int, error) {
	if max <= 0 {
		max = 10
	}
	ids, err := s.listRecordingIDs(ctx)
	if err != nil {
		return 0, err
	}
	now := s.clock()
	var all, todo []dueItem
	for _, id := range ids {
		m, _, exists, err := s.loadMeta(ctx, id)
		if err != nil {
			return 0, err
		}
		if exists {
			all = append(all, dueItem{id, m})
		}
	}
	s.matchCalendar(ctx, all, now)
	for _, d := range all {
		if !minutesDue(d.m, now) || s.later.waiting(d.id, d.m, now) {
			continue
		}
		if st, err := s.docs.ReadRecordingState(ctx, string(d.id)); err != nil || docwriter.MinutesHeld(st, now) {
			continue // looked at again at the next round
		}
		todo = append(todo, d)
	}
	// Newest started first, mirroring the legacy selection.
	sortDueNewest(todo)
	n := 0
	for _, d := range todo {
		if n >= max || ctx.Err() != nil {
			break
		}
		if _, err := s.runMinutes(ctx, d.id, quietMinutes(d.m)); err != nil {
			switch {
			case isModelOutage(err):
				// Paused/unreachable model: leave the queue and stop the round.
				return n, nil
			case errors.Is(err, ErrModelFailed):
				// Not the recording's fault as far as anyone knows, and maybe not the others' either: they go on.
				continue
			case isClassifiedMinutesFailure(err):
				// The failure counter/state was already persisted; continue with
				// the other due recordings, as the legacy round does.
				continue
			default:
				return n, err
			}
		}
		n++
	}
	return n, nil
}

// AskMinutes arms a manual minutes request and generates it immediately, or,
// while the final transcript is awaited, leaves it to the round after that
// (a result without minutes).
func (s *Service) AskMinutes(ctx context.Context, id string) (*MinutesResult, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}
	if m.Kind == KindDay {
		return nil, errors.New("day recordings use WriteDayRecaps/AskDayRecap")
	}
	if !m.Complete || m.Chars == 0 {
		return nil, ErrRecordingIncomplete
	}
	if err := s.armMinutesAsk(ctx, did); err != nil {
		return nil, err
	}
	return s.runUnlessHeld(ctx, did, false)
}

// AskMinutesSilent re-runs minutes without pushing a notification. It mirrors
// the silent refresh used after photo/material changes; it never downgrades a
// non-silent manual request's push expectation.
func (s *Service) AskMinutesSilent(ctx context.Context, id string, silent bool) (*MinutesResult, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	if !silent {
		return s.AskMinutes(ctx, id)
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}
	if m.Kind == KindDay {
		return nil, errors.New("day recordings use WriteDayRecaps/AskDayRecap")
	}
	if !m.Complete || m.Chars == 0 {
		return nil, ErrRecordingIncomplete
	}
	if err := s.armMinutesQuiet(ctx, did); err != nil {
		return nil, err
	}
	return s.runUnlessHeld(ctx, did, true)
}

func (s *Service) runUnlessHeld(ctx context.Context, did kbdoc.DomainID, quiet bool) (*MinutesResult, error) {
	st, err := s.docs.ReadRecordingState(ctx, string(did))
	if err != nil {
		return nil, err
	}
	if docwriter.MinutesHeld(st, s.clock()) {
		return &minutesResult{ID: did, Quiet: quiet}, nil
	}
	return s.runMinutes(ctx, did, quiet)
}

// armMinutesAsk persists the manual-ask invalidation.
func (s *Service) armMinutesAsk(ctx context.Context, did kbdoc.DomainID) error {
	_, err := s.commitMeta(ctx, did, func(m *Meta) {
		m.MinutesAsked = true
		m.MatchedRev, m.MatchVersion = 0, docwriter.MatchVersion
		m.MinutesRev = 0
		clearMinutesFailures(m)
		m.MinutesAsks++
		planMinutes(m)
	})
	if err == nil {
		s.parts.drop(did) // the owner wants another answer, not the one kept
	}
	return err
}

func quietMinutes(m *Meta) bool {
	return m.MinutesQuiet > 0 && m.MinutesQuiet == m.MinutesAsks
}

// armMinutesQuiet arms a photo/material-triggered quiet regeneration.
func (s *Service) armMinutesQuiet(ctx context.Context, did kbdoc.DomainID) error {
	_, err := s.commitMeta(ctx, did, remakeQuiet)
	return err
}

// remakeQuiet has m's minutes made again without a notice, for a photo, a
// document or the final transcript. Those still to be made for the first time
// or on a request stay announced.
func remakeQuiet(m *Meta) {
	pendingFirst := m.MinutesState == "" && m.MinutesVersion == 0 && m.MinutesRev == 0
	newText := m.MinutesState == stateReady && m.MinutesRev < m.Revision // an upload leaves the state as it is
	pendingNonSilent := (m.MinutesState == statePending || pendingFirst || newText) && !quietMinutes(m)
	m.MinutesRev = 0
	clearMinutesFailures(m)
	m.MinutesAsks++
	if !pendingNonSilent {
		m.MinutesQuiet = m.MinutesAsks
	}
	planMinutes(m)
}

func clearMinutesFailures(m *Meta) {
	m.MinutesFails, m.MinutesFailRev, m.MinutesFailReason, m.MinutesTimeouts = 0, 0, "", 0
	m.MinutesRetryAt = time.Time{}
}

// minutesDue reports whether a meeting is waiting for minutes.
func minutesDue(m *Meta, now time.Time) bool {
	if m.Trimmed() || !docwriter.GetsMinutes(m) {
		return false
	}
	if !m.Complete || m.Chars == 0 {
		return false
	}
	if !m.MinutesRetryAt.IsZero() && m.MinutesRetryAt.After(now) {
		return false
	}
	if m.MinutesState == stateFailed {
		return false
	}
	if m.MinutesRev >= m.Revision && m.MinutesState == stateReady {
		return false
	}
	return true
}

// runMinutes executes one generation and persists it.
func (s *Service) runMinutes(ctx context.Context, did kbdoc.DomainID, quiet bool) (*minutesResult, error) {
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}
	if !m.Complete || m.Chars == 0 || m.Kind == KindDay {
		return nil, ErrRecordingIncomplete
	}

	segs, timing, err := s.docs.ReadRecord(ctx, string(did))
	if err != nil {
		return nil, err
	}
	segRaw, err := json.Marshal(segs)
	if err != nil {
		return nil, err
	}
	text := fmt.Sprintf("%x", sha256.Sum256(segRaw))
	if made := s.later.made(did, m, text); made != nil {
		return s.saveMinutes(ctx, did, made)
	}
	// After the checksum: a speaker named, merged or found since is no other text. Without them the minutes still come.
	_ = s.docs.LabelSpeakers(ctx, string(did), segs, timing)
	photos, arts, err := s.loadBooks(ctx, did)
	if err != nil {
		return nil, err
	}
	st, err := s.docs.ReadRecordingState(ctx, string(did))
	if err != nil {
		return nil, err
	}
	lines, materialsTruncated := buildMinutesLines(segs, timing, st.Spoken(), photos, arts)
	if len(lines) == 0 {
		return nil, ErrRecordingIncomplete
	}

	zone := s.zoneFor(m)
	lang := langCode(s.languageOf(m))
	owner := s.promptOwner(m, lang, photos, arts)
	owner.Speakers = slices.ContainsFunc(lines, func(l minutesalgo.Line) bool { return l.Speaker != "" })
	owner.PersonaSpoke = slices.ContainsFunc(lines, func(l minutesalgo.Line) bool { return l.Persona })
	chunks, partial := minutesalgo.ChunkLines(lines, minutesOneCall, minutesChunk, minutesMaxChunks)
	if len(chunks) == 0 {
		return nil, ErrRecordingIncomplete
	}

	start := m.StartedAt
	end := docwriter.RecordingEnd(m)
	meetingInput := swprompt.MeetingInput{
		Pinned: m.Tagging.Pinned, Title: s.recordingTitle(m), Meeting: meetingName(m),
		Location: calendarLocation(m), Weekday: weekdayZH[start.In(zone).Weekday()],
		Language: m.Language, Start: start.In(zone), End: end.In(zone),
		Minutes: int(m.Duration / 60),
	}
	people, joined := minutesPeople(st)
	if joined {
		meetingInput.Participants = people
	} else {
		meetingInput.Attendees = people
	}

	calls := minutesCalls{s: s, did: did, m: m, owner: owner, meeting: meetingInput, start: start, zone: zone}
	jobCtx, cancel := context.WithTimeout(ctx, s.minutesJob)
	defer cancel()
	answer, read, err := calls.write(jobCtx, chunks)
	if err != nil {
		if ctx.Err() == nil && jobCtx.Err() != nil {
			err = fmt.Errorf("%w: the calls of one recording took %v: %v", ErrModelTimeout, s.minutesJob, err)
		}
		return s.recordMinutesFailure(ctx, did, m, err)
	}

	built, _, err := minutesalgo.BuildMinutes(minutesalgo.BuildInput{
		Answer: answer, Read: read, Zone: zone, Language: lang,
		RecordingTitle: m.Title, CalendarTitle: calendarTitle(m),
		UntitledTitle: m.Name, ModelTitle: livealgoTitleLine(answer.Title),
		When:  minutesalgo.MinutesWhen(start, end, zone),
		Start: start.In(zone), End: end.In(zone), Day: start.In(zone).Format(time.DateOnly),
		CalendarLocation: calendarLocation(m), People: people, Joined: joined,
		CalendarAttendees: calendarAttendees(m),
		Numbered:          owner.Speakers, StoreSpan: true, // setSpeakers drops it where no timeline can come
	})
	if err != nil {
		return s.recordMinutesFailure(ctx, did, m, err)
	}
	built.Partial = partial
	built.MaterialsTruncated = materialsTruncated
	built.References = minutesalgo.BuildReferences(referenceSources(arts), citedSet(built))

	// Carry forward the previous version and confirmed todos.
	var oldDoc *minutesDoc
	if raw, err := s.loadPart(ctx, did, kbdoc.DocMinutes); err != nil {
		return nil, err
	} else if len(raw) > 0 {
		var old minutesDoc
		if json.Unmarshal(raw, &old) == nil {
			oldDoc = &old
		}
	}
	version := m.MinutesVersion + 1
	if oldDoc != nil && oldDoc.Version+1 > version {
		version = oldDoc.Version + 1
	}
	var todoIDs []string
	if oldDoc != nil {
		todoIDs = keepTodosOnBuilt(built, oldDoc)
	}
	generatedAt := s.clock().UTC()
	doc := toMinutesDoc(built, int64(version), m.Revision, generatedAt, lang)
	for i, tid := range todoIDs {
		if i < len(doc.Actions) {
			doc.Actions[i].TodoID = tid
		}
	}

	return s.saveMinutes(ctx, did, &madeMinutes{doc: doc, from: m, text: text, title: built.ModelTitle, quiet: quiet && quietMinutes(m)})
}

// saveMinutes stores minutes the model wrote. Minutes the store does not take are kept (laterTries): the next rounds
// save them again and ask no model.
func (s *Service) saveMinutes(ctx context.Context, did kbdoc.DomainID, made *madeMinutes) (*minutesResult, error) {
	doc, m := made.doc, made.from
	effectiveQuiet, settled := made.quiet, false
	_, err := s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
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
		alreadySettled := cur.MinutesState == stateReady && cur.MinutesRev >= cur.Revision
		effectiveQuiet = made.quiet && cur.Revision == m.Revision && (quietMinutes(cur) || (cur.MinutesAsks > m.MinutesAsks && alreadySettled))
		// A CAS retry may follow a concurrent minutes write: never reuse a
		// version that already exists.
		nextVersion := max(doc.Version, cur.MinutesVersion+1)
		doc.Version = nextVersion
		sp, unchanged, err := s.docs.SpeakersForMinutes(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		setSpeakers(doc, sp)
		// minutes_rev says what they were made from. The Android app reads the document's own number as 32 bits, and a
		// phone's clock number would keep it from opening the recording.
		stored := *doc
		stored.Revision = 0
		docRaw, err := encodeDoc(&stored)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		cur.MinutesVersion = nextVersion
		// Made from the text the model read: an upload that came meanwhile, or a request (the owner's, a photo's), has them
		// made again.
		if cur.MinutesAsks == m.MinutesAsks {
			cur.MinutesRev = m.Revision
		}
		clearMinutesFailures(cur)
		cur.MinutesState = statePending
		if settled = cur.MinutesRev >= cur.Revision; settled {
			cur.MinutesState = stateReady
		}
		if cur.MinutesAsks == m.MinutesAsks || !quietMinutes(cur) {
			cur.MinutesQuiet = 0
		}
		if made.title != "" && cur.AITitleFrom != "summary" && cur.AITitleFrom != "minutes" {
			cur.AITitle, cur.AITitleFrom = made.title, "minutes"
		}
		cur.Updated = doc.GeneratedAt
		cur.Name = s.nameOf(cur)
		rawMeta, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs: append(unchanged,
				kbdoc.DocPart{Kind: kbdoc.DocMinutes, Content: docRaw},
				kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: rawMeta}),
		}, nil
	})
	if err != nil {
		s.tryLater(did, m, made.text, made, err)
		return nil, err
	}
	s.later.drop(did)
	s.parts.drop(did)

	result := &minutesResult{ID: did, Version: doc.Version, Revision: doc.Revision, Quiet: effectiveQuiet, Minutes: doc}
	if settled && !effectiveQuiet && s.notify.OnMinutesWritten != nil { // else the ones made again are told
		s.notify.OnMinutesWritten(ctx, MinutesWrittenEvent{ID: did, Revision: doc.Revision, Version: doc.Version})
	}
	return result, nil
}

func (s *Service) completeJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	if s.model == nil {
		return nil, ErrModelUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, wrapModelError(err) // out of time between two calls: the next one is not paid for
	}
	raw, err := s.model.CompleteJSON(ctx, purpose, system, user, maxTokens)
	if err != nil {
		return nil, wrapModelError(err)
	}
	s.later.answered()
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, ErrModelNoObject
	}
	return raw, nil
}

// recordMinutesFailure applies the legacy failure counters and state plan.
func (s *Service) recordMinutesFailure(ctx context.Context, did kbdoc.DomainID, m *Meta, err error) (*minutesResult, error) {
	if errors.Is(err, minutesalgo.ErrMinutesUnusable) {
		s.parts.drop(did) // the parts can be read, and still nothing comes of them: ask for others
	}
	if errors.Is(err, ErrModelFailed) {
		s.tryLater(did, m, "", nil, err)
		return nil, err
	}
	if isModelOutage(err) || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return nil, err
	}
	now := s.clock()
	reason, timeout := classifyMinutesError(err)
	becameFailed := false
	_, commitErr := s.commitMeta(ctx, did, func(cur *Meta) {
		becameFailed = false
		if cur.Revision != m.Revision || cur.MinutesAsks != m.MinutesAsks {
			return // the failure of an older text or request says nothing about the new one, which has all its tries
		}
		if cur.MinutesFailRev != cur.Revision { // each text has its own tries
			cur.MinutesFails, cur.MinutesTimeouts = 0, 0
		}
		prevState := cur.MinutesState
		cur.MinutesFailRev = cur.Revision
		cur.MinutesFailReason = reason
		if timeout {
			cur.MinutesTimeouts++
			cur.MinutesRetryAt = now.Add(minutesRetryBackoff(cur.MinutesTimeouts))
		} else {
			cur.MinutesFails++
		}
		planMinutes(cur)
		becameFailed = prevState != stateFailed && cur.MinutesState == stateFailed
	})
	if commitErr != nil {
		s.tryLater(did, m, "", nil, commitErr) // it could not be counted, so it waits: the call was paid for
		return nil, commitErr
	}
	if becameFailed && s.notify.OnMinutesFailed != nil {
		if m, _, _, lerr := s.loadMeta(ctx, did); lerr == nil {
			s.notify.OnMinutesFailed(ctx, MinutesFailedEvent{ID: did, Revision: m.Revision, Asks: m.MinutesAsks, Reason: reason})
		}
	}
	return nil, err
}

// commitMeta reads the current meta and commits a mutated copy.
func (s *Service) commitMeta(ctx context.Context, did kbdoc.DomainID, mutate func(*Meta)) (kbdoc.CommitReceipt, error) {
	return s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		mutate(cur)
		raw, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}},
		}, nil
	})
}

// planMinutes mirrors recordingwire.PlanMinutes.
func planMinutes(m *Meta) {
	switch {
	case !docwriter.GetsMinutes(m):
		m.MinutesState = ""
	case m.Trimmed():
		m.MinutesState = stateReady
	case m.Complete && m.Chars == 0:
		m.MinutesState = ""
	case m.MinutesRev > 0 && m.MinutesRev >= m.Revision:
		m.MinutesState = stateReady
	case m.MinutesFailRev == m.Revision && (m.MinutesFails >= sUnusableTries || m.MinutesTimeouts >= sTimeoutTries):
		m.MinutesState = stateFailed
	default:
		m.MinutesState = statePending
	}
}

const (
	sUnusableTries = 3
	sTimeoutTries  = 4
)

func minutesRetryBackoff(timeouts int) time.Duration {
	shift := min(timeouts-1, 8)
	return 2 * time.Minute << shift
}

// classifyMinutesError maps a model error to the failure reason and whether it
// is a timeout-style retry.
func classifyMinutesError(err error) (reason string, timeout bool) {
	switch {
	case errors.Is(err, ErrModelTimeout):
		return failTimeout, true
	case errors.Is(err, ErrModelTruncated):
		return failTruncated, false
	case errors.Is(err, ErrModelRefused):
		return failRefused, false
	case errors.Is(err, minutesalgo.ErrMinutesUnusable), errors.Is(err, ErrModelNoObject):
		return failUnusable, false
	default:
		return failUnusable, false
	}
}

// isModelOutage reports errors that should stop the whole round.
func isModelOutage(err error) bool {
	return errors.Is(err, ErrModelUnavailable) || errors.Is(err, ErrModelPaused)
}

// isClassifiedMinutesFailure reports a per-record failure already persisted by
// recordMinutesFailure (unusable/truncated/refused/timeout).
func isClassifiedMinutesFailure(err error) bool {
	return errors.Is(err, ErrModelTimeout) || errors.Is(err, ErrModelTruncated) ||
		errors.Is(err, ErrModelRefused) || errors.Is(err, ErrModelNoObject) ||
		errors.Is(err, minutesalgo.ErrMinutesUnusable)
}

// Model sentinels the host adapter/fakes wrap.
var (
	ErrModelUnavailable = errors.New("model unavailable")
	ErrModelPaused      = errors.New("model paused")
	ErrModelTimeout     = errors.New("model call timed out")
	ErrModelTruncated   = errors.New("model answer truncated")
	ErrModelRefused     = errors.New("model refused")
	ErrModelNoObject    = errors.New("model returned no object")
	// ErrModelFailed: the call failed on the way (the provider's error, no connection, the host's settings or database
	// out of reach). Nobody knows whether the recording has a part in it, so it never counts against the recording.
	ErrModelFailed = errors.New("model call failed")
)

// wrapModelError maps a raw adapter error onto the classified sentinels when
// the adapter did not wrap them itself.
func wrapModelError(err error) error {
	if err == nil {
		return nil
	}
	for _, class := range []error{ErrModelTimeout, ErrModelTruncated, ErrModelRefused, ErrModelNoObject, ErrModelPaused,
		ErrModelUnavailable, ErrModelFailed, context.Canceled} {
		if errors.Is(err, class) {
			return err
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrModelTimeout, err)
	}
	return fmt.Errorf("%w: %w", ErrModelFailed, err)
}
