package views

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type timelineRecoveryFixture struct {
	t        *testing.T
	h        *rotationHost
	c        *Component
	d        *db.DB
	job      timelineImportanceJob
	marked   map[int][]string
	judgedAt time.Time
	revision int64
	previous string
}

func newTimelineRecoveryFixture(t *testing.T, d *db.DB, total int, marked map[int][]string) *timelineRecoveryFixture {
	t.Helper()
	h := &rotationHost{timelineCacheHost: newTimelineCacheHost(total), events: make(chan struct{}, 16)}
	h.Host = newComponent(t, newFakeHub().withMachine(), d).host
	for i := range h.items {
		h.items[i].Text = fmt.Sprintf("%s %d", h.items[i].Text, i/2)
	}
	f := &timelineRecoveryFixture{
		t: t, h: h, d: d, marked: marked,
		job:      timelineImportanceJob{machine: "m", session: wireids.SessionID(randomHex(8)), backfill: true, first: "u0#0"},
		judgedAt: time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second),
	}
	f.h.history = "agy:branch::rewrite:wake:0"
	f.job.wantHistory = f.h.history
	f.c = New(h)
	f.put()
	f.seed()
	return f
}

func (f *timelineRecoveryFixture) put() {
	f.revision++
	through := 0
	for _, item := range f.h.items {
		through = max(through, item.Seq)
	}
	if err := f.d.PutConversationPage(f.h.life, db.ConversationPage{
		MachineID: string(f.job.machine), SessionID: string(f.job.session), History: f.h.history,
		Revision: f.revision, ExpectedHistory: f.previous, FromSeq: 0, ThroughSeq: through, Tail: true, Items: f.h.items,
	}); err != nil {
		f.t.Fatal(err)
	}
	f.previous = f.h.history
}

func (f *timelineRecoveryFixture) seed() {
	turns := extractTimelineImportanceTurns(f.h.items)
	valid := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	var rows []db.TimelineTurnJudgment
	for i, turn := range turns {
		marks := slices.Clone(f.marked[i])
		reason := ""
		if len(marks) > 0 {
			reason = fmt.Sprintf("reason %d", i)
		}
		row := db.TimelineTurnJudgment{
			MachineID: f.job.machine, SessionID: f.job.session, History: f.h.history,
			ItemID: turn.item, Seq: turn.seq, ContentHash: timelineContextKey(turns, i, valid, nil),
			PromptVersion: TimelineImportancePromptVer, ModelFP: f.h.fp,
			Marks: marks, Reason: reason, JudgedAt: f.judgedAt,
		}
		rows = append(rows, row)
		valid[turn.item] = row
	}
	if err := f.d.UpsertTimelineTurnJudgments(f.h.life, rows); err != nil {
		f.t.Fatal(err)
	}
}

func timelineRecoveryWindows(items []proto.Item) (windows []db.TimelineTurnJudgmentWindow, latest []proto.UserInputItemID) {
	positions := transcript.UserInputPositionsWithHighlights(items, true, nil, nil)
	genuine := slices.DeleteFunc(slices.Clone(positions), func(p proto.UserInputPosition) bool { return p.Origin != "" || p.ID == "" })
	cut := max(0, len(genuine)-timelineImportanceBackfillMax)
	for _, p := range genuine[cut:] {
		latest = append(latest, proto.UserInputItemID(p.ID))
	}
	for i, p := range genuine[:cut] {
		from := max(0, i-2)
		windows = append(windows, db.TimelineTurnJudgmentWindow{
			ItemID: proto.UserInputItemID(p.ID), FromSeq: genuine[from].Seq, ThroughSeq: genuine[i+1].Seq - 1,
			Turns: i - from + 1,
		})
	}
	return windows, latest
}

func (f *timelineRecoveryFixture) run(t *testing.T, wake int) {
	t.Helper()
	f.h.history = fmt.Sprintf("agy:branch::rewrite:wake:%d", wake)
	f.job.wantHistory = f.h.history
	f.put()
	f.job.recover, f.job.missingIDs = timelineRecoveryWindows(f.h.items)
	f.h.asked = nil
	f.c.executeTimelineImportanceJob(f.h.life, f.job)
	if len(f.h.asked) > timelineImportanceBackfillMax {
		t.Fatalf("wake %d asked the model about %d turns", wake, len(f.h.asked))
	}
	for _, id := range f.h.asked {
		if !slices.Contains(f.job.missingIDs, id) {
			t.Fatalf("wake %d asked the model about old turn %s", wake, id)
		}
	}
	for _, turns := range f.h.readTurns {
		if turns > timelineImportanceBackfillMax+4 {
			t.Fatalf("read budget grew to %d turns", turns)
		}
	}
}

func (f *timelineRecoveryFixture) rows(t *testing.T) map[proto.UserInputItemID]db.TimelineTurnJudgment {
	t.Helper()
	rows, err := f.d.TimelineTurnJudgments(f.h.life, f.job.machine, f.job.session, f.h.history)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (f *timelineRecoveryFixture) overlay(t *testing.T) proto.UserInputIndex {
	t.Helper()
	positions := transcript.UserInputPositionsWithHighlights(f.h.items, true, nil, nil)
	raw, _ := json.Marshal(proto.UserInputIndex{Total: len(positions), Inputs: positions, History: f.h.history})
	out := f.c.OverlayTimelineHighlights(f.h.life, string(f.job.machine), string(f.job.session), raw)
	var index proto.UserInputIndex
	if err := json.Unmarshal(out, &index); err != nil {
		t.Fatal(err)
	}
	return index
}

func TestTimelineHistoryRecoveryPG(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	d, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	t.Run("old_marks_survive_repeated_wakes", func(t *testing.T) {
		marked := map[int][]string{
			0: {proto.MarkDecision}, 2: {proto.MarkConclusion}, 20: {proto.MarkDecision},
			30: {proto.MarkConclusion}, 45: {proto.MarkDecision}, 70: {proto.MarkConclusion},
		}
		f := newTimelineRecoveryFixture(t, d, 72, marked)
		for wake := 1; wake <= 3; wake++ {
			if wake == 1 {
				f.h.history = "agy:branch::rewrite:wake:1"
				f.job.wantHistory = f.h.history
				f.put()
				f.h.asked = nil
				f.overlay(t) // the real read enqueues both the bounded backfill and the old-mark recovery
				f.c.WaitTimelineImportance()
			} else {
				f.run(t, wake)
			}
			if len(f.h.asked) != 0 {
				t.Fatalf("wake %d asked the model about %v", wake, f.h.asked)
			}
			for _, turns := range f.h.readTurns {
				if turns > timelineImportanceBackfillMax+4 {
					t.Fatalf("wake %d read %d turns", wake, turns)
				}
			}
			rows := f.rows(t)
			if len(rows) != timelineImportanceBackfillMax+4 {
				t.Fatalf("wake %d stored %d current rows, want recent turns and four old marks", wake, len(rows))
			}
			for i := range 31 {
				row, ok := rows[proto.UserInputItemID(fmt.Sprintf("u%d#0", i))]
				if len(marked[i]) == 0 {
					if ok {
						t.Fatalf("wake %d moved ordinary old turn %d", wake, i)
					}
					continue
				}
				if !ok || !slices.Equal(row.Marks, marked[i]) || !row.JudgedAt.Equal(f.judgedAt) {
					t.Fatalf("wake %d lost old mark %d: %+v", wake, i, row)
				}
			}
		}
		index := f.overlay(t)
		f.c.WaitTimelineImportance()
		byID := map[string][]string{}
		for _, p := range index.Inputs {
			byID[p.ID] = p.Marks
		}
		for i, marks := range marked {
			id := fmt.Sprintf("u%d#0", i)
			if !slices.Equal(byID[id], marks) {
				t.Errorf("overlay %s marks = %v, want %v", id, byID[id], marks)
			}
		}
	})

	for _, tc := range []struct {
		name     string
		editTurn int
	}{
		{"edited_answer", 20},
		{"edited_previous_context", 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marked := map[int][]string{
				2: {proto.MarkDecision}, 20: {proto.MarkDecision}, 22: {proto.MarkConclusion},
				30: {proto.MarkDecision}, 70: {proto.MarkConclusion},
			}
			f := newTimelineRecoveryFixture(t, d, 80, marked)
			f.run(t, 1)
			f.h.items[2*tc.editTurn+1].Text += " edited"
			f.run(t, 2)
			rows := f.rows(t)
			for _, i := range []int{20, 22} {
				if _, ok := rows[proto.UserInputItemID(fmt.Sprintf("u%d#0", i))]; ok {
					t.Errorf("turn %d kept a judgment after its content or context changed", i)
				}
			}
			for _, i := range []int{2, 30, 70} {
				row, ok := rows[proto.UserInputItemID(fmt.Sprintf("u%d#0", i))]
				if !ok || !row.JudgedAt.Equal(f.judgedAt) {
					t.Errorf("unchanged turn %d lost its judgment", i)
				}
			}
			before := len(rows)
			f.run(t, 2)
			if got := len(f.rows(t)); got != before {
				t.Fatalf("repeated rotation changed current row count from %d to %d", before, got)
			}
		})
	}

	t.Run("removed_turn_and_forked_ids", func(t *testing.T) {
		marked := map[int][]string{
			2: {proto.MarkDecision}, 10: {proto.MarkDecision}, 11: {proto.MarkConclusion},
			12: {proto.MarkDecision}, 19: {proto.MarkConclusion}, 50: {proto.MarkDecision},
		}
		f := newTimelineRecoveryFixture(t, d, 60, marked)
		f.run(t, 1)
		f.h.items = slices.Delete(f.h.items, 20, 22)
		f.h.history = "agy:branch::rewrite:wake:2"
		f.job.wantHistory = f.h.history
		f.put()
		f.job.recover, _ = timelineRecoveryWindows(f.h.items)
		f.c.recoverTimelineJudgments(f.h.life, f.d, f.job, f.h.history, f.h.fp, f.rows(t))
		rows := f.rows(t)
		for _, i := range []int{10, 11, 12} {
			if _, ok := rows[proto.UserInputItemID(fmt.Sprintf("u%d#0", i))]; ok {
				t.Errorf("removed turn or its dependent %d kept a judgment", i)
			}
		}
		for _, i := range []int{2, 19} {
			if _, ok := rows[proto.UserInputItemID(fmt.Sprintf("u%d#0", i))]; !ok {
				t.Errorf("unchanged turn %d was not recovered", i)
			}
		}

		for i := 20; i < len(f.h.items); i++ {
			f.h.items[i].ID = "fork-" + f.h.items[i].ID
		}
		f.h.history = "agy:branch::rewrite:wake:3"
		f.job.wantHistory = f.h.history
		f.put()
		f.job.recover, _ = timelineRecoveryWindows(f.h.items)
		f.c.recoverTimelineJudgments(f.h.life, f.d, f.job, f.h.history, f.h.fp, f.rows(t))
		rows = f.rows(t)
		if _, ok := rows["fork-u10#0"]; ok {
			t.Fatal("a forked turn inherited the old turn's judgment")
		}
		if _, ok := rows["u2#0"]; !ok {
			t.Fatal("the unchanged prefix did not survive the fork")
		}
	})
}

func TestTimelineRecoveryMatchWindow(t *testing.T) {
	turns := []timelineTurnMaterial{{item: "a", ask: "first"}, {item: "b", ask: "second"}, {item: "c", ask: "third"}}
	for i := range turns {
		turns[i].answer = fmt.Sprintf("answer %d", i)
		turns[i].hash = timelineTurnContentHash(turns[i].ask, turns[i].answer, turns[i].card, turns[max(0, i-2):i]...)
	}
	valid := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	var row db.TimelineTurnJudgment
	for i, turn := range turns {
		row = db.TimelineTurnJudgment{ItemID: turn.item, ContentHash: timelineContextKey(turns, i, valid, nil), Marks: []string{proto.MarkDecision}, Reason: "chosen"}
		valid[turn.item] = row
	}
	if !timelineRecoveryMatch(turns, 2, row, valid) {
		t.Fatal("the unchanged window did not match")
	}
	// Minimal failing example: changing the first answer invalidates the third turn.
	turns[0].answer += " edited"
	for i := range turns {
		turns[i].hash = timelineTurnContentHash(turns[i].ask, turns[i].answer, turns[i].card, turns[max(0, i-2):i]...)
	}
	if timelineRecoveryMatch(turns, 2, row, valid) {
		t.Fatal("an edited answer at the window start still matched")
	}
}

func TestTimelineRecoveryDoneProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var book timelineImportanceWorkerBook
		history := rapid.StringN(1, 8, -1).Draw(t, "history")
		if !book.noteTimelineRecovery("m", "s", history) || !book.timelineRecoveryDone("m", "s", history) {
			t.Fatal("the first scan was not recorded")
		}
		if book.noteTimelineRecovery("m", "s", history) {
			t.Fatal("the same history was scanned twice")
		}
		next := history + ":wake"
		if !book.noteTimelineRecovery("m", "s", next) || !book.timelineRecoveryDone("m", "s", next) {
			t.Fatal("the next history did not get one fresh scan")
		}
		if book.timelineRecoveryDone("m", "s", history) {
			t.Fatal("the previous history stayed marked after a rotation")
		}
		if len(book.skipped) != 1 {
			t.Fatalf("retained %d session entries, want one", len(book.skipped))
		}
	})
}

func TestTimelineRecoveryMatchProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		turns := []timelineTurnMaterial{{item: "a"}, {item: "b"}, {item: "c"}}
		for i := range turns {
			turns[i].ask = rapid.StringN(1, 12, -1).Draw(t, fmt.Sprintf("ask-%d", i))
			turns[i].answer = rapid.StringN(1, 12, -1).Draw(t, fmt.Sprintf("answer-%d", i))
			turns[i].hash = timelineTurnContentHash(turns[i].ask, turns[i].answer, turns[i].card, turns[max(0, i-2):i]...)
		}
		valid := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
		var row db.TimelineTurnJudgment
		for i, turn := range turns {
			row = db.TimelineTurnJudgment{ItemID: turn.item, ContentHash: timelineContextKey(turns, i, valid, nil), Marks: []string{proto.MarkDecision}, Reason: "chosen"}
			valid[turn.item] = row
		}
		if !timelineRecoveryMatch(turns, 2, row, valid) {
			t.Fatal("unchanged input did not match")
		}
		edited := rapid.IntRange(0, 2).Draw(t, "edited-turn")
		turns[edited].answer += " edited"
		for i := range turns {
			turns[i].hash = timelineTurnContentHash(turns[i].ask, turns[i].answer, turns[i].card, turns[max(0, i-2):i]...)
		}
		if timelineRecoveryMatch(turns, 2, row, valid) {
			t.Fatalf("turn %d changed but the judgment still matched", edited)
		}
	})
}
