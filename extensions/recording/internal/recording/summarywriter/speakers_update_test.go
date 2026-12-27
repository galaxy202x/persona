package summarywriter_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// speakerStore is a fakeStore that runs before once, between what the next save read and the save, and counts the saves
// of minutes. Once the transcript expired it fails whoever reads a file that went with it.
type speakerStore struct {
	*fakeStore
	t            *testing.T
	before       func()
	savedMinutes int // saves with minutes.json
	savedOthers  int
	expired      bool
}

func (s *speakerStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	return s.CommitWithAux(ctx, c, nil)
}

func (s *speakerStore) CommitWithAux(ctx context.Context, c kbdoc.Commit, aux []kbport.AuxChange) (kbdoc.CommitReceipt, error) {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
	receipt, err := s.fakeStore.CommitWithAux(ctx, c, aux)
	if err == nil {
		if slices.ContainsFunc(c.Docs, func(p kbdoc.DocPart) bool { return p.Kind == kbdoc.DocMinutes }) {
			s.savedMinutes++
		} else {
			s.savedOthers++
		}
	}
	return receipt, err
}

func (s *speakerStore) ReadPart(ctx context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	if s.expired && (kind == kbdoc.DocSegments || kind == kbdoc.DocTranscript) {
		s.t.Errorf("read %s of an expired transcript", kind)
	}
	return s.fakeStore.ReadPart(ctx, id, kind)
}

func (s *speakerStore) AuxRead(ctx context.Context, id, file string) (bool, []byte, string, error) {
	if s.expired {
		s.t.Errorf("read %s of an expired transcript", file)
	}
	return s.fakeStore.AuxRead(ctx, id, file)
}

// speakerMeeting is a meeting of five lines of 30 seconds, transcribed by the hub, with both writers as the program
// connects them.
type speakerMeeting struct {
	*testing.T
	st        *speakerStore
	model     *fakeModel
	told      *fakeNotifier
	docs      *docwriter.Service
	summaries *sw.Service
}

func newSpeakerMeeting(t *testing.T, answer string) *speakerMeeting {
	st := &speakerStore{fakeStore: newFakeStore(), t: t}
	seedMeeting(t, st.fakeStore, testRecID, func(m map[string]any) { m["duration"], m["language"] = 150, "en" })
	var segs []map[string]any
	for i := range 5 {
		segs = append(segs, map[string]any{"start": 30 * i, "end": 30*i + 30, "text": fmt.Sprintf("Ada and Bo on item %d", i+1), "source": "hub"})
	}
	hub, _ := json.Marshal(map[string]any{"rev": 1, "pass": "final", "timing": "exact", "segments": segs})
	st.aux = map[string][]byte{testRecID + "/hub_segments.json": hub}
	st.domains[testRecID].parts[kbdoc.DocMeeting] = []byte(`{"transcription": {"mode": "hub", "state": "final"}}`)
	m := &speakerMeeting{T: t, st: st, model: newFakeModel(), told: &fakeNotifier{}}
	m.model.setResponse(sw.PurposeMeetingMinutes, answer)
	clock := func() time.Time { return fixedNow }
	m.docs, m.summaries = sw.NewWithDocs(st, m.model, []docwriter.Option{docwriter.WithClock(clock)}, sw.WithClock(clock),
		sw.WithNotifier(sw.Notifier{OnMinutesWritten: m.told.onMinutesWritten, OnMinutesFailed: m.told.onMinutesFailed}))
	return m
}

// hears stores a timeline: who speaks in each of the five lines.
func (m *speakerMeeting) hears(run string, voices ...string) {
	m.Helper()
	req := docwriter.SpeakerTurnsImportRequest{Run: run, Engine: "e", Source: "hub", Covered: [][2]float64{{0, 150}}}
	for i, voice := range voices {
		req.Turns = append(req.Turns, docwriter.RawSpeakerTurn{Start: float64(30 * i), End: float64(30*i + 30), Cluster: voice})
	}
	if changed, err := m.docs.ImportSpeakerTurns(m.Context(), testRecID, req); err != nil || !changed {
		m.Fatalf("timeline %s: %t, %v", run, changed, err)
	}
}

func (m *speakerMeeting) edits(ops ...docwriter.SpeakerEditOp) (undo []docwriter.SpeakerEditOp) {
	m.Helper()
	state, err := m.docs.ReadRecordingState(m.Context(), testRecID)
	if err != nil {
		m.Fatal(err)
	}
	out, err := m.docs.EditSpeakers(m.Context(), testRecID, docwriter.SpeakerEditRequest{Rev: state.Revs["speakers"], Ops: ops}, "")
	if err != nil {
		m.Fatal(err)
	}
	return out.Undo
}

func (m *speakerMeeting) writes() {
	m.Helper()
	if n, err := m.summaries.WriteMinutes(m.Context(), 1); n != 1 || err != nil {
		m.Fatalf("wrote %d minutes: %v", n, err)
	}
}

func (m *speakerMeeting) minutes() *sw.MinutesDoc {
	m.Helper()
	doc, err := m.summaries.ReadMinutes(m.Context(), testRecID)
	if err != nil {
		m.Fatal(err)
	}
	return doc
}

// holds checks who the two positions of the disagreement are said to be held by, in the text and in the fields.
func (m *speakerMeeting) holds(when string, text [2]string, speakers ...storedPosition) {
	m.Helper()
	positions, _ := writtenPositions(m.T, m.st.fakeStore)
	if !slices.Equal(positions, speakers) {
		m.Errorf("%s: positions of %+v, want %+v", when, positions, speakers)
	}
	doc := m.minutes()
	for i, stance := range []string{"保留", "去掉"} {
		_, after, _ := strings.Cut(doc.Markdown, "] "+stance)
		if got, _, _ := strings.Cut(after, "\n"); got != text[i] {
			m.Errorf("%s: the text says %q of position %d, want %q\n%s", when, got, i+1, text[i], doc.Markdown)
		}
	}
}

func (m *speakerMeeting) expires() {
	m.Helper()
	m.st.mu.Lock()
	defer m.st.mu.Unlock()
	d := m.st.domains[testRecID]
	var meta map[string]any
	_ = json.Unmarshal(d.parts[kbdoc.DocMeta], &meta)
	meta["trimmed_at"] = fixedNow.Format(time.RFC3339)
	d.parts[kbdoc.DocMeta], _ = json.Marshal(meta)
	delete(d.parts, kbdoc.DocSegments)
	clear(m.st.aux)
	m.st.expired = true
}

func name(id, to string) docwriter.SpeakerEditOp {
	return docwriter.SpeakerEditOp{Op: "name", ID: matwire.SpeakerID(id), Name: to}
}

func merge(from, into string) docwriter.SpeakerEditOp {
	return docwriter.SpeakerEditOp{Op: "merge", From: matwire.SpeakerID(from), Into: matwire.SpeakerID(into)}
}

// The minutes follow every change of the speakers, also after the transcript expired, from what is stored with each
// position: no model is asked, nobody is told, and the version stays, so that a to-do of the minutes on the screen can
// still be confirmed.
func TestMinutesFollowTheSpeakers(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("transcript expired %t", expired), func(t *testing.T) {
			m := newSpeakerMeeting(t, disputeAnswer("S1", "S2"))
			m.hears("first", "a", "a", "a", "b", "b")
			m.writes()
			m.holds("as written", [2]string{" (Speaker 1)", " (Speaker 2)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
			written, told := m.minutes(), len(m.told.minutesWritten)
			if expired {
				m.expires()
			}
			m.edits(name("s1", "Ada"))
			m.holds("a name", [2]string{" (Ada)", " (Speaker 2)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
			undo := m.edits(merge("s2", "s1"))
			m.holds("a merge: one speaker cannot hold both", [2]string{}, storedPosition{"s1", true}, storedPosition{"s1", true})
			m.edits(undo...)
			m.holds("undone", [2]string{" (Ada)", " (Speaker 2)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
			m.edits(name("s2", "Bo"), name("s1", ""))
			m.holds("other names", [2]string{" (Speaker 1)", " (Bo)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
			if doc, err := m.summaries.SetMinutesTodos(m.Context(), testRecID, written.Version, map[string]string{"a1": "todo"}, nil); err != nil || doc.Actions[0].TodoID != "todo" {
				t.Errorf("confirming a to-do of the minutes shown before: %v", err)
			}
			m.st.expired = false // deleting the speakers looks for the timeline's file to delete
			m.edits(docwriter.SpeakerEditOp{Op: "clear"})
			m.holds("deleted", [2]string{}, storedPosition{}, storedPosition{})
			if raw := m.st.partBytes(testRecID, kbdoc.DocMinutes); bytes.Contains(raw, []byte(`"span"`)) || bytes.Contains(raw, []byte(`"over"`)) || bytes.Contains(raw, []byte(`"said_by"`)) {
				t.Errorf("deleted speakers stay in the minutes:\n%s", raw)
			}
			now := m.minutes()
			if now.Version != written.Version || !now.GeneratedAt.Equal(written.GeneratedAt) || now.Actions[0].TodoID != "todo" {
				t.Errorf("version %d of %v with to-do %q, want %d of %v with it", now.Version, now.GeneratedAt, now.Actions[0].TodoID, written.Version, written.GeneratedAt)
			}
			if n, err := m.summaries.WriteMinutes(m.Context(), 1); n != 0 || err != nil || len(m.model.Calls()) != 1 || len(m.told.minutesWritten) != told {
				t.Errorf("%d minutes made again (%v), %d model calls, told %d times", n, err, len(m.model.Calls()), len(m.told.minutesWritten))
			}
		})
	}
}

// Who the model read counts as whoever they were merged into since: a merge of two voices of one person makes nobody
// unsure.
func TestAMergedHolderIsStillTheHolder(t *testing.T) {
	m := newSpeakerMeeting(t, disputeAnswer("S1", "S2"))
	m.hears("first", "a", "a", "a", "b", "c")
	m.writes()
	m.edits(name("s3", "Cy"), merge("s2", "s3"))
	m.holds("merged", [2]string{" (Speaker 1)", " (Cy)"}, storedPosition{"s1", false}, storedPosition{"s3", false})
}

// A timeline that comes after the minutes, or while the model writes them, says who holds the positions. The model read
// no numbers, so nothing it said speaks against them.
func TestMinutesTakeALateTimeline(t *testing.T) {
	want := []storedPosition{{"s1", false}, {"s2", false}}
	t.Run("after the minutes", func(t *testing.T) {
		m := newSpeakerMeeting(t, disputeAnswer("", ""))
		m.writes()
		m.holds("without one", [2]string{}, storedPosition{}, storedPosition{})
		written := m.minutes()
		m.hears("late", "a", "a", "a", "b", "b")
		m.holds("late", [2]string{" (Speaker 1)", " (Speaker 2)"}, want...)
		m.edits(name("s2", "Bo"))
		m.hears("another", "x", "x", "x", "x", "y") // x is s1, and now says both
		m.holds("another", [2]string{}, storedPosition{"s1", true}, storedPosition{"s1", true})
		if now := m.minutes(); now.Version != written.Version || len(m.model.Calls()) != 1 || len(m.told.minutesWritten) != 1 {
			t.Errorf("version %d, %d model calls, told %d times", now.Version, len(m.model.Calls()), len(m.told.minutesWritten))
		}
	})
	for when, during := range map[string]func(*speakerMeeting, func()){
		"while the model writes": func(m *speakerMeeting, change func()) {

			m.summaries = sw.New(m.st, answering{m.model, change, disputeAnswer("", "")}, sw.WithClock(func() time.Time { return fixedNow }))
		},
		"between reading the speakers and the save": func(m *speakerMeeting, change func()) { m.st.before = change },
	} {
		t.Run(when, func(t *testing.T) {
			m := newSpeakerMeeting(t, disputeAnswer("", ""))
			during(m, func() {
				m.hears("meanwhile", "a", "a", "a", "b", "b")
				m.edits(name("s1", "Ada"))
			})
			m.writes()
			m.holds(when, [2]string{" (Ada)", " (Speaker 2)"}, want...)
		})
	}
}

// answering is a model whose answer comes after something else happened.
type answering struct {
	*fakeModel
	first  func()
	answer string
}

func (a answering) CompleteJSON(context.Context, string, string, string, int) ([]byte, error) {
	a.first()
	return []byte(a.answer), nil
}

// Two saves of the minutes at once: whichever comes second is made again of what the first stored.
func TestNamesAndTodosDoNotUndoEachOther(t *testing.T) {
	for _, first := range []string{"name", "to-do"} {
		t.Run("the "+first+" comes first", func(t *testing.T) {
			m := newSpeakerMeeting(t, disputeAnswer("S1", "S2"))
			m.hears("first", "a", "a", "a", "b", "b")
			m.writes()
			rename := func() { m.edits(name("s1", "Ada")) }
			confirm := func() {
				if _, err := m.summaries.SetMinutesTodos(m.Context(), testRecID, 1, map[string]string{"a1": "todo"}, nil); err != nil {
					t.Error(err)
				}
			}
			if first == "name" {
				m.st.before = rename
				confirm()
			} else {
				m.st.before = confirm
				rename()
			}
			m.holds("both", [2]string{" (Ada)", " (Speaker 2)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
			if got := m.minutes().Actions[0].TodoID; got != "todo" {
				t.Errorf("the to-do is %q", got)
			}
		})
	}
}

// A change that no position shows saves the speakers alone.
func TestMinutesAreNotSavedForNothing(t *testing.T) {
	m := newSpeakerMeeting(t, disputeAnswer("S1", "S2"))
	m.hears("first", "a", "a", "a", "b", "c") // c says only the last line, which no position cites
	m.writes()
	before, saved, others := m.st.partBytes(testRecID, kbdoc.DocMinutes), m.st.savedMinutes, m.st.savedOthers
	m.edits(name("s3", "Cy"))
	if m.st.savedMinutes != saved || m.st.savedOthers != others+1 || !bytes.Equal(before, m.st.partBytes(testRecID, kbdoc.DocMinutes)) {
		t.Errorf("%d saves of the minutes and %d others", m.st.savedMinutes-saved, m.st.savedOthers-others)
	}
}

// Minutes stored before their positions had a place in the recording stay byte for byte, whatever changes, until they
// are made again. A start of the program changes none either.
func TestMinutesWithoutPlacesStayAsTheyAre(t *testing.T) {
	m := newSpeakerMeeting(t, disputeAnswer("S1", "S2"))
	m.hears("first", "a", "a", "a", "b", "b")
	m.writes()
	var doc map[string]any
	_ = json.Unmarshal(m.st.partBytes(testRecID, kbdoc.DocMinutes), &doc)
	for _, p := range doc["debates"].([]any)[0].(map[string]any)["positions"].([]any) {
		for _, key := range []string{"span", "est", "over", "said_by"} {
			delete(p.(map[string]any), key)
		}
	}
	old, _ := json.Marshal(doc)
	m.st.domains[testRecID].parts[kbdoc.DocMinutes] = old
	saved := m.st.savedMinutes
	if n, err := m.summaries.WriteMinutes(m.Context(), 1); n != 0 || err != nil {
		t.Fatalf("a round made %d minutes: %v", n, err)
	}
	m.edits(name("s1", "Ada"))
	m.edits(merge("s2", "s1"))
	m.hears("second", "a", "b", "b", "b", "a")
	if m.st.savedMinutes != saved || !bytes.Equal(old, m.st.partBytes(testRecID, kbdoc.DocMinutes)) {
		t.Errorf("%d saves; the old minutes became\n%s", m.st.savedMinutes-saved, m.st.partBytes(testRecID, kbdoc.DocMinutes))
	}
	m.model.setResponse(sw.PurposeMeetingMinutes, disputeAnswer("S1", "S2"))
	if err := m.summaries.ArmMinutes(m.Context(), testRecID); err != nil {
		t.Fatal(err)
	}
	m.writes()
	if raw := m.st.partBytes(testRecID, kbdoc.DocMinutes); !bytes.Contains(raw, []byte(`"span"`)) {
		t.Errorf("made again, they say no place:\n%s", raw)
	}
}

// A refused save changes neither the speakers nor the minutes.
func TestSpeakersAndMinutesAreSavedTogether(t *testing.T) {
	m := newSpeakerMeeting(t, disputeAnswer("S1", "S2"))
	m.hears("first", "a", "a", "a", "b", "b")
	m.writes()
	full := errors.New("no space left on device")
	m.st.refuse = func(kbdoc.Commit) error { return full }
	_, err := m.docs.EditSpeakers(m.Context(), testRecID, docwriter.SpeakerEditRequest{Rev: 1, Ops: []docwriter.SpeakerEditOp{name("s1", "Ada")}}, "")
	m.st.refuse = nil
	if !errors.Is(err, full) {
		t.Fatalf("the edit answered %v", err)
	}
	if d, err := m.docs.SpeakerDetail(m.Context(), testRecID); err != nil || d.People[0].Name != "" {
		t.Errorf("people = %+v, %v", d.People, err)
	}
	m.holds("refused", [2]string{" (Speaker 1)", " (Speaker 2)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
}
