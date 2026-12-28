package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	staleTestUser     = `{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`
	staleTestEnded    = `{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`
	staleTestToolCall = `{"type":"assistant","uuid":"a2","parentUuid":"u1","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1"}]}}`
	staleTestTrailer  = `{"type":"system","subtype":"stop_hook_summary"}` + "\n" + `{"type":"last-prompt"}` + "\n" + `{"type":"cost-state"}`
)

// The transcript's end: its last message line decides, Claude Code's bookkeeping lines after it and subagents' lines do
// not, and a tail cut in the middle of a line skips that line.
func TestTranscriptTurnOver(t *testing.T) {
	dir := t.TempDir()
	seq := 0
	write := func(body string) string {
		seq++
		p := filepath.Join(dir, fmt.Sprintf("%d.jsonl", seq))
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sidechain := `{"type":"user","isSidechain":true,"message":{"role":"user","content":"sub"}}`
	cases := []struct {
		name        string
		body        string
		over, known bool
	}{
		{"answer", staleTestUser + "\n" + staleTestEnded + "\n", true, true},
		{"answer then bookkeeping", staleTestUser + "\n" + staleTestEnded + "\n" + staleTestTrailer + "\n", true, true},
		{"answer then a subagent", staleTestEnded + "\n" + sidechain + "\n", true, true},
		{"tool call", staleTestUser + "\n" + staleTestToolCall + "\n", false, true},
		{"tool result", staleTestToolCall + "\n" + `{"type":"user","message":{"role":"user","content":[{"type":"tool_result"}]}}` + "\n", false, true},
		{"no newline at the end", staleTestUser + "\n" + staleTestEnded, true, true},
		{"nothing", staleTestTrailer + "\n", false, false},
	}
	for _, c := range cases {
		over, known := TranscriptTurnOver(write(c.body))
		if over != c.over || known != c.known {
			t.Errorf("%s: over %v known %v, want %v %v", c.name, over, known, c.over, c.known)
		}
	}
	if _, known := TranscriptTurnOver(filepath.Join(dir, "none.jsonl")); known {
		t.Error("a missing file is known")
	}
	// A tail that starts inside a huge line: that line is not read, the ones after it are.
	huge := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("x", TranscriptStaleTail) + `"}}`
	if over, known := TranscriptTurnOver(write(huge + "\n" + staleTestEnded + "\n")); !over || !known {
		t.Errorf("after a cut line: over %v known %v", over, known)
	}
}

func TestTranscriptTurnOverShortReadAt(t *testing.T) {
	// Simulate a file that shrank between Stat and ReadAt, leaving the last line without a trailing newline.
	// Without slicing buf[:n], trailing NUL bytes break json.Unmarshal on staleTestUser and fall back to staleTestEnded.
	body := []byte(staleTestEnded + "\n" + staleTestUser)
	over, known := TranscriptTurnOverAt(bytes.NewReader(body), int64(len(body)+32))
	if over || !known {
		t.Fatalf("short ReadAt with trailing user prompt: over=%v known=%v, want false true", over, known)
	}

	endedOnly := []byte(staleTestEnded)
	over, known = TranscriptTurnOverAt(bytes.NewReader(endedOnly), int64(len(endedOnly)+32))
	if !over || !known {
		t.Fatalf("short ReadAt with trailing ended answer: over=%v known=%v, want true true", over, known)
	}
}

type fakeClaudeSessionFileDeps struct {
	pid       int
	dirs      []string
	sameProc  bool
	status    string
	procStart string
	updatedAt int64
	parseOK   bool
}

func (d fakeClaudeSessionFileDeps) ProcessPID() int            { return d.pid }
func (d fakeClaudeSessionFileDeps) ClaudeConfigDirs() []string { return d.dirs }
func (d fakeClaudeSessionFileDeps) ParseSessionFile(string, os.FileInfo) (string, string, int64, bool) {
	return d.status, d.procStart, d.updatedAt, d.parseOK
}
func (d fakeClaudeSessionFileDeps) SameClaudeProcess(int, string) bool { return d.sameProc }

func TestClaudeSessionFileTurn(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir2, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(dir2, "sessions", "4242.json")
	if err := os.WriteFile(recordPath, []byte(`{"status":"idle"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	if _, _, ok := ClaudeSessionFileTurn(fakeClaudeSessionFileDeps{pid: 0, dirs: []string{dir2}}); ok {
		t.Fatal("pid 0 returned a record")
	}
	if _, _, ok := ClaudeSessionFileTurn(fakeClaudeSessionFileDeps{pid: 4242, dirs: []string{dir1}}); ok {
		t.Fatal("missing session file returned a record")
	}
	if _, _, ok := ClaudeSessionFileTurn(fakeClaudeSessionFileDeps{pid: 4242, dirs: []string{dir2}, status: "idle", parseOK: true, sameProc: false}); ok {
		t.Fatal("mismatched process start returned a record")
	}
	status, since, ok := ClaudeSessionFileTurn(fakeClaudeSessionFileDeps{
		pid: 4242, dirs: []string{dir1, dir2}, status: "idle", updatedAt: at.UnixMilli(), parseOK: true, sameProc: true,
	})
	if !ok || status != "idle" || !since.Equal(at) {
		t.Fatalf("got (%q, %v, %v), want (idle, %v, true)", status, since, ok, at)
	}
	// Oversized (>64KiB) session file is skipped.
	if err := os.WriteFile(recordPath, bytes.Repeat([]byte("a"), (64<<10)+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := ClaudeSessionFileTurn(fakeClaudeSessionFileDeps{pid: 4242, dirs: []string{dir2}, status: "idle", parseOK: true, sameProc: true}); ok {
		t.Fatal("oversized session file returned a record")
	}
}

func TestStaleTurnPredicatesAndProbeClassification(t *testing.T) {
	timing := DefaultStaleTurnTiming()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	if !StaleWorking(true, false, false, false, 0) || !StaleWorking(false, true, false, false, 0) {
		t.Fatal("expected busy or held input to be stale-working")
	}
	if StaleWorking(false, false, false, false, 0) || StaleWorking(true, false, true, false, 0) || StaleWorking(true, false, false, true, 0) || StaleWorking(true, false, false, false, 1) {
		t.Fatal("compacting, manual, empty, or task-holding process must not be stale-working")
	}

	if StaleCheckDue(true, timing.Quiet()-time.Nanosecond, now, time.Time{}, timing) {
		t.Fatal("quiet below threshold was considered due")
	}
	if StaleCheckDue(true, timing.Quiet(), now, now.Add(-timing.Recheck()+time.Nanosecond), timing) {
		t.Fatal("recheck throttle did not hold")
	}
	if !StaleCheckDue(true, timing.Quiet(), now, now.Add(-timing.Recheck()), timing) {
		t.Fatal("process at exact quiet and recheck boundary should be due")
	}

	if !ClaudeRuntimeRecordIdle("idle", now.Add(-timing.Quiet()), now, true, timing) || !ClaudeRuntimeRecordIdle("shell", now.Add(-timing.Quiet()), now, true, timing) {
		t.Fatal("idle/shell at quiet threshold should qualify")
	}
	if ClaudeRuntimeRecordIdle("busy", now.Add(-time.Hour), now, true, timing) || ClaudeRuntimeRecordIdle("idle", now.Add(-timing.Quiet()+time.Second), now, true, timing) || ClaudeRuntimeRecordIdle("idle", time.Time{}, now, true, timing) || ClaudeRuntimeRecordIdle("idle", now.Add(-time.Hour), now, false, timing) {
		t.Fatal("non-idle, fresh, zero, or missing runtime record qualified")
	}

	if !CanReconcileCodexTurn(true, false, true, false, true, false, false, 0, 0, false) {
		t.Fatal("eligible Codex turn rejected")
	}
	if CanReconcileCodexTurn(true, false, true, false, true, false, false, 1, 0, false) || CanReconcileCodexTurn(true, false, true, false, true, false, false, 0, 0, true) {
		t.Fatal("pending ask or held input must block Codex reconciliation")
	}

	if d := ClassifyCodexProbeOutcome(false, nil, time.Minute, timing); !d.Reconcile() || d.Recycle() || d.LogError() {
		t.Fatalf("idle probe decision: %+v", d)
	}
	if d := ClassifyCodexProbeOutcome(true, nil, time.Hour, timing); d.Reconcile() || d.Recycle() || d.LogError() {
		t.Fatalf("inProgress probe should take no action: %+v", d)
	}
	if d := ClassifyCodexProbeOutcome(false, context.DeadlineExceeded, timing.CodexTimeout()-time.Nanosecond, timing); d.Reconcile() || d.Recycle() || d.LogError() {
		t.Fatalf("deadline below hard timeout should take no action: %+v", d)
	}
	if d := ClassifyCodexProbeOutcome(false, context.DeadlineExceeded, timing.CodexTimeout(), timing); !d.Recycle() || d.Reconcile() || d.LogError() {
		t.Fatalf("deadline at hard timeout should recycle: %+v", d)
	}
	if d := ClassifyCodexProbeOutcome(false, errors.New("rpc failed"), time.Hour, timing); !d.LogError() || d.Reconcile() || d.Recycle() {
		t.Fatalf("other error should log: %+v", d)
	}
}

type fakeCodexThreadDeps struct {
	method string
	params any
	mu     sync.Mutex
	thread string
	turnID string
	reply  json.RawMessage
	err    error
}

func (d *fakeCodexThreadDeps) ConnLock()   { d.mu.Lock() }
func (d *fakeCodexThreadDeps) ConnUnlock() { d.mu.Unlock() }
func (d *fakeCodexThreadDeps) ThreadAndTurn() (string, string) {
	return d.thread, d.turnID
}
func (d *fakeCodexThreadDeps) Call(_ context.Context, method string, params any, out any) error {
	d.method, d.params = method, params
	if d.err != nil {
		return d.err
	}
	return json.Unmarshal(d.reply, out)
}

func TestCodexThreadInProgressReadsStatusWithoutHistory(t *testing.T) {
	for _, status := range []string{"active", "idle"} {
		t.Run(status, func(t *testing.T) {
			d := &fakeCodexThreadDeps{
				thread: "thread-1",
				turnID: "turn-1",
				reply:  json.RawMessage(`{"thread":{"id":"thread-1","status":{"type":"` + status + `"},"turns":[]}}`),
			}
			active, err := CodexThreadInProgress(d, context.Background())
			if err != nil || active != (status == "active") {
				t.Fatalf("active=%v err=%v", active, err)
			}
			raw, err := json.Marshal(d.params)
			if err != nil {
				t.Fatal(err)
			}
			var params map[string]any
			if err := json.Unmarshal(raw, &params); err != nil {
				t.Fatal(err)
			}
			if d.method != "thread/read" || params["threadId"] != d.thread || params["includeTurns"] != false {
				t.Fatalf("expected status-only thread/read, got %s %s", d.method, raw)
			}
		})
	}
}

func TestCodexThreadInProgressLegacyReplies(t *testing.T) {
	const testThread = "codex-stale-1"
	legacy := func(fields string) json.RawMessage {
		return json.RawMessage(`{"thread":{"id":"` + testThread + `",` + fields + `}}`)
	}
	for _, tc := range []struct {
		name      string
		reply     json.RawMessage
		reconcile bool
	}{
		{"completed", legacy(`"turns":[{"id":"turn-1","status":"completed"}]`), true},
		{"interrupted", legacy(`"turns":[{"id":"turn-1","status":"interrupted"}]`), true},
		{"failed", legacy(`"turns":[{"id":"turn-1","status":"failed"}]`), true},
		{"different turn", legacy(`"turns":[{"id":"old","status":"completed"}]`), false},
		{"still in progress", legacy(`"turns":[{"id":"turn-1","status":"inProgress"}]`), false},
		{"another turn in progress", legacy(`"turns":[{"id":"turn-1","status":"completed"},{"id":"next","status":"inProgress"}]`), false},
		{"unknown status", legacy(`"turns":[{"id":"turn-1","status":"completed"},{"id":"old","status":"unknown"}]`), false},
		{"empty turns", legacy(`"turns":[]`), false},
		{"null turns", legacy(`"turns":null`), false},
		{"missing turns", legacy(`"preview":"earlier text"`), false},
		{"null status", legacy(`"status":null,"turns":[{"id":"turn-1","status":"completed"}]`), false},
		{"empty status", legacy(`"status":{},"turns":[{"id":"turn-1","status":"completed"}]`), false},
		{"unknown thread status", legacy(`"status":{"type":"unknown"},"turns":[{"id":"turn-1","status":"completed"}]`), false},
		{"wrong ID", json.RawMessage(`{"thread":{"id":"wrong","turns":[{"id":"turn-1","status":"completed"}]}}`), false},
		{"empty object", json.RawMessage(`{}`), false},
		{"null result", json.RawMessage(`null`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inProgress, err := CodexThreadInProgress(&fakeCodexThreadDeps{
				thread: testThread,
				turnID: "turn-1",
				reply:  tc.reply,
			}, context.Background())
			reconciled := err == nil && !inProgress
			if reconciled != tc.reconcile {
				t.Fatalf("reconcile=%t, got inProgress=%t err=%v", tc.reconcile, inProgress, err)
			}
		})
	}
}

func TestCodexThreadInProgressRejectsUnsafeThreadReplies(t *testing.T) {
	const testThread = "codex-stale-1"
	for _, tc := range []struct {
		name   string
		reply  string
		wantIn bool
		wantEr bool
	}{
		{"empty reply", `{}`, false, true},
		{"null reply", `null`, false, true},
		{"mismatched thread", `{"thread":{"id":"other","status":{"type":"idle"},"turns":[]}}`, false, true},
		{"active thread with no active turns", `{"thread":{"id":"codex-stale-1","status":{"type":"active"},"turns":[]}}`, true, false},
		{"waiting for approval", `{"thread":{"id":"codex-stale-1","status":{"type":"active","activeFlags":["waitingOnApproval"]},"turns":[]}}`, true, false},
		{"waiting for input", `{"thread":{"id":"codex-stale-1","status":{"type":"active","activeFlags":["waitingOnUserInput"]},"turns":[]}}`, true, false},
		{"live turn despite idle thread status", `{"thread":{"id":"codex-stale-1","status":{"type":"idle"},"turns":[{"id":"turn-1","status":"inProgress"}]}}`, true, false},
		{"idle with activeFlags", `{"thread":{"id":"codex-stale-1","status":{"type":"idle","activeFlags":["waitingOnApproval"]},"turns":[]}}`, true, false},
		{"missing turn ID", `{"thread":{"id":"codex-stale-1","status":{"type":"idle"},"turns":[{"id":"","status":"completed"}]}}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inProgress, err := CodexThreadInProgress(&fakeCodexThreadDeps{
				thread: testThread,
				turnID: "turn-1",
				reply:  json.RawMessage(tc.reply),
			}, context.Background())
			if inProgress != tc.wantIn || (err != nil) != tc.wantEr {
				t.Fatalf("got inProgress=%v err=%v, want inProgress=%v wantErr=%v", inProgress, err, tc.wantIn, tc.wantEr)
			}
		})
	}
	if _, err := CodexThreadInProgress(&fakeCodexThreadDeps{thread: ""}, context.Background()); err == nil {
		t.Fatal("empty thread ID succeeded")
	}
}
