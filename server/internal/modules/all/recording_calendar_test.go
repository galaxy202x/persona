//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	"github.com/nwverse/persona/server/extensions/recording/minutesalgo"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// calendarNote is one voice note in a real knowledge base with calendar entries, and the extension's writers.
type calendarNote struct {
	t         testing.TB
	e         *kb.Engine
	now       time.Time
	model     *awayModel
	docs      *docwriter.Service
	summaries *summarywriter.Service
}

// awayModel counts its answers, and gives none while it is away.
type awayModel struct {
	countingModel
	outage bool
}

func (m *awayModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	if m.outage {
		return nil, summarywriter.ErrModelPaused
	}
	return m.countingModel.CompleteJSON(ctx, purpose, system, user, maxTokens)
}

var noteStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func newCalendarNote(t testing.TB) *calendarNote {
	n := &calendarNote{t: t, e: openCutoverEngine(t, t.TempDir()), now: noteStart.Add(10 * time.Minute), model: &awayModel{}}
	n.docs, n.summaries = recordingProgram(t, n.e, n.model, func() time.Time { return n.now })()
	return n
}

// sends uploads the note as complete, started at noteStart.
func (n *calendarNote) sends(revision int64, kind materialalgo.UploadKind, length time.Duration) {
	n.t.Helper()
	if _, err := n.docs.PutRecording(n.t.Context(), docwriter.PutRecordingRequest{
		ID: cutoverReplayID, Duration: length.Seconds(), Complete: true,
		Upload: materialalgo.Upload{Revision: revision, StartedAt: noteStart, Device: "phone", Kind: kind, Language: "en-US",
			Segments: []materialalgo.Segment{{Start: 0, End: 9, Text: "The cap stays"}, {Start: 10, End: 19, Text: "Keep it"}}},
	}); err != nil {
		n.t.Fatal(err)
	}
}

func (n *calendarNote) item(kind, id, title string, at, end time.Time) {
	n.t.Helper()
	if err := n.e.Store.PutItem(&kb.Item{Kind: kind, ID: id, Title: title, At: at, EndAt: end}); err != nil {
		n.t.Fatal(err)
	}
}

// round is one round of the minutes; it returns the recording after it and how often the model was asked.
func (n *calendarNote) round() (*recordingwire.Recording, int) {
	n.t.Helper()
	before := n.model.calls
	if _, err := n.summaries.WriteMinutes(n.t.Context(), 2); err != nil {
		n.t.Fatal(err)
	}
	r, ok := n.e.Store.Recording(cutoverReplayID)
	if !ok {
		n.t.Fatal("no recording")
	}
	return r, n.model.calls - before
}

func refID(ref *recordingwire.MeetingRef) string {
	if ref == nil {
		return ""
	}
	return string(ref.Kind) + "/" + string(ref.ID)
}

// A voice note that overlaps one calendar event is that meeting: it takes its name and, from five minutes on, gets
// minutes, once.
func TestANoteDuringACalendarEventGetsItsNameAndMinutes(t *testing.T) {
	for _, tc := range []struct {
		length time.Duration
		calls  int
	}{{299 * time.Second, 0}, {300 * time.Second, 1}} {
		n := newCalendarNote(t)
		n.item(kb.KindEvent, "e1", "Weekly sync", noteStart.Add(-5*time.Minute), noteStart.Add(25*time.Minute))
		n.item(kb.KindMeeting, "m1", "Weekly sync call", noteStart.Add(time.Minute), time.Time{})
		n.sends(1, materialalgo.KindNote, tc.length)
		n.model.outage = true
		if r, _ := n.round(); (r.MinutesState == recordingwire.MinutesPending) != (tc.calls == 1) {
			t.Fatalf("%v: minutes %q while the model is away", tc.length, r.MinutesState)
		}
		n.model.outage = false
		r, calls := n.round()
		if refID(r.Meeting) != "events/e1" || refID(r.ImportedMeeting) != "meetings/m1" || r.Name != "Weekly sync" || r.MatchedRev != r.Revision {
			t.Fatalf("%v: matched %q and %q, name %q, matched_rev %d", tc.length, refID(r.Meeting), refID(r.ImportedMeeting), r.Name, r.MatchedRev)
		}
		if strings.Join(r.Items, " ") != "events/e1 meetings/m1" {
			t.Fatalf("items = %v", r.Items)
		}
		if calls != tc.calls || (r.MinutesState == recordingwire.MinutesReady) != (tc.calls == 1) {
			t.Fatalf("%v: %d model calls, minutes %q", tc.length, calls, r.MinutesState)
		}
		n.item(kb.KindEvent, "e2", "Added later", noteStart, noteStart.Add(time.Hour))
		if again, calls := n.round(); calls != 0 || refID(again.Meeting) != "events/e1" || again.DocCommits != r.DocCommits {
			t.Fatalf("a second round: %d calls, matched %q, %d saves after %d", calls, refID(again.Meeting), again.DocCommits, r.DocCommits)
		}
		n.sends(2, materialalgo.KindNote, tc.length)
		if again, _ := n.round(); refID(again.Meeting) != "events/e2" || strings.Contains(strings.Join(again.Items, " "), "events/e1") {
			t.Fatalf("new text is matched anew: %q, items %v", refID(again.Meeting), again.Items)
		}
	}
}

// The extension picks what the rules of recordingwire and minutesalgo pick, over any calendar and any time of the round.
func TestRecordingExtensionKeepsTheHostsCalendarRules(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := newCalendarNote(t)
		minute := func(name string, from, to int) time.Duration {
			return time.Duration(rapid.IntRange(from, to).Draw(rt, name)) * time.Minute
		}
		kinds := map[string][]minutesalgo.CalendarItem{}
		ids := map[string][]string{}
		for _, kind := range []string{kb.KindEvent, kb.KindMeeting} {
			for i := range rapid.IntRange(0, 4).Draw(rt, kind) {
				at := noteStart.Add(minute("starts", -40, 40))
				var end time.Time
				if rapid.Bool().Draw(rt, "has an end") {
					end = at.Add(minute("lasts", 1, 60))
				}
				n.item(kind, fmt.Sprintf("%s%d", kind, i), fmt.Sprintf("Meeting %s %d", kind, i), at, end)
			}
			for _, it := range n.e.RecordingCore().CalendarItems(recordingwire.CalendarKind(kind)) {
				kinds[kind] = append(kinds[kind], minutesalgo.CalendarItem{At: it.At, EndAt: it.EndAt, Title: it.Title})
				ids[kind] = append(ids[kind], kind+"/"+string(it.ID))
			}
		}
		kind := rapid.SampledFrom([]materialalgo.UploadKind{materialalgo.KindNote, materialalgo.KindMeeting}).Draw(rt, "kind")
		n.sends(1, kind, minute("length", 1, 30))
		uploaded, _ := n.e.Store.Recording(cutoverReplayID)
		n.now = recordingwire.RecordingEnd(uploaded).Add(rapid.SampledFrom([]time.Duration{0, time.Hour - time.Second, time.Hour, 30 * time.Hour}).Draw(rt, "round after"))

		from, to, _ := recordingwire.MatchWindow(uploaded)
		window := minutesalgo.CalendarWindow{Start: uploaded.StartedAt, From: from, To: to}
		pick := func(from ...string) string {
			var lists [][]minutesalgo.CalendarItem
			for _, k := range from {
				lists = append(lists, kinds[k])
			}
			if k, i := minutesalgo.MatchCalendar(window, lists...); k >= 0 {
				return ids[from[k]][i]
			}
			return ""
		}
		meeting, imported := pick(kb.KindEvent, kb.KindMeeting), pick(kb.KindMeeting)
		settled := meeting != "" || n.now.Sub(recordingwire.RecordingEnd(uploaded)) >= time.Hour
		r, _ := n.round()
		if refID(r.Meeting) != meeting || refID(r.ImportedMeeting) != imported || (r.MatchedRev == r.Revision) != settled {
			rt.Fatalf("matched %q and %q (settled %t), want %q and %q (%t)", refID(r.Meeting), refID(r.ImportedMeeting), r.MatchedRev == r.Revision, meeting, imported, settled)
		}
		if want := recordingwire.GetsMinutes(r); (r.MinutesState == recordingwire.MinutesReady) != want {
			rt.Fatalf("minutes %q, want them: %t", r.MinutesState, want)
		}
	})
}

// A calendar entry that comes after the recording still names it within an hour; a meeting imported later is linked
// within a day and leaves the name and the minutes as they are.
func TestLateCalendarEntries(t *testing.T) {
	n := newCalendarNote(t)
	n.sends(1, materialalgo.KindNote, 10*time.Minute)
	end := noteStart.Add(10 * time.Minute)
	n.now = end.Add(59 * time.Minute)
	if r, calls := n.round(); r.MatchedRev != 0 || r.Meeting != nil || calls != 0 {
		t.Fatalf("nothing there yet: matched_rev %d, %q, %d calls", r.MatchedRev, refID(r.Meeting), calls)
	}
	n.item(kb.KindEvent, "e1", "Weekly sync", noteStart, noteStart.Add(30*time.Minute))
	if r, calls := n.round(); refID(r.Meeting) != "events/e1" || calls != 1 {
		t.Fatalf("within the hour: %q, %d calls", refID(r.Meeting), calls)
	}
	n.item(kb.KindMeeting, "m1", "Imported call", noteStart, time.Time{})
	n.now = end.Add(24*time.Hour - time.Second)
	if r, calls := n.round(); refID(r.ImportedMeeting) != "meetings/m1" || refID(r.Meeting) != "events/e1" || r.Name != "Weekly sync" || calls != 0 {
		t.Fatalf("within a day: imported %q, meeting %q, name %q, %d calls", refID(r.ImportedMeeting), refID(r.Meeting), r.Name, calls)
	}

	n = newCalendarNote(t)
	n.sends(1, materialalgo.KindNote, 10*time.Minute)
	n.now = end.Add(time.Hour)
	n.round()
	n.item(kb.KindEvent, "e1", "Weekly sync", noteStart, noteStart.Add(30*time.Minute))
	if r, calls := n.round(); r.Meeting != nil || r.MatchedRev != 1 || calls != 0 {
		t.Fatalf("past the hour: %q, matched_rev %d, %d calls", refID(r.Meeting), r.MatchedRev, calls)
	}
	n.item(kb.KindMeeting, "m1", "Imported call", noteStart, time.Time{})
	n.now = end.Add(24 * time.Hour)
	if r, _ := n.round(); r.ImportedMeeting != nil {
		t.Fatalf("past the day: %q", refID(r.ImportedMeeting))
	}
}

// A recording an earlier version stored is neither matched nor given minutes after an upgrade, until its owner asks.
func TestAnUpgradeMatchesNoEarlierRecording(t *testing.T) {
	n := newCalendarNote(t)
	n.sends(1, materialalgo.KindNote, 10*time.Minute)
	n.item(kb.KindEvent, "e1", "Weekly sync", noteStart, noteStart.Add(30*time.Minute))
	stored, _ := n.e.Store.Recording(cutoverReplayID)
	stored.MatchVersion = 0 // as the version before stored it
	if err := n.e.RecordingCore().PutMeta(stored); err != nil {
		t.Fatal(err)
	}
	if r, calls := n.round(); r.Meeting != nil || r.MatchedRev != 0 || calls != 0 || r.DocCommits != stored.DocCommits {
		t.Fatalf("matched %q (matched_rev %d) with %d calls", refID(r.Meeting), r.MatchedRev, calls)
	}
	if err := n.summaries.ArmMinutes(t.Context(), cutoverReplayID); err != nil {
		t.Fatal(err)
	}
	if r, _ := n.round(); refID(r.Meeting) != "events/e1" || r.MinutesState != recordingwire.MinutesReady || n.model.calls != 1 {
		t.Fatalf("asked for: %q, minutes %q, %d calls", refID(r.Meeting), r.MinutesState, n.model.calls)
	}
}

// The recap of an all-day recording is told of the day's meetings: recordings over its span, and the calendar's entries
// that start on its day in its zone, less a meeting's other join entries.
func TestDayRecapIsToldOfTheDaysMeetings(t *testing.T) {
	n := newCalendarNote(t)
	n.sends(1, materialalgo.KindMeeting, 10*time.Minute)
	n.item(kb.KindEvent, "e0", "Evening before in Tokyo", noteStart.Add(-20*time.Hour), noteStart.Add(-18*time.Hour))
	n.item(kb.KindEvent, "e1", "Design review", noteStart.Add(3*time.Hour), noteStart.Add(4*time.Hour))
	n.item(kb.KindEvent, "e2", "Next day in Tokyo", noteStart.Add(5*time.Hour), time.Time{})
	n.item(kb.KindMeeting, "m1", "Vendor call", noteStart.Add(time.Minute), time.Time{})
	n.item(kb.KindMeeting, "m2", "Vendor call", noteStart.Add(5*time.Minute), time.Time{}) // joined again
	n.round()                                                                              // the recording carries m1

	const dayID = "00000000-0000-4000-8000-0000000000da"
	if _, err := n.docs.PutRecording(t.Context(), docwriter.PutRecordingRequest{
		ID: dayID, Duration: 7200, Complete: true,
		Upload: materialalgo.Upload{Revision: 1, StartedAt: noteStart.Add(-time.Hour), Device: "phone", Kind: materialalgo.KindDay,
			Language: "en-US", Day: "2026-12-01", TZ: "Asia/Tokyo", Part: 1, Coverage: &matwire.Coverage{To: 7200},
			Segments: []materialalgo.Segment{{Start: 3600, End: 3630, Text: "Ada went through the plan"}}},
	}); err != nil {
		t.Fatal(err)
	}
	day := &dayModel{paid: map[string]int{}}
	_, summaries := recordingProgram(t, n.e, day, func() time.Time { return n.now })()
	n.now = noteStart.Add(20 * time.Hour)
	if wrote, err := summaries.WriteDayRecaps(t.Context(), 1); err != nil || wrote != 1 {
		t.Fatalf("wrote %d recaps, %v", wrote, err)
	}
	var merge string
	for asked := range day.paid {
		if strings.Contains(asked, "已知的会议") {
			merge = asked
		}
	}
	r, _ := n.e.Store.Recording(cutoverReplayID)
	want := "已知的会议：\n1. 会议录音「" + r.Name + "」19:00–19:10\n2. 线上会议「Vendor call」19:01\n3. 日程「Design review」22:00\n"
	if !strings.Contains(merge, want) {
		t.Fatalf("the recap was told:\n%s\nwant:\n%s", merge, want)
	}
}
