//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// scriptCodexQueue wires a fake app-server's queue protocol to an in-memory list. The list is
// mutated only through the scripted delete/add handlers so the test can observe the wire calls.
type scriptCodexQueue struct {
	mu      sync.Mutex
	entries []map[string]any
	deleted []string
	added   []map[string]any
	steers  []map[string]any
	starts  []map[string]any

	// steerFail/deleteFail make the matching call fail without mutating the queue.
	steerFail  string
	deleteFail string
	// deleteMutateFail removes the row but returns an error (lost reply).
	deleteMutateFail bool
}

func newScriptCodexQueue(texts ...string) *scriptCodexQueue {
	q := &scriptCodexQueue{}
	q.seed(texts...)
	return q
}

func (q *scriptCodexQueue) seed(texts ...string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.entries = nil
	for i, text := range texts {
		q.entries = append(q.entries, map[string]any{
			"id":                  queueID(i),
			"clientUserMessageId": "client-" + queueID(i),
			"input":               []map[string]any{{"type": "text", "text": text}},
		})
	}
}

// seedInputs replaces the queue with entries carrying the exact raw input items.
func (q *scriptCodexQueue) seedInputs(entries ...map[string]any) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.entries = append([]map[string]any(nil), entries...)
}

func queueID(i int) string { return "q" + string(rune('a'+i)) }

func toAnySlice(in []map[string]any) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func (q *scriptCodexQueue) install(f *fakeAppServer, thread string) {
	f.onCall = func(method string, params json.RawMessage) (any, *codexError, bool) {
		q.mu.Lock()
		defer q.mu.Unlock()
		switch method {
		case "thread/queue/list":
			return map[string]any{"data": q.entries}, nil, true
		case "thread/queue/delete":
			var p struct {
				QueuedSubmissionID string `json:"queuedSubmissionId"`
			}
			_ = json.Unmarshal(params, &p)
			if q.deleteFail != "" {
				return nil, &codexError{Code: -32000, Message: q.deleteFail}, true
			}
			for i, e := range q.entries {
				if e["id"] == p.QueuedSubmissionID {
					q.entries = append(q.entries[:i], q.entries[i+1:]...)
					break
				}
			}
			if q.deleteMutateFail {
				return nil, &codexError{Code: -32000, Message: "connection closed after delete"}, true
			}
			q.deleted = append(q.deleted, p.QueuedSubmissionID)
			return map[string]any{"deleted": true}, nil, true
		case "thread/queue/add":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			q.added = append(q.added, p)
			id := "qnew" + string(rune('a'+len(q.added)))
			q.entries = append(q.entries, map[string]any{"id": id, "input": p["input"]})
			return map[string]any{"queuedSubmission": map[string]any{"id": id}}, nil, true
		case "turn/steer":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			q.steers = append(q.steers, p)
			if q.steerFail != "" {
				return nil, &codexError{Code: -32000, Message: q.steerFail}, true
			}
			return map[string]any{"turnId": "turn-1"}, nil, true
		case "thread/queue/start":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			q.starts = append(q.starts, p)
			return map[string]any{"turn": map[string]any{"id": "turn-2", "status": "inProgress"}}, nil, true
		case "thread/read":
			return map[string]any{"thread": map[string]any{
				"id":    thread,
				"turns": []map[string]any{{"id": "turn-old", "status": "interrupted"}},
			}}, nil, true
		}
		return nil, nil, false
	}
}

func (q *scriptCodexQueue) snapshot() (entries []map[string]any, deleted []string, added, steers, starts []map[string]any) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.entries, q.deleted, q.added, q.steers, q.starts
}

func newAssistantCodexQueueProc(t *testing.T, texts ...string) (*Node, *assistantProc, *codexConn, *fakeAppServer, *scriptCodexQueue) {
	t.Helper()
	n := codexTestNode(t)
	p, c, f := newFakeCodex(t, n, t.TempDir())
	p.id = testThread
	c.mu.Lock()
	c.threadID = testThread
	c.mu.Unlock()
	n.processes.Register(testThread, "", p)
	n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd, OriginKnown: true})
	q := newScriptCodexQueue(texts...)
	q.install(f, testThread)
	return n, p, c, f, q
}

func codexAssistantRow(t *testing.T, n *Node) proto.Session {
	t.Helper()
	for _, s := range n.assistantSessions() {
		if s.SessionID == testThread {
			return s
		}
	}
	t.Fatal("codex assistant session missing from list")
	return proto.Session{}
}

func TestAssistantCodexQueuePreservesConversationControls(t *testing.T) {
	n, p, _, _, _ := newAssistantCodexQueueProc(t)
	for _, status := range []string{proto.StatusDone, proto.StatusWorking, proto.StatusDone} {
		p.mu.Lock()
		p.busy = status == proto.StatusWorking
		p.mu.Unlock()
		row := codexAssistantRow(t, n)
		if row.Status != status {
			t.Fatalf("status = %q, want %q", row.Status, status)
		}
		c := row.Capabilities
		if c == nil || !c.Read || !c.Send || !c.Interrupt || !c.Approve || c.Terminal {
			t.Errorf("%s: lost headless conversation controls: %+v", status, c)
		}
		if c == nil || c.QueueEdit == nil || !*c.QueueEdit || c.QueueSendNow == nil || !*c.QueueSendNow {
			t.Errorf("%s: missing queue controls: %+v", status, c)
		}
	}
}

// Enqueueing through deliver with an explicit queue projects the user's words (context block stripped)
// and advertises edit/send-now capabilities immediately (#40262).
func TestAssistantCodexQueueProjectionAfterEnqueue(t *testing.T) {
	n, p, c, _, q := newAssistantCodexQueueProc(t)
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	ctx := withRuntimeInterject(context.Background(), false)
	if err := c.deliver(ctx, "<persona-context>\nsnapshot words\n</persona-context>", "please do the thing", nil); err != nil {
		t.Fatal(err)
	}
	if reqs := q.steers; len(reqs) != 0 {
		t.Fatalf("explicit queue must not steer: %d", len(reqs))
	}
	row := codexAssistantRow(t, n)
	if got := row.Queued; len(got) != 1 || got[0] != "please do the thing" {
		t.Fatalf("Queued = %#v, want only the user words", got)
	}
	if row.Capabilities == nil || row.Capabilities.QueueEdit == nil || !*row.Capabilities.QueueEdit ||
		row.Capabilities.QueueSendNow == nil || !*row.Capabilities.QueueSendNow {
		t.Fatalf("queue capabilities not advertised: %+v", row.Capabilities)
	}
	_ = p
}

// Send now while a turn runs steers the unique matching entry with its full text and deletes it;
// the projection cache is refreshed to empty.
func TestAssistantCodexSendNowSteersAndClears(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t, "first follow-up")
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, []string{"first follow-up"}, time.Now())

	if err := n.assistantSendNow(context.Background(), testThread); err != nil {
		t.Fatal(err)
	}
	_, deleted, _, steers, _ := q.snapshot()
	if len(steers) != 1 {
		t.Fatalf("steers = %d, want 1", len(steers))
	}
	if steers[0]["expectedTurnId"] != "turn-1" || steers[0]["threadId"] != testThread {
		t.Fatalf("steer params = %+v", steers[0])
	}
	input, _ := steers[0]["input"].([]any)
	first, _ := input[0].(map[string]any)
	if first["text"] != "first follow-up" {
		t.Fatalf("steer text = %v", first["text"])
	}
	if len(deleted) != 1 || deleted[0] != "qa" {
		t.Fatalf("deleted = %v, want [qa]", deleted)
	}
	row := codexAssistantRow(t, n)
	if len(row.Queued) != 0 {
		t.Fatalf("queue still projected after send-now: %#v", row.Queued)
	}
}

// An empty wire queue is a refusal, never a steer.
func TestAssistantCodexSendNowEmptyRefusal(t *testing.T) {
	n, _, c, _, _ := newAssistantCodexQueueProc(t)
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, nil, time.Now())
	// The default script holds zero entries already; list returns [].
	if err := n.assistantSendNow(context.Background(), testThread); refusalCode(err) != "nothing_queued" {
		t.Fatalf("empty send-now = %v, want nothing_queued", err)
	}
}

// On a paused/interrupted thread with no live turn, send-now starts the stored submission by id.
func TestAssistantCodexSendNowStartsPausedQueue(t *testing.T) {
	n, p, c, _, q := newAssistantCodexQueueProc(t, "waiting after interrupt")
	c.mu.Lock()
	c.turnID = ""
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, []string{"waiting after interrupt"}, time.Now())

	if err := n.assistantSendNow(context.Background(), testThread); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, starts := q.snapshot()
	if len(starts) != 1 || starts[0]["queuedSubmissionId"] != "qa" {
		t.Fatalf("starts = %+v, want qa", starts)
	}
	p.mu.Lock()
	busy := p.busy
	p.mu.Unlock()
	if !busy {
		t.Fatal("paused start must mark the proc busy")
	}
	c.mu.Lock()
	turn := c.turnID
	c.mu.Unlock()
	if turn != "turn-2" {
		t.Fatalf("conn turnID = %q, want turn-2", turn)
	}
}

// The synthetic mixed submission keeps its text, image reference and video/file
// reference as one ordered input list. Send now must steer that exact list, never
// rebuild text from the caption or read the referenced path (#44285).
func TestAssistantCodexSendNowSteersMixedInputs(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t)
	wantInputs := []map[string]any{
		{"type": "text", "text": "look at this", "text_elements": []any{}},
		{"type": "localImage", "path": "/synthetic/queued-shot.png"},
		{"type": "text", "text": "video reference: /synthetic/clip.mp4"},
	}
	q.seedInputs(map[string]any{
		"id":                  "qa",
		"clientUserMessageId": "client-qa",
		"input":               wantInputs,
	})
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, []string{"look at this\nvideo reference: /synthetic/clip.mp4"}, time.Now())

	if err := n.assistantSendNow(context.Background(), testThread); err != nil {
		t.Fatal(err)
	}
	_, deleted, _, steers, _ := q.snapshot()
	if len(steers) != 1 {
		t.Fatalf("steers = %d, want 1", len(steers))
	}
	gotInputs, _ := steers[0]["input"].([]any)
	if !reflect.DeepEqual(gotInputs, toAnySlice(wantInputs)) {
		t.Fatalf("steer input = %#v, want original items %#v", gotInputs, wantInputs)
	}
	if steers[0]["clientUserMessageId"] != "client-qa" {
		t.Fatalf("steer client id = %v, want client-qa", steers[0]["clientUserMessageId"])
	}
	if len(deleted) != 1 || deleted[0] != "qa" {
		t.Fatalf("deleted = %v, want [qa]", deleted)
	}
}

// Consecutive interruptions each carry their own image and caption; both entries
// steer in order and are removed once, and a repeated click finds nothing left.
func TestAssistantCodexSendNowConsecutiveMixedInputs(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t)
	first := []map[string]any{
		{"type": "text", "text": "first caption"},
		{"type": "localImage", "path": "/synthetic/first.png"},
	}
	second := []map[string]any{
		{"type": "text", "text": "second caption"},
		{"type": "localImage", "path": "/synthetic/second.png"},
	}
	q.seedInputs(
		map[string]any{"id": "qa", "input": first},
		map[string]any{"id": "qb", "input": second},
	)
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, []string{"first caption", "second caption"}, time.Now())

	if err := n.assistantSendNow(context.Background(), testThread); err != nil {
		t.Fatalf("first send now: %v", err)
	}
	if err := n.assistantSendNow(context.Background(), testThread); err != nil {
		t.Fatalf("second send now: %v", err)
	}
	_, deleted, _, steers, _ := q.snapshot()
	if len(steers) != 2 {
		t.Fatalf("steers = %d, want 2", len(steers))
	}
	for i, want := range [][]map[string]any{first, second} {
		got, _ := steers[i]["input"].([]any)
		if !reflect.DeepEqual(got, toAnySlice(want)) {
			t.Fatalf("steer[%d] input = %#v, want %#v", i, got, want)
		}
	}
	if !reflect.DeepEqual(deleted, []string{"qa", "qb"}) {
		t.Fatalf("deleted = %v, want [qa qb]", deleted)
	}

	// A repeated click after both entries are gone must not steer again.
	if err := n.assistantSendNow(context.Background(), testThread); refusalCode(err) != "nothing_queued" {
		t.Fatalf("repeat click = %v, want nothing_queued", err)
	}
	if _, _, _, steersAfter, _ := q.snapshot(); len(steersAfter) != 2 {
		t.Fatalf("repeat click steered again: %d", len(steersAfter))
	}
}

// An item Send now cannot forward keeps the whole submission queued: no steer,
// no delete, and the stable localized code names no raw type or content.
func TestAssistantCodexSendNowUnsupportedInputKeepsQueue(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t)
	q.seedInputs(map[string]any{
		"id": "qa",
		"input": []map[string]any{
			{"type": "text", "text": "caption"},
			{"type": "audio", "path": "/synthetic/voice.wav"},
		},
	})
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, []string{"caption"}, time.Now())

	err := n.assistantSendNow(context.Background(), testThread)
	if refusalCode(err) != "send_now_input_unsupported" {
		t.Fatalf("unsupported input = %v, want send_now_input_unsupported", err)
	}
	msg := err.Error()
	for _, leaked := range []string{"audio", "voice.wav", "caption", "/synthetic"} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("refusal leaks %q: %q", leaked, msg)
		}
	}
	entries, deleted, _, steers, _ := q.snapshot()
	if len(steers) != 0 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
		t.Fatalf("queue mutated after refusal: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
	}
}

// A refused steer must not delete the entry; a failed delete reports doubt and
// leaves the entry for the owner to reconcile.
func TestAssistantCodexSendNowFailuresPreserveQueue(t *testing.T) {
	t.Run("steer refused", func(t *testing.T) {
		n, _, c, _, q := newAssistantCodexQueueProc(t, "caption")
		c.mu.Lock()
		c.turnID = "turn-1"
		c.mu.Unlock()
		q.steerFail = "turn has no active turn"
		n.codexQueues.Remember(testThread, []string{"caption"}, time.Now())

		if err := n.assistantSendNow(context.Background(), testThread); err == nil {
			t.Fatal("steer failure must be returned")
		}
		entries, deleted, _, steers, _ := q.snapshot()
		if len(steers) != 1 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
			t.Fatalf("steer failure mutated queue: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
	})

	t.Run("delete uncertain then retry only removes", func(t *testing.T) {
		n, _, c, _, q := newAssistantCodexQueueProc(t)
		q.seedInputs(map[string]any{
			"id":                  "qa",
			"clientUserMessageId": "client-qa",
			"input": []map[string]any{
				{"type": "text", "text": "caption"},
				{"type": "localImage", "path": "/synthetic/shot.png"},
			},
		})
		c.mu.Lock()
		c.turnID = "turn-1"
		c.mu.Unlock()
		q.deleteFail = "connection closed"
		n.codexQueues.Remember(testThread, []string{"caption"}, time.Now())

		err := n.assistantSendNow(context.Background(), testThread)
		if refusalCode(err) != "send_now_in_doubt" {
			t.Fatalf("delete failure = %v, want send_now_in_doubt", err)
		}
		var doubt struct {
			Delivered string `json:"delivered"`
		}
		if rpcErr, ok := err.(*rpc.Error); !ok || json.Unmarshal(rpcErr.Data, &doubt) != nil || doubt.Delivered != "unknown" {
			t.Fatalf("in-doubt envelope must carry delivered=unknown, got %v", err)
		}
		entries, deleted, _, steers, _ := q.snapshot()
		if len(steers) != 1 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
			t.Fatalf("uncertain delete must preserve entry: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
		c.mu.Lock()
		storedDoubt := c.sendNowDoubt
		c.mu.Unlock()
		if storedDoubt == nil || storedDoubt.submissionID != "qa" || storedDoubt.clientMsgID != "client-qa" {
			t.Fatalf("in-doubt identity not retained: %+v", storedDoubt)
		}

		// Connection restored: retry must not steer the same message again; it
		// only completes the deletion and clears the doubt.
		q.deleteFail = ""
		if err := n.assistantSendNow(context.Background(), testThread); err != nil {
			t.Fatalf("retry after restored delete: %v", err)
		}
		entries, deleted, _, steers, _ = q.snapshot()
		if len(steers) != 1 {
			t.Fatalf("retry steered again: %d steers", len(steers))
		}
		if !reflect.DeepEqual(deleted, []string{"qa"}) || len(entries) != 0 {
			t.Fatalf("retry should delete qa once: deleted=%v entries=%#v", deleted, entries)
		}
		c.mu.Lock()
		cleared := c.sendNowDoubt
		c.mu.Unlock()
		if cleared != nil {
			t.Fatalf("doubt not cleared after confirmed removal: %+v", cleared)
		}
	})

	t.Run("delete landed but reply lost", func(t *testing.T) {
		n, _, c, _, q := newAssistantCodexQueueProc(t, "caption")
		c.mu.Lock()
		c.turnID = "turn-1"
		c.mu.Unlock()
		q.deleteMutateFail = true
		n.codexQueues.Remember(testThread, []string{"caption"}, time.Now())

		if err := n.assistantSendNow(context.Background(), testThread); refusalCode(err) != "send_now_in_doubt" {
			t.Fatalf("lost delete reply = %v, want send_now_in_doubt", err)
		}
		entries, _, _, steers, _ := q.snapshot()
		if len(steers) != 1 || len(entries) != 0 {
			t.Fatalf("delete handler should have removed the row: entries=%#v steers=%v", entries, steers)
		}

		// Retry lists first, finds the row gone, and must not steer or delete again.
		q.deleteMutateFail = false
		if err := n.assistantSendNow(context.Background(), testThread); err != nil {
			t.Fatalf("retry after landed delete: %v", err)
		}
		entries, deleted, _, steers, _ := q.snapshot()
		if len(steers) != 1 || len(deleted) != 0 || len(entries) != 0 {
			t.Fatalf("retry must only verify: steers=%v deleted=%v entries=%#v", steers, deleted, entries)
		}
	})
}

// Several identical captions cannot be told apart; Send now must refuse before
// steering so the wrong submission is never delivered.
func TestAssistantCodexSendNowAmbiguousMatchPreservesQueue(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t)
	q.seedInputs(
		map[string]any{"id": "qa", "input": []map[string]any{{"type": "text", "text": "same"}, {"type": "localImage", "path": "/synthetic/a.png"}}},
		map[string]any{"id": "qb", "input": []map[string]any{{"type": "text", "text": "same"}, {"type": "localImage", "path": "/synthetic/b.png"}}},
	)
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, []string{"same"}, time.Now())

	if err := n.assistantSendNow(context.Background(), testThread); refusalCode(err) != "send_now_unrecognized" {
		t.Fatalf("ambiguous match = %v, want send_now_unrecognized", err)
	}
	entries, deleted, _, steers, _ := q.snapshot()
	if len(steers) != 0 || len(deleted) != 0 || len(entries) != 2 {
		t.Fatalf("ambiguity mutated queue: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
	}
}

// On a paused thread the stored submission starts by id, so mixed inputs stay intact.
func TestAssistantCodexSendNowStartsMixedPausedQueue(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t)
	q.seedInputs(map[string]any{
		"id": "qa",
		"input": []map[string]any{
			{"type": "text", "text": "waiting after interrupt"},
			{"type": "localImage", "path": "/synthetic/paused.png"},
		},
	})
	c.mu.Lock()
	c.turnID = ""
	c.mu.Unlock()
	n.codexQueues.Remember(testThread, []string{"waiting after interrupt"}, time.Now())

	if err := n.assistantSendNow(context.Background(), testThread); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, starts := q.snapshot()
	if len(starts) != 1 || starts[0]["queuedSubmissionId"] != "qa" {
		t.Fatalf("starts = %+v, want qa", starts)
	}
}

// Edit keeps the same answer contract as Claude: the pre-edit queue with display texts, and only
// the omitted entry is deleted.
func TestAssistantCodexEditQueueDelete(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProc(t, "a", "b", "c")
	answer, err := n.assistantEditQueue(context.Background(), testThread, []int{0, 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Queue) != 3 || answer.Queue[1] != "b" {
		t.Fatalf("answer queue = %#v", answer.Queue)
	}
	_, deleted, added, _, _ := q.snapshot()
	if len(deleted) != 1 || deleted[0] != "qb" {
		t.Fatalf("deleted = %v, want only qb", deleted)
	}
	if len(added) != 0 {
		t.Fatalf("delete-only edit must not re-add: %d", len(added))
	}
}

// Reorder deletes the moved suffix and re-adds the kept entries in order with fresh client ids
// and the original inputs.
func TestAssistantCodexEditQueueReorder(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProc(t, "a", "b", "c")
	answer, err := n.assistantEditQueue(context.Background(), testThread, []int{1, 0}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Queue) != 3 {
		t.Fatalf("answer queue = %#v", answer.Queue)
	}
	_, deleted, added, _, _ := q.snapshot()
	if len(deleted) != 3 {
		t.Fatalf("reorder must delete the whole suffix (all three): %v", deleted)
	}
	if len(added) != 2 {
		t.Fatalf("re-added = %d, want 2", len(added))
	}
	for i, want := range []string{"b", "a"} {
		input, _ := added[i]["input"].([]any)
		first, _ := input[0].(map[string]any)
		if first["text"] != want {
			t.Fatalf("re-added[%d] text = %v, want %s", i, first["text"], want)
		}
		if added[i]["clientUserMessageId"] == "" || added[i]["clientUserMessageId"] == "client-q"+string(rune('a'+i)) {
			t.Fatalf("re-added[%d] must carry a fresh client id: %+v", i, added[i])
		}
	}
}

func TestAssistantCodexEditQueueRejectsBadIndexes(t *testing.T) {
	n, _, _, _, _ := newAssistantCodexQueueProc(t, "a", "b", "c")
	if _, err := n.assistantEditQueue(context.Background(), testThread, []int{5}, nil); refusalCode(err) != "queue_changed" {
		t.Fatalf("out-of-range = %v, want queue_changed", err)
	}
	if _, err := n.assistantEditQueue(context.Background(), testThread, []int{0, 0}, nil); refusalCode(err) != "queue_changed" {
		t.Fatalf("duplicate index = %v, want queue_changed", err)
	}
	if _, err := n.assistantEditQueue(context.Background(), testThread, nil, nil); err != nil {
		t.Fatalf("keep nothing deletes all without refusal: %v", err)
	}
}

func waitAssistantCodexCond(t *testing.T, label string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", label)
		case <-tick.C:
		}
	}
}

// thread/queue/changed refreshes the projected cache from the wire.
func TestAssistantCodexQueueChangedNotificationRefreshes(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t)
	n.codexQueues.Remember(testThread, nil, time.Now())
	q.mu.Lock()
	q.entries = []map[string]any{{"id": "qz", "input": []map[string]any{{"type": "text", "text": "arrived out of band"}}}}
	q.mu.Unlock()
	c.notification("thread/queue/changed", json.RawMessage(`{"threadId":"`+testThread+`"}`))
	waitAssistantCodexCond(t, "queue cache refresh", func() bool {
		texts, _ := n.codexCachedQueue(testThread)
		return len(texts) == 1 && texts[0] == "arrived out of band"
	})
	row := codexAssistantRow(t, n)
	if len(row.Queued) != 1 || row.Queued[0] != "arrived out of band" {
		t.Fatalf("projected queue after notification = %#v", row.Queued)
	}
}

// Concurrent send-now/edit/list access must be race-free and serialized by the per-session write lock.
func TestAssistantCodexQueueConcurrentAccess(t *testing.T) {
	n, _, c, _, _ := newAssistantCodexQueueProc(t, "a", "b", "c")
	c.mu.Lock()
	c.turnID = "turn-1"
	c.mu.Unlock()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(3)
		go func() { defer wg.Done(); _ = n.assistantSessions() }()
		go func() { defer wg.Done(); _ = n.assistantSendNow(context.Background(), testThread) }()
		go func() {
			defer wg.Done()
			_, _ = n.assistantEditQueue(context.Background(), testThread, []int{0}, nil)
		}()
	}
	wg.Wait()
}
