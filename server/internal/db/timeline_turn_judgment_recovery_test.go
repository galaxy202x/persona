package db

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTimelineTurnJudgmentRecoveryReadsCandidateWindows(t *testing.T) {
	d, ctx := open(t), context.Background()
	const machine, session = "m-recovery", "chat-recovery"
	var items []proto.Item
	for i := range 8 {
		items = append(items,
			proto.Item{ID: fmt.Sprintf("u%d#0", i), Seq: 2*i + 1, Role: "user", Kind: proto.KindText, Text: fmt.Sprintf("question %d", i)},
			proto.Item{ID: fmt.Sprintf("a%d#0", i), Seq: 2*i + 2, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("answer %d", i)},
		)
	}
	previous := ""
	put := func(history string, revision int64) {
		t.Helper()
		if err := d.PutConversationPage(ctx, ConversationPage{MachineID: machine, SessionID: session, History: history,
			Revision: revision, ExpectedHistory: previous, FromSeq: 0, ThroughSeq: len(items), Tail: true, Items: items}); err != nil {
			t.Fatal(err)
		}
		previous = history
	}
	put("agy:branch::rewrite:wake:0", 1)
	if err := d.AdoptConversation(ctx, machine, session, "segment-recovery", "antigravity", "agy:branch::rewrite:wake:0"); err != nil {
		t.Fatal(err)
	}
	before, err := d.LogicalConversation(ctx, machine, session)
	if err != nil || before == nil {
		t.Fatalf("logical conversation: %+v (err %v)", before, err)
	}
	at := time.Now().UTC().Add(-91 * 24 * time.Hour).Truncate(time.Second)
	rows := []TimelineTurnJudgment{
		{MachineID: machine, SessionID: session, History: before.History, ItemID: "u4#0", Seq: 9, ContentHash: "old", PromptVersion: 2, ModelFP: "fp", Marks: []string{proto.MarkDecision}, Reason: "chosen", JudgedAt: at},
		{MachineID: machine, SessionID: session, History: before.History, ItemID: "u6#0", Seq: 13, ContentHash: "old", PromptVersion: 2, ModelFP: "fp", Marks: []string{proto.MarkDecision}, Reason: "outside", JudgedAt: time.Now().UTC()},
		{MachineID: machine, SessionID: session, History: before.History, ItemID: "u3#0", Seq: 7, ContentHash: "old", PromptVersion: 1, ModelFP: "fp", Marks: []string{proto.MarkDecision}, Reason: "old prompt", JudgedAt: time.Now().UTC()},
		{MachineID: machine, SessionID: session, History: before.History, ItemID: "u2#0", Seq: 5, ContentHash: "old", PromptVersion: 2, ModelFP: "other", Marks: []string{proto.MarkDecision}, Reason: "old model", JudgedAt: time.Now().UTC()},
	}
	if err := d.UpsertTimelineTurnJudgments(ctx, rows); err != nil {
		t.Fatal(err)
	}
	put("agy:branch::rewrite:wake:1", 2)
	if err := d.ObserveConversationSource(ctx, machine, session, "agy:branch::rewrite:wake:1"); err != nil {
		t.Fatal(err)
	}
	current, err := d.LogicalConversation(ctx, machine, session)
	if err != nil || current == nil || current.History == before.History {
		t.Fatalf("history did not rotate: %+v (err %v)", current, err)
	}
	windows := []TimelineTurnJudgmentWindow{
		{ItemID: "u2#0", FromSeq: 1, ThroughSeq: 6, Turns: 3},
		{ItemID: "u3#0", FromSeq: 3, ThroughSeq: 8, Turns: 3},
		{ItemID: "u4#0", FromSeq: 5, ThroughSeq: 10, Turns: 3},
	}
	found, gotItems, err := d.TimelineTurnJudgmentRecovery(ctx, machine, session, current.History, 2, "fp", windows)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found["u4#0"].Reason != "chosen" {
		t.Fatalf("found %+v, want only the marked candidate", found)
	}
	if len(gotItems) != 6 {
		t.Fatalf("read %d items, want only the three-turn window", len(gotItems))
	}
	for i, item := range gotItems {
		if item.Seq != 5+i {
			t.Errorf("item %d has seq %d, want %d", i, item.Seq, 5+i)
		}
	}
	again, againItems, err := d.TimelineTurnJudgmentRecovery(ctx, machine, session, current.History, 2, "fp", windows)
	if err != nil || len(again) != 1 || len(againItems) != 6 {
		t.Fatalf("repeated read: %d rows, %d items (err %v)", len(again), len(againItems), err)
	}
	if empty, noItems, err := d.TimelineTurnJudgmentRecovery(ctx, machine, session, current.History, 2, "fp", nil); err != nil || len(empty) != 0 || len(noItems) != 0 {
		t.Fatalf("empty recovery: %+v, %d items (err %v)", empty, len(noItems), err)
	}

	moved := found["u4#0"]
	if err := d.MoveTimelineTurnJudgments(ctx, current.History, []TimelineTurnJudgment{moved}); err != nil {
		t.Fatal(err)
	}
	stored, err := d.TimelineTurnJudgments(ctx, machine, session, current.History)
	if err != nil || !stored["u4#0"].JudgedAt.Equal(at) {
		t.Fatalf("move changed judged_at: %+v (err %v)", stored["u4#0"], err)
	}
	pruned, err := d.PruneTimelineTurnJudgments(ctx, time.Now().UTC().Add(-90*24*time.Hour))
	if err != nil || pruned != 1 {
		t.Fatalf("pruned %d rows (err %v), want the expired moved row", pruned, err)
	}
	stored, err = d.TimelineTurnJudgments(ctx, machine, session, current.History)
	if err != nil || len(stored) != 0 {
		t.Fatalf("expired row survived: %+v (err %v)", stored, err)
	}
}

func TestTimelineRecoveryWindowOrder(t *testing.T) {
	windows := []TimelineTurnJudgmentWindow{{FromSeq: 8, ThroughSeq: 12}, {FromSeq: 2, ThroughSeq: 6}, {FromSeq: 5, ThroughSeq: 9}}
	got := mergeTimelineRecoveryWindows(windows)
	want := []TimelineTurnJudgmentWindow{{FromSeq: 2, ThroughSeq: 12}}
	if !slices.Equal(got, want) {
		t.Fatalf("merged windows = %+v, want %+v", got, want)
	}
}
