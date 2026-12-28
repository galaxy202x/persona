package db

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
)

func TestLogicalConversationSweepGateAndSessionLookupEmptySchema(t *testing.T) {
	d, ctx := open(t), context.Background()
	needed, err := d.LogicalSweepNeeded(ctx)
	if err != nil || needed {
		t.Fatalf("empty schema sweep needed=%v err=%v", needed, err)
	}
	rows, err := d.LogicalConversationsForSession(ctx, "missing-session")
	if err != nil || len(rows) != 0 {
		t.Fatalf("missing session rows=%d err=%v", len(rows), err)
	}
}

func TestLogicalSweepNeededIgnoresIdleActiveSwitch(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()

	if err := d.AdoptConversation(ctx, "machine-1", "chat-1", "seg-1", "claude", "h-1"); err != nil {
		t.Fatal(err)
	}
	op := ConversationSwitch{OperationID: "op-1", ExpectedEpoch: 1, SourceSegment: "seg-1", Request: json.RawMessage(`{}`)}
	if err := d.BeginConversationSwitch(ctx, "machine-1", "chat-1", op); err != nil {
		t.Fatal(err)
	}
	if needed, err := d.LogicalSweepNeeded(ctx); err != nil || !needed {
		t.Fatalf("preparing switch: needed=%v err=%v, want true", needed, err)
	}
	var seg logwire.Segment
	seg.ID = "seg-2"
	seg.MachineID = "machine-1"
	seg.SessionID = "chat-1-next"
	seg.Engine = "codex"
	seg.SourceHistory = "h-2"
	if err := d.PrepareConversationSegment(ctx, "machine-1", "chat-1", op.OperationID, seg, SegmentRoute{}, 0); err != nil {
		t.Fatal(err)
	}
	if needed, err := d.LogicalSweepNeeded(ctx); err != nil || !needed {
		t.Fatalf("prepared switch: needed=%v err=%v, want true", needed, err)
	}
	if err := d.ActivateConversationSegment(ctx, "machine-1", "chat-1", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	if needed, err := d.LogicalSweepNeeded(ctx); err != nil || needed {
		t.Fatalf("idle active switch without pending input or close_pending: needed=%v err=%v, want false", needed, err)
	}

	// Cancelling a prepared switch leaves its abandoned target close_pending=true, which must keep LogicalSweepNeeded true until closed.
	if err := d.AdoptConversation(ctx, "machine-1", "chat-2", "seg-2a", "claude", "h-2a"); err != nil {
		t.Fatal(err)
	}
	op2 := ConversationSwitch{OperationID: "op-2", ExpectedEpoch: 1, SourceSegment: "seg-2a", Request: json.RawMessage(`{}`)}
	if err := d.BeginConversationSwitch(ctx, "machine-1", "chat-2", op2); err != nil {
		t.Fatal(err)
	}
	seg2 := logwire.Segment{ID: "seg-2b", MachineID: "machine-1", SessionID: "chat-2-next", Engine: "codex", SourceHistory: "h-2b"}
	if err := d.PrepareConversationSegment(ctx, "machine-1", "chat-2", op2.OperationID, seg2, SegmentRoute{}, 0); err != nil {
		t.Fatal(err)
	}
	if cancelled, err := d.CancelConversationSwitch(ctx, "machine-1", "chat-2", op2.OperationID, 1, "expired"); err != nil || !cancelled {
		t.Fatalf("cancel prepared switch: cancelled=%v err=%v, want true", cancelled, err)
	}
	if needed, err := d.LogicalSweepNeeded(ctx); err != nil || !needed {
		t.Fatalf("abandoned close_pending segment: needed=%v err=%v, want true", needed, err)
	}
	if err := d.ConversationSegmentClosed(ctx, "seg-2b"); err != nil {
		t.Fatal(err)
	}
	if needed, err := d.LogicalSweepNeeded(ctx); err != nil || needed {
		t.Fatalf("after closing abandoned segment with only idle active switch left: needed=%v err=%v, want false", needed, err)
	}

	if err := d.EnqueueConversationInput(ctx, "machine-1", "chat-1", "msg-1", 2, json.RawMessage(`{"method":"assistant.send"}`)); err != nil {
		t.Fatal(err)
	}
	if needed, err := d.LogicalSweepNeeded(ctx); err != nil || !needed {
		t.Fatalf("active switch with queued input: needed=%v err=%v, want true", needed, err)
	}
}
