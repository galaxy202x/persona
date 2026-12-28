package codexq

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A session is over when the ledger archived it, or when the node both left the question out of its listing and
// lists the session as ended. Neither half of the second alone ends a card: a listing leaves a question out while
// its inventory is partial, and a session can be listed as ended while its question is still listed.
func TestDepartedNeedsTheLedgerOrBothNodeReports(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		archived, unlisted, ended bool
		want                      bool
	}{
		{name: "pending and listed"},
		{name: "left out of a partial inventory", unlisted: true},
		{name: "session ended, question still listed", ended: true},
		{name: "left out and session ended", unlisted: true, ended: true, want: true},
		{name: "archived while listed", archived: true, want: true},
		{name: "archived and gone", archived: true, unlisted: true, ended: true, want: true},
	} {
		if got := Departed(tc.archived, tc.unlisted, tc.ended); got != tc.want {
			t.Errorf("%s: Departed(%t, %t, %t) = %t, want %t", tc.name, tc.archived, tc.unlisted, tc.ended, got, tc.want)
		}
	}
}

// weighedView is a pending card as the manager's read-only views show it.
type weighedView struct {
	ix    proto.Interaction
	codex bool
}

func (v weighedView) Codex() bool           { return v.codex }
func (v weighedView) MachineID() string     { return v.ix.MachineID }
func (v weighedView) Ix() proto.Interaction { return v.ix }

// Only native Codex questions of the machine asked about are weighed, and a card ends on the ledger alone or on both
// of the node's reports, never on one of them. The archive counts when it is no older than the question: by the
// manager's own time for the card where it has one, by the time the node stamped on the question for a restored card.
func TestWeighAsksTheLedgerAndTheNodeAboutNativeQuestions(t *testing.T) {
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	card := func(machine, session string, native, codex bool) weighedView {
		ix := sampleNativeIx(at)
		ix.ID, ix.MachineID, ix.SessionID = "cxq_"+machine+"_"+session, machine, session
		if !native {
			ix.ToolName, ix.NativeQuestionIndices = "request_user_input", nil
		}
		return weighedView{ix: ix, codex: codex}
	}
	cards := []weighedView{
		card("mac-a", "archived", true, true), card("mac-a", "exited", true, true), card("mac-a", "running", true, true),
		card("mac-a", "blocking", false, true), card("mac-a", "screen", true, false), card("mac-b", "archived", true, true),
	}
	var asked []string
	archivedAt := at.Add(time.Hour)
	weigh := func(machine string) Weighed {
		asked = nil
		return Weigh(machine, cards, func(machine, session string) (time.Time, bool) {
			if session == "archived" {
				return archivedAt, true
			}
			return time.Time{}, false
		}, func(ix proto.Interaction) bool {
			asked = append(asked, ix.ID)
			return ix.SessionID == "exited"
		})
	}
	w := weigh("mac-a")
	if got, want := strings.Join(asked, ","), "cxq_mac-a_archived,cxq_mac-a_exited,cxq_mac-a_running"; got != want {
		t.Errorf("the node's session list was asked about %q, want %q", got, want)
	}
	before, after := archivedAt.Add(-time.Minute), archivedAt.Add(time.Nanosecond)
	for _, tc := range []struct {
		name     string
		card     weighedView
		unlisted bool
		heard    time.Time
		want     bool
	}{
		{"archived while listed", cards[0], false, before, true},
		{"archived and left out", cards[0], true, before, true},
		{"archived as the manager first heard of it", cards[0], false, archivedAt, true},
		{"archived, restored from the store", cards[0], false, time.Time{}, true},
		{"first heard of after the archive, whatever the node's clock says", cards[0], false, after, false},
		{"first heard of after the archive and left out since", cards[0], true, after, false},
		{"exited and left out", cards[1], true, before, true},
		{"exited and left out, heard of after an archive elsewhere", cards[1], true, after, true},
		{"exited, still listed", cards[1], false, before, false},
		{"running, left out of a partial inventory", cards[2], true, before, false},
		{"a blocking question", cards[3], true, before, false},
		{"not a Codex card", cards[4], true, before, false},
		{"another computer", cards[5], true, before, false},
	} {
		if got := w.Ends(&tc.card.ix, tc.unlisted, tc.heard); got != tc.want {
			t.Errorf("%s: Ends = %t, want %t", tc.name, got, tc.want)
		}
	}
	later := cards[0].ix
	later.CreatedAt = at.Add(time.Minute)
	if w.Ends(&later, true, before) {
		t.Error("a later question under the same id ended by the evidence of the earlier one")
	}
	if all := weigh(""); !all.Ends(&cards[5].ix, false, before) || !all.Ends(&cards[0].ix, false, before) {
		t.Error("weighing every machine left out an archived session's question")
	}
	if (Weighed{}).Ends(&cards[0].ix, true, before) {
		t.Error("the zero Weighed ended a card")
	}
	archivedAt = at.Add(-time.Minute) // the archive is older than the question the node stamped
	if weigh("mac-a").Ends(&cards[0].ix, false, time.Time{}) {
		t.Error("a restored question asked after the archive ended with it")
	}
}

// The first saves of a listing's new cards are written in the listing's turn at the stored rows, so a pass that
// ends cards with their session waits through them; a card that ended before is not saved. The pass that waited
// is done before anything is shown, and a card it ended is neither shown nor announced.
func TestPublishAddedSavesInItsTurnAndLetsAWaitingPassEndFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
		card := func(id string) proto.Interaction {
			ix := sampleNativeIx(at)
			ix.ID = id
			return ix
		}
		open, over, quiet, settled, replaced, terminal := card("open"), card("over"), card("quiet"), card("settled"), card("replaced"), card("terminal")
		terminal.TerminalOnly = true
		approval := card("approval")
		approval.ToolName, approval.NativeQuestionIndices = "request_user_input", nil
		added := []proto.Interaction{open, over, quiet, settled, replaced, terminal, approval}
		ended := map[string]bool{"settled": true} // ended before its save
		pending := func(id string) (proto.Interaction, bool) {
			switch {
			case ended[id]:
				return proto.Interaction{}, false
			case id == "replaced": // a later question took the id
				ix := card(id)
				ix.CreatedAt = at.Add(time.Minute)
				return ix, true
			}
			return card(id), true
		}
		held := make(chan struct{}, 1)
		turn := func() func() {
			held <- struct{}{}
			return func() { <-held }
		}
		var got []string
		step := func(name string) func(proto.Interaction) {
			return func(ix proto.Interaction) { got = append(got, name+" "+ix.ID) }
		}
		record := func(ix proto.Interaction) {
			got = append(got, "record "+ix.ID)
			if ix.ID != "open" {
				return
			}
			go func() { // a pass finds the session of "over" over while the first card is being saved
				defer turn()()
				got = append(got, "pass")
				ended["over"] = true
			}()
			synctest.Wait()
			if ended["over"] {
				t.Error("a pass ended a card while the listing's saves were being written")
			}
		}
		PublishAdded(added, map[string]bool{"quiet": true}, turn, pending, record, step("tell"), step("show"), step("ask"), step("announce"))
		want := "record open,record over,record quiet,record terminal,record approval,pass," +
			"announce open,show quiet,ask quiet,tell terminal,announce approval"
		if s := strings.Join(got, ","); s != want {
			t.Errorf("published\n %q, want\n %q", s, want)
		}
		got = nil
		idle := func() func() { t.Error("a listing that added nothing took the turn"); return func() {} }
		PublishAdded(nil, nil, idle, pending, record, step("tell"), step("show"), step("ask"), step("announce"))
		if len(got) != 0 {
			t.Errorf("a listing that added nothing did %v", got)
		}
	})
}

// A card the store already has under the same occurrence was held by the manager before, so a listing that brings
// it has no time of its own for it; any other card is first heard of now.
func TestFirstHeardIsNowUnlessTheStoreHasTheOccurrence(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	ix := sampleNativeIx(now.Add(-time.Hour))
	same := func(a, b proto.Interaction) bool { return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) }
	earlier := ix
	earlier.CreatedAt = ix.CreatedAt.Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		stored *db.InteractionRecord
		want   time.Time
	}{
		{"nothing stored", nil, now},
		{"the same occurrence, pending", &db.InteractionRecord{Interaction: ix, Status: "pending"}, time.Time{}},
		{"the same occurrence, ended", &db.InteractionRecord{Interaction: ix, Status: "cancelled"}, time.Time{}},
		{"an earlier question under the id", &db.InteractionRecord{Interaction: earlier, Status: "resolved"}, now},
	} {
		if got := FirstHeard(now, tc.stored, ix, same); !got.Equal(tc.want) {
			t.Errorf("%s: FirstHeard = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The outcome of a session that is over is a withdrawal with no answer, and it alone waits for an attempt that is
// at the node: rollout facts and a confirmed answer settle a card whatever its slot holds.
func TestSessionOverYieldsToAnAttemptAtTheNode(t *testing.T) {
	over := SessionOver()
	if over.Status() != "cancelled" || over.By() != db.EndedByWithdrawn || over.Resolution() != nil || over.TurnAborted() {
		t.Fatalf("SessionOver = %q by %q with %+v, turn aborted %t", over.Status(), over.By(), over.Resolution(), over.TurnAborted())
	}
	answer := proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}
	receipt := Settled("resolved", "owner", &answer)

	free := NewAttemptSlot()
	release, ok := over.Hold(free)
	if !ok || len(free) != 1 {
		t.Fatalf("a free slot: ok=%t held=%d, want the slot taken while the end is saved", ok, len(free))
	}
	release()
	if len(free) != 0 {
		t.Fatal("the slot stayed held after the end was saved: the delivery worker could never look again")
	}
	if release, ok := over.Hold(nil); !ok {
		t.Fatal("a card with no queued answer has no attempt to wait for")
	} else {
		release()
	}

	busy := NewAttemptSlot()
	busy <- struct{}{} // an attempt is at the node
	release, ok = over.Hold(busy)
	release()
	if ok || len(busy) != 1 {
		t.Fatalf("an attempt at the node: ok=%t held=%d, want the end refused and the attempt's slot untouched", ok, len(busy))
	}
	release, ok = receipt.Hold(busy)
	release()
	if !ok || len(busy) != 1 {
		t.Fatalf("a receipt during an attempt: ok=%t held=%d, want it to settle without touching the slot", ok, len(busy))
	}
}

// Ending a card whose session is over drops its saved answer and wakes its worker; a settled answer keeps the
// intent it was matched against and marks the delivery done.
func TestOutcomeCloseDropsTheQueuedAnswerOnlyWhenTheSessionIsOver(t *testing.T) {
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	saved := &db.CodexQuestionIntent{By: "owner", At: at}

	intent, delivery, wait, recheck := saved, proto.QueueAnswer(at), "busy", make(chan struct{}, 1)
	SessionOver().Close(&intent, &delivery, &wait, recheck)
	if intent != nil || !delivery.IsOpen() || wait != "" || len(recheck) != 1 {
		t.Fatalf("session over: intent=%v delivery=%+v wait=%q woken=%d, want the answer dropped and the worker woken",
			intent, delivery, wait, len(recheck))
	}

	intent, delivery, wait, recheck = saved, proto.QueueAnswer(at), "busy", make(chan struct{}, 1)
	Settled("resolved", "owner", nil).Close(&intent, &delivery, &wait, recheck)
	if intent != saved || delivery.IsQueued() || delivery.IsUnconfirmed() || len(recheck) != 0 {
		t.Fatalf("settled: intent=%v delivery=%+v woken=%d, want the intent kept and the delivery done", intent, delivery, len(recheck))
	}
}

// The delivery loop reports after every attempt, with the slot free again: an end that waited for the attempt can
// then take the slot. It reports after a refusal the loop retries and after the attempt that ends the loop.
func TestDeliverReportsEachAttemptOnceItsSlotIsFree(t *testing.T) {
	ix := sampleNativeIx(time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC))
	ix.ExpiresAt = time.Now().Add(time.Hour)
	slot := NewAttemptSlot()
	recheck := make(chan struct{}, 1)
	var calls, rested int
	var heldAtRest []int
	Deliver(context.Background(), ix, proto.Resolution{}, "owner", time.Minute, nil, recheck, slot, deliveryFuncs{
		IsCurrentF: func() bool { return true },
		ShowF:      func() {},
		CallNodeF: func(context.Context, map[string]any) error {
			if len(slot) != 1 {
				t.Error("the attempt went to the node without holding its slot")
			}
			calls++
			if calls == 1 {
				Recheck(recheck) // ask again at once instead of waiting out the retry delay
				return &rpc.Error{Code: proto.CodexAnswerBusy}
			}
			return errors.New("connection lost")
		},
		SetWaitF:     func(string) bool { return false },
		LogWaitF:     func(string) {},
		MarkFailureF: func(context.Context, string) {},
		FinishF:      func(proto.Resolution, string, string) { t.Error("an unconfirmed native answer finished the card") },
		RestedF: func() {
			rested++
			heldAtRest = append(heldAtRest, len(slot))
		},
	})
	if calls != 2 || rested != 2 || heldAtRest[0] != 0 || heldAtRest[1] != 0 {
		t.Fatalf("calls=%d rested=%d slot held at rest=%v, want a report after each of two attempts with the slot free", calls, rested, heldAtRest)
	}
}

// A listing with native evidence says which pending native questions it left out, so the manager can tell a
// question the node no longer lists from one it lists as unreadable. A listing without that evidence ends what it
// leaves out, and reports nothing to keep.
func TestReconcileExistingReportsQuestionsTheListingLeftOut(t *testing.T) {
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	ix := sampleNativeIx(at)
	same := func(a, b proto.Interaction) bool { return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) }
	unreadable := ix
	unreadable.QuestionSourceUnavailable = true
	answered := "Blue"
	fact := proto.CodexQuestionFact{SessionID: proto.CodexSessionID(ix.SessionID), CallID: proto.CodexCallID(ix.ToolUseID), CreatedAt: at, Answer: &answered}
	for _, tc := range []struct {
		name     string
		evidence bool
		listed   []proto.Interaction
		facts    []proto.CodexQuestionFact
		want     map[string]bool
		wantGone int
	}{
		{name: "left out", evidence: true, want: map[string]bool{ix.ID: true}},
		{name: "listed", evidence: true, listed: []proto.Interaction{ix}, want: map[string]bool{ix.ID: false}},
		{name: "listed as unreadable", evidence: true, listed: []proto.Interaction{unreadable}, want: map[string]bool{ix.ID: false}},
		{name: "settled by a rollout fact", evidence: true, facts: []proto.CodexQuestionFact{fact}, want: map[string]bool{}},
		{name: "a node without native evidence", want: map[string]bool{}, wantGone: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listed := map[string]proto.Interaction{}
			for _, l := range tc.listed {
				listed[l.ID] = l
			}
			existing := []ExistingCard{NewExistingCard(ix.ID, ix, true, nil, proto.AnswerDelivery{}, false, false)}
			diff := ReconcileExisting(ix.MachineID, tc.evidence, tc.facts, existing, listed, same)
			got := map[string]bool{}
			diff.EachListing(func(id string, unlisted bool) { got[id] = unlisted })
			if len(got) != len(tc.want) || len(diff.Gone()) != tc.wantGone {
				t.Fatalf("listing report %v with %d gone, want %v with %d gone", got, len(diff.Gone()), tc.want, tc.wantGone)
			}
			for id, unlisted := range tc.want {
				if v, ok := got[id]; !ok || v != unlisted {
					t.Fatalf("listing report %v, want %v", got, tc.want)
				}
			}
		})
	}
	var zero ReconcileOutcome
	zero.EachListing(func(string, bool) { t.Error("the zero outcome reported a listing") })
}
