package convswitch

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

type logicalLookupStore struct {
	rows      []db.LogicalConversation
	needed    bool
	fullScans int
}

func (s *logicalLookupStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func (s *logicalLookupStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	s.fullScans++
	return s.rows, nil
}

func (s *logicalLookupStore) LogicalSweepNeeded(context.Context) (bool, error) {
	return s.needed, nil
}

func TestSweepRowsSkipsFullReadWhenNoWorkIsPending(t *testing.T) {
	st := &logicalLookupStore{}
	rows, err := SweepRows(context.Background(), st)
	if err != nil || rows != nil || st.fullScans != 0 {
		t.Fatalf("idle sweep: rows=%v scans=%d err=%v", rows, st.fullScans, err)
	}
	st.needed = true
	if _, err := SweepRows(context.Background(), st); err != nil || st.fullScans != 1 {
		t.Fatalf("pending sweep: scans=%d err=%v", st.fullScans, err)
	}
}

type legacyLogicalStore struct {
	rows      []db.LogicalConversation
	fullScans int
}

func (s *legacyLogicalStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	s.fullScans++
	return s.rows, nil
}

func TestSweepRowsWithoutGateKeepsFullRead(t *testing.T) {
	st := &legacyLogicalStore{rows: []db.LogicalConversation{{SessionID: "s"}}}
	rows, err := SweepRows(context.Background(), st)
	if err != nil || len(rows) != 1 || st.fullScans != 1 {
		t.Fatalf("legacy store: rows=%v scans=%d err=%v", rows, st.fullScans, err)
	}
}

func TestNeedsSweepSkipsIdleActiveSwitch(t *testing.T) {
	idleActive := db.LogicalConversation{
		Switch: &db.ConversationSwitch{OperationID: "op-1", Phase: "active"},
	}
	if NeedsSweep(idleActive, false) {
		t.Fatal("idle phase=active switch without pending input or close_pending should not need sweep")
	}
	if !NeedsSweep(idleActive, true) {
		t.Fatal("phase=active switch with pending input must need sweep")
	}
	withClose := idleActive
	withClose.Segments = append(withClose.Segments, logwire.Segment{ID: "seg-1", ClosePending: true})
	if !NeedsSweep(withClose, false) {
		t.Fatal("phase=active switch with ClosePending segment must need sweep")
	}
	for _, phase := range []string{"preparing", "prepared", "in_doubt"} {
		c := db.LogicalConversation{Switch: &db.ConversationSwitch{OperationID: "op-" + phase, Phase: phase}}
		if !NeedsSweep(c, false) {
			t.Fatalf("phase=%s switch must need sweep", phase)
		}
	}
}
