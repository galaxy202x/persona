package agentdelivery

import (
	"strings"
	"testing"
	"time"
)

func TestBoundDiagnosticExcerptPreservesShortText(t *testing.T) {
	short := "HEAD line\nTAIL ok"
	got := BoundDiagnosticExcerpt(short, "/tmp/out.log", "test output", 512)
	if got != short {
		t.Fatalf("short text mutated: got %q, want %q", got, short)
	}
}

func TestBoundDiagnosticExcerptTruncatesHeadTailWithArtifactNotice(t *testing.T) {
	head := "HEADER_START: run summary id=abc123\n"
	middle := strings.Repeat("info: normal step progress line\n", 120)
	midErr := "FATAL ERROR: exit code 1 on assertion CheckFoo\n"
	tail := "TAIL_CONCLUSION: failed 2 specs after cleanup\n"
	full := head + middle + midErr + middle + tail

	const maxBytes = 600
	artifact := "/var/log/persona/worker-diag-42.log"
	got := BoundDiagnosticExcerpt(full, artifact, "diagnostic output", maxBytes)
	if len(got) > maxBytes {
		t.Fatalf("len(got) = %d > maxBytes %d\n%s", len(got), maxBytes, got)
	}
	for _, want := range []string{"HEADER_START:", "TAIL_CONCLUSION:", "[full output artifact: " + artifact + "]", "truncated"} {
		if !strings.Contains(got, want) {
			t.Errorf("bounded excerpt missing %q:\n%s", want, got)
		}
	}
}

func TestCompactionCycleTrackerEscalatesAtTwoCompactions(t *testing.T) {
	tracker := NewCompactionCycleTracker(0)
	now := time.Unix(1700000000, 0).UTC()

	// Polling while compacting=true stays on the first compaction count until compacting clears.
	if c, edge := tracker.ObserveSession("mac", "sess-272k", true, now); c != 1 || !edge {
		t.Fatalf("first ObserveSession = (%d, %v), want (1, true)", c, edge)
	}
	if c, edge := tracker.ObserveSession("mac", "sess-272k", true, now.Add(5*time.Second)); c != 1 || edge {
		t.Fatalf("repeat poll ObserveSession = (%d, %v), want (1, false)", c, edge)
	}
	if tracker.NeedsCheckpointHandoff("mac", "sess-272k") {
		t.Fatal("should not escalate after 1 compaction")
	}
	if advice := tracker.CheckpointHandoffAdvice("mac", "sess-272k"); advice != "" {
		t.Fatalf("unexpected advice after 1 compaction: %q", advice)
	}

	// Clearing compacting then entering a second compaction hits threshold=2.
	tracker.ObserveSession("mac", "sess-272k", false, now.Add(10*time.Second))
	if c, edge := tracker.ObserveSession("mac", "sess-272k", true, now.Add(20*time.Second)); c != 2 || !edge {
		t.Fatalf("second ObserveSession = (%d, %v), want (2, true)", c, edge)
	}
	if !tracker.NeedsCheckpointHandoff("mac", "sess-272k") {
		t.Fatal("expected checkpoint-handoff escalation at >= 2 compactions")
	}
	advice := tracker.CheckpointHandoffAdvice("mac", "sess-272k")
	if !strings.Contains(advice, "compacted 2 time(s)") || !strings.Contains(advice, "fresh worker session") {
		t.Fatalf("unexpected escalation advice: %q", advice)
	}
	if joined := AppendCheckpointHandoffAdvice("status", tracker, "mac", "sess-272k"); !strings.Contains(joined, "Compaction cycle escalation:") {
		t.Fatalf("AppendCheckpointHandoffAdvice did not append advice: %q", joined)
	}

	// Explicit RecordCompaction increments further, and Reset clears.
	if c := tracker.RecordCompaction("mac", "sess-272k", now.Add(30*time.Second)); c != 3 {
		t.Fatalf("RecordCompaction = %d, want 3", c)
	}
	tracker.Reset("mac", "sess-272k")
	if tracker.Count("mac", "sess-272k") != 0 || tracker.NeedsCheckpointHandoff("mac", "sess-272k") {
		t.Fatal("Reset did not clear compaction state")
	}
}
