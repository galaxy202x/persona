package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompactionEscalationAndOutputTruncationInDigestAndHandoff(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.devices = append(f.devices, Device{ID: "mac", Name: "Mac", Online: true, Reachable: true})
	now := time.Now().UTC()
	f.sessions["mac"] = []proto.Session{
		{SessionID: "worker-272k", MachineID: "mac", Status: proto.StatusIdle, UpdatedAt: now},
	}
	s := newTestService(t, f)
	s.setSessions("mac", f.sessions["mac"])

	todo := Todo{
		ID:        "todo_compact_1",
		Title:     "Investigate failing CI suite",
		CreatedAt: now,
		Agents: []TodoAgent{
			{MachineID: "mac", SessionID: "worker-272k", Title: "worker", LinkedAt: now},
		},
		Supervision: &Supervision{
			Round:      1,
			Supervisor: "conv1",
			State:      reviewPending,
			AutoReview: &AutoReview{
				Round:    1,
				State:    autoBlocking,
				Count:    3,
				Blocking: 1,
				Findings: "HEAD_FINDING: bad index\n" + strings.Repeat("middle noisy diff line\n", 300) + "TAIL_FINDING: fix migration.sql",
			},
		},
	}
	putTodo(s, todo)

	// Two separate compaction episodes on the worker should trigger checkpoint-handoff advice.
	s.compactionCycles.ObserveSession("mac", "worker-272k", true, now)
	s.compactionCycles.ObserveSession("mac", "worker-272k", false, now.Add(time.Minute))
	s.compactionCycles.ObserveSession("mac", "worker-272k", true, now.Add(2*time.Minute))

	longDetail := "HEAD_DETAIL: starting run\n" + strings.Repeat("repeated diagnostic log entry\n", 250) + "TAIL_DETAIL: panicked on exit"
	e, ok := s.digestEntry(ctx, superviseSignal{
		Todo:   todo.ID,
		Kind:   sigReview,
		Detail: longDetail,
		At:     now,
	}, "")
	if !ok {
		t.Fatal("digestEntry returned ok=false")
	}
	if len(e.Detail) > agentdelivery.DefaultDiagnosticExcerptBytes {
		t.Fatalf("e.Detail exceeded budget: %d > %d", len(e.Detail), agentdelivery.DefaultDiagnosticExcerptBytes)
	}
	for _, want := range []string{"HEAD_DETAIL:", "TAIL_DETAIL:", "Compaction cycle escalation:", "compacted 2 time(s)"} {
		if !strings.Contains(e.Detail, want) {
			t.Errorf("e.Detail missing %q:\n%s", want, e.Detail)
		}
	}
	if e.Review == nil || len(e.Review.Findings) > 4000 {
		t.Fatalf("e.Review.Findings exceeded cap: %d", len(e.Review.Findings))
	}
	if !strings.Contains(e.Review.Findings, "HEAD_FINDING:") || !strings.Contains(e.Review.Findings, "TAIL_FINDING:") {
		t.Fatalf("e.Review.Findings lost head or tail:\n%s", e.Review.Findings)
	}

	handoffText := handoffResultDetail(&taskHandoff{
		ArtifactRef: "/tmp/artifacts/diag-report.log",
		Result:      "received",
		Detail:      "HEAD_HANDOFF: schema ready\n" + strings.Repeat("verbose table dump\n", 300) + "TAIL_HANDOFF: verify complete",
		Target: taskHandoffTarget{
			TodoID: "todo_child",
			Title:  "Child task",
			Check:  "schema verified",
		},
	})
	if !strings.Contains(handoffText, "HEAD_HANDOFF:") || !strings.Contains(handoffText, "TAIL_HANDOFF:") ||
		!strings.Contains(handoffText, "/tmp/artifacts/diag-report.log") {
		t.Fatalf("handoffResultDetail missing head/tail/artifact notice:\n%s", handoffText)
	}
}
