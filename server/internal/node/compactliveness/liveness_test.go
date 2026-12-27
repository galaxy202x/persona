package compactliveness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestTrackerDebouncesMissingRegistryEntry(t *testing.T) {
	tr := NewTracker(4)
	missing := NewObservation(false, false, false)
	for i := 1; i < 4; i++ {
		if tr.Observe(missing) {
			t.Fatalf("probe %d: one missing registry entry must not confirm the Agent gone", i)
		}
	}
	if !tr.Observe(missing) {
		t.Fatal("four consecutive empty probes with no evidence must confirm gone")
	}
}

func TestTrackerLiveEvidenceResets(t *testing.T) {
	tr := NewTracker(3)
	if tr.Observe(NewObservation(false, false, false)) {
		t.Fatal("first miss must not be gone")
	}
	if tr.Observe(NewObservation(false, false, true)) {
		t.Fatal("live TUI/rollout evidence must not be gone")
	}
	if tr.Observe(NewObservation(false, false, false)) || tr.Observe(NewObservation(false, false, false)) {
		t.Fatal("the missing streak must reset after live evidence")
	}
	if !tr.Observe(NewObservation(false, false, false)) {
		t.Fatal("three empty probes after the reset must confirm gone")
	}
}

func TestTrackerRegisteredKeepsAlive(t *testing.T) {
	tr := NewTracker(1)
	if tr.Observe(NewObservation(true, false, false)) {
		t.Fatal("a registered session is alive")
	}
}

func TestTrackerTerminalConfirmsImmediately(t *testing.T) {
	tr := NewTracker(4)
	if !tr.Observe(NewObservation(false, true, false)) {
		t.Fatal("a definite terminal-gone signal must confirm on the first probe")
	}
}

func TestTrackerDefaults(t *testing.T) {
	tr := NewTracker(0)
	if !tr.Observe(NewObservation(false, false, false)) {
		t.Fatal("a non-positive confirm count falls back to one")
	}
}

func TestTurnCollision(t *testing.T) {
	now := time.Now()
	fresh := now.Add(-10 * time.Second)
	stale := now.Add(-2 * time.Minute)
	window := 45 * time.Second
	for _, c := range []struct {
		name string
		f    TurnFacts
		want bool
	}{
		{"idle", NewTurnFacts(false, false, false), false},
		{"host busy", NewTurnFacts(true, false, false), true},
		{"screen turn working", NewTurnFacts(false, false, true), true},
		{"fresh rollout turn", NewTurnFacts(false, true, false), true},
		{"open but stale rollout turn", NewTurnFacts(false, false, false), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.f.Collision(); got != c.want {
				t.Fatalf("Collision = %v, want %v", got, c.want)
			}
		})
	}
	if !FreshOpenTurn(true, fresh, now, window) {
		t.Fatal("recent activity is fresh")
	}
	if FreshOpenTurn(true, stale, now, window) {
		t.Fatal("old activity is not fresh")
	}
	if FreshOpenTurn(false, fresh, now, window) {
		t.Fatal("a closed turn is not fresh")
	}
	if FreshOpenTurn(true, time.Time{}, now, window) {
		t.Fatal("zero activity time is not fresh")
	}
}

func TestClassify(t *testing.T) {
	if got := Classify(true, false); got != ClassHoldTurn {
		t.Fatalf("turn-active class = %v, want hold", got)
	}
	if got := Classify(false, true); got != ClassQuit {
		t.Fatalf("confirmed-quit class = %v, want quit", got)
	}
	if got := Classify(false, false); got != ClassOther {
		t.Fatalf("ordinary failure class = %v, want other", got)
	}
}

func TestDecidePlan(t *testing.T) {
	for _, c := range []struct {
		asked, compactable, busy, full bool
		want                           Plan
	}{
		{false, true, false, true, PlanNo},
		{true, true, false, false, PlanNo},
		{true, true, true, false, PlanNo},
		{true, false, false, true, PlanNo},
		{true, true, false, true, PlanThenSend},
		{true, true, true, true, PlanHold},
	} {
		if got := DecidePlan(c.asked, c.compactable, c.busy, c.full); got != c.want {
			t.Errorf("DecidePlan(%v,%v,%v,%v) = %v, want %v", c.asked, c.compactable, c.busy, c.full, got, c.want)
		}
	}
}

func scripted(reads ...Progress) func() Progress {
	i := 0
	return func() Progress {
		p := reads[min(i, len(reads)-1)]
		i++
		return p
	}
}

func TestWait(t *testing.T) {
	const poll, grace, deadline = time.Millisecond, 50 * time.Millisecond, 2 * time.Second
	busy := NewProgress(false, false, true, true, "")
	rest := NewProgress(false, false, false, true, "")
	done := NewProgress(true, false, false, true, "")
	for _, c := range []struct {
		name  string
		reads []Progress
		want  string
	}{
		{"compacted", []Progress{rest, busy, busy, NewProgress(true, true, true, true, ""), done}, ""},
		{"record as it rests", []Progress{busy, done}, ""},
		{"rests without a record", []Progress{busy, rest}, "finished /compact without compacting"},
		{"its error", []Progress{busy, NewProgress(false, false, false, true, "Error during compaction: prompt is too long")},
			"without compacting: Error during compaction: prompt is too long"},
		{"never begins", []Progress{rest}, "did not start compacting within"},
		{"codex written to, then its record", []Progress{rest, NewProgress(false, true, false, true, ""), NewProgress(false, true, false, true, ""), NewProgress(true, true, false, true, "")}, ""},
		{"refused at once", []Progress{NewProgress(false, false, false, true, "Error during compaction: Not enough messages to compact")},
			"did not compact: Error during compaction: Not enough messages"},
		{"stops", []Progress{busy, NewProgress(false, false, false, false, "")}, "stopped while compacting"},
		{"no record in time", []Progress{busy}, "no compaction record within"},
		{"written to, no record in time", []Progress{NewProgress(false, true, false, true, "")}, "no compaction record within"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := deadline
			if strings.Contains(c.name, "no record in time") {
				d = 30 * time.Millisecond
			}
			if strings.HasPrefix(c.name, "written to") {
				d = 3 * grace
			}
			err := Wait(context.Background(), scripted(c.reads...), poll, grace, d)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("failed: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestSince(t *testing.T) {
	dir := t.TempDir()
	write := func(name, before, after string) (string, int64) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(before+after), 0o600); err != nil {
			t.Fatal(err)
		}
		return p, int64(len(before))
	}
	old := `{"type":"system","subtype":"compact_boundary","content":"Conversation compacted"}` + "\n"
	user := `{"type":"user","message":{"role":"user","content":"<command-name>/compact</command-name>"}}` + "\n"
	for _, c := range []struct {
		name, before, after string
		compacted           bool
		reason              string
	}{
		{"claude", old, user + `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","preTokens":428111}}` + "\n", true, ""},
		{"codex item", "", `{"timestamp":"2026-11-19T10:00:00Z","type":"compacted","payload":{"message":""}}` + "\n", true, ""},
		{"codex event", "", `{"timestamp":"2026-11-19T10:00:00Z","type":"event_msg","payload":{"type":"context_compacted"}}` + "\n", true, ""},
		{"one from before only", old, user, false, ""},
		{"failed", old, user + `{"type":"user","message":{"content":"<local-command-stderr>Error during compaction: Error: prompt is too long</local-command-stderr>"}}` + "\n",
			false, "Error during compaction: Error: prompt is too long</local-command-stderr>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, off := write(strings.ReplaceAll(c.name, " ", "-")+".jsonl", c.before, c.after)
			compacted, grew, reason := Since(p, off)
			if !grew {
				t.Fatal("nothing read as written after the offset")
			}
			if compacted != c.compacted || !strings.HasPrefix(reason, strings.SplitN(c.reason, "<", 2)[0]) || (c.reason == "") != (reason == "") {
				t.Fatalf("Since = %v, %q", compacted, reason)
			}
		})
	}
	if compacted, grew, reason := Since(filepath.Join(dir, "none"), 0); compacted || grew || reason != "" {
		t.Fatal("a missing transcript")
	}
	p, off := write("quiet.jsonl", old, "")
	if compacted, grew, _ := Since(p, off); compacted || grew {
		t.Fatal("nothing written after the offset")
	}
}

func TestShrank(t *testing.T) {
	if !Shrank(428111, 60000) || Shrank(428111, 400000) || Shrank(0, 1000) || Shrank(428111, 0) {
		t.Fatal("Shrank")
	}
}

func TestWaitNilProbeNonPositivePollClipLineAndNilTracker(t *testing.T) {
	if err := Wait(context.Background(), nil, time.Millisecond, 10*time.Millisecond, 50*time.Millisecond); err == nil {
		t.Fatal("Wait(nil probe) must return an error instead of succeeding or panicking")
	}
	// Non-positive poll must not panic in time.NewTicker.
	if err := Wait(context.Background(), func() Progress {
		return NewProgress(true, true, false, true, "")
	}, 0, 10*time.Millisecond, 50*time.Millisecond); err != nil {
		t.Fatalf("Wait(poll=0) = %v, want nil", err)
	}
	if err := Wait(context.Background(), func() Progress {
		return NewProgress(true, true, false, true, "")
	}, -time.Second, 10*time.Millisecond, 50*time.Millisecond); err != nil {
		t.Fatalf("Wait(poll<0) = %v, want nil", err)
	}

	// Negative or zero ClipLine limit must not panic and must return "".
	if got := ClipLine("hello world", -3); got != "" {
		t.Fatalf("ClipLine(-3) = %q, want empty", got)
	}
	if got := ClipLine("hello world", 0); got != "" {
		t.Fatalf("ClipLine(0) = %q, want empty", got)
	}

	// Nil Tracker must not panic.
	var nilTr *Tracker
	if !nilTr.Observe(NewObservation(false, true, false)) {
		t.Fatal("nil Tracker must still confirm terminal observation")
	}
	if nilTr.Observe(NewObservation(true, false, false)) {
		t.Fatal("nil Tracker must keep registered session alive")
	}

	// Negative offset in Since clamps to 0 instead of failing Seek.
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"compacted"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	compacted, grew, _ := Since(p, -5)
	if !compacted || !grew {
		t.Fatalf("Since(off=-5) = (%v, %v), want (true, true)", compacted, grew)
	}
}

func TestRapidClipLineAndTrackerDebounce(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		n := rapid.IntRange(-5, 30).Draw(rt, "n")
		got := ClipLine(s, n)
		if n <= 0 {
			if got != "" {
				rt.Fatalf("ClipLine(%q, %d) = %q, want empty", s, n, got)
			}
			return
		}
		if len([]rune(got)) > n+1 {
			rt.Fatalf("ClipLine(%q, %d) exceeded limit+ellipsis: %q", s, n, got)
		}
	})
	rapid.Check(t, func(rt *rapid.T) {
		confirm := rapid.IntRange(-2, 8).Draw(rt, "confirm")
		tr := NewTracker(confirm)
		wantConfirm := max(1, confirm)
		streak := 0
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			reg := rapid.Bool().Draw(rt, "reg")
			term := rapid.Bool().Draw(rt, "term")
			ev := rapid.Bool().Draw(rt, "ev")
			got := tr.Observe(NewObservation(reg, term, ev))
			if term {
				if !got {
					rt.Fatal("terminal must confirm immediately")
				}
				continue
			}
			if reg || ev {
				streak = 0
				if got {
					rt.Fatal("registered/evidence must not confirm gone")
				}
			} else {
				streak++
				if got != (streak >= wantConfirm) {
					rt.Fatalf("streak=%d wantConfirm=%d got=%v", streak, wantConfirm, got)
				}
			}
		}
	})
}
