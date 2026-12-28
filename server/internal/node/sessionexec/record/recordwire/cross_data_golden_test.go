package recordwire

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The golden strings below were produced by the pre-move types
// (modelswitch.queuedModel and herdr.mcpPolicy) so the move cannot change the
// persisted JSON shape.

const goldenQueuedModel = `{"model":"claude-sonnet-4","effort":"high","at":"2026-12-28T03:00:00Z","error":"model refused","pane":"pane-1","pid":4242,"process_start":"2026-12-28T03:00:00Z","model_applied":true,"confirmation_offset":-7}`

func goldenQueuedModelValue() QueuedModel {
	off := int64(-7)
	return QueuedModel{
		QueuedModel: proto.QueuedModel{
			Model:  "claude-sonnet-4",
			Effort: "high",
			At:     time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC),
			Error:  "model refused",
		},
		Pane:               "pane-1",
		PID:                4242,
		ProcessStart:       "2026-12-28T03:00:00Z",
		ModelApplied:       true,
		ConfirmationOffset: &off,
	}
}

func TestQueuedModelEncodingMatchesPreMoveGolden(t *testing.T) {
	got, err := json.Marshal(goldenQueuedModelValue())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != goldenQueuedModel {
		t.Fatalf("QueuedModel JSON changed:\n got %s\nwant %s", got, goldenQueuedModel)
	}
	var back QueuedModel
	if err := json.Unmarshal([]byte(goldenQueuedModel), &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, goldenQueuedModelValue()) {
		t.Fatalf("QueuedModel round trip mismatch:\n got %+v\nwant %+v", back, goldenQueuedModelValue())
	}
}

func TestQueuedModelFailedGuardsNilAndCopiesOffset(t *testing.T) {
	var nilQ *QueuedModel
	if nilQ.Failed("boom") != nil {
		t.Fatal("nil QueuedModel.Failed returned non-nil")
	}
	off := int64(42)
	orig := &QueuedModel{Pane: "p1", ConfirmationOffset: &off}
	failed := orig.Failed("refused")
	*failed.ConfirmationOffset = 99
	if *orig.ConfirmationOffset != 42 {
		t.Fatalf("QueuedModel.Failed aliased ConfirmationOffset: orig=%d", *orig.ConfirmationOffset)
	}

	qFresh := QueuedModel{
		QueuedModel: proto.QueuedModel{Model: "gpt-x", At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		Pane:        "p2",
	}
	got, err := json.Marshal(qFresh.Failed("refused by user"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"gpt-x","at":"2026-01-02T03:04:05Z","error":"refused by user","pane":"p2"}`
	if string(got) != want {
		t.Fatalf("Failed JSON changed:\n got %s\nwant %s", got, want)
	}
}

const goldenMCPPolicy = `{"mode":"allowlist","servers":["zebra","alpha"],"config_file":"/home/u/.claude.json"}`

func goldenMCPPolicyValue() MCPPolicy {
	cfg := "/home/u/.claude.json"
	return MCPPolicy{Mode: "allowlist", Servers: []string{"zebra", "alpha"}, ConfigFile: &cfg}
}

func TestMCPPolicyEncodingMatchesPreMoveGolden(t *testing.T) {
	got, err := json.Marshal(goldenMCPPolicyValue())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != goldenMCPPolicy {
		t.Fatalf("MCPPolicy JSON changed:\n got %s\nwant %s", got, goldenMCPPolicy)
	}
	var back MCPPolicy
	if err := json.Unmarshal([]byte(goldenMCPPolicy), &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, goldenMCPPolicyValue()) {
		t.Fatalf("MCPPolicy round trip mismatch:\n got %+v\nwant %+v", back, goldenMCPPolicyValue())
	}
}

func TestCloneMCPPolicyDeepCopies(t *testing.T) {
	p := goldenMCPPolicyValue()
	clone := CloneMCPPolicy(&p)
	if clone == nil || clone.ConfigFile == nil || clone.ConfigFile == p.ConfigFile {
		t.Fatal("CloneMCPPolicy did not copy ConfigFile pointer")
	}
	clone.Servers[0] = "changed"
	if p.Servers[0] != "zebra" {
		t.Fatal("CloneMCPPolicy aliased Servers slice")
	}
	if CloneMCPPolicy(nil) != nil {
		t.Fatal("CloneMCPPolicy(nil) must return nil")
	}
}
