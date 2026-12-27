package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type zhWriter struct{ *httptest.ResponseRecorder }

func (zhWriter) Lang() i18n.Lang { return i18n.ZhHans }

// wantQueueChanged fails unless err reaches a Chinese client as queue_changed, in its language.
func wantQueueChanged(t *testing.T, err error) {
	t.Helper()
	var refused *rpc.Error
	if !errors.As(err, &refused) {
		t.Fatalf("edit = %v, want a refusal", err)
	}
	rec := httptest.NewRecorder()
	apierr.Call(zhWriter{rec}, err)
	var body struct{ Code, Error string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	const words = "排队消息在此期间已有变化，因此没有进行任何更改。请查看最新的排队消息后再试。" // i18n-ignore
	if rec.Code != http.StatusConflict || body.Code != "queue_changed" || body.Error != words {
		t.Fatalf("a Chinese client hears %d %+v", rec.Code, body)
	}
}

// expectedQueue is a conversation's queue whose lock the test sees held.
type expectedQueue struct {
	W122QueueDeps
	queue  []W122QueueItem
	held   int
	arrive func() // a message that gets in just before the edit takes the lock
	sent   []string
	codex  []string
}

func (q *expectedQueue) W122WritesTake(string) func() {
	if q.arrive != nil {
		q.arrive()
		q.arrive = nil
	}
	q.held++
	return func() { q.held-- }
}
func (q *expectedQueue) W122LifeTake(string) func()                  { return func() {} }
func (q *expectedQueue) W122QueueProc(string) (W122QueueProc, error) { return expectedProc{q: q}, nil }
func (q *expectedQueue) W122NotifySessions()                         {}
func (q *expectedQueue) W122Refusal(code, message string) error {
	return queueRefusal(code, message, nil)
}
func (q *expectedQueue) W122WriteAgain(_ context.Context, _ any, item W122QueueItem) error {
	q.queue = append(q.queue, item)
	return nil
}
func (q *expectedQueue) W122CodexEdit(_ context.Context, _ any, _ []int, expected []string) (proto.QueueEdit, error) {
	q.codex = expected
	return proto.QueueEdit{}, nil
}

type expectedProc struct {
	W122QueueProc
	q *expectedQueue
}

func (p expectedProc) Raw() any { return nil }
func (p expectedProc) Agent() string {
	if p.q.codex != nil {
		return "codex"
	}
	return "claude"
}
func (p expectedProc) Queued() []W122QueueItem { return slices.Clone(p.q.queue) }
func (p expectedProc) Cancel(_ context.Context, id string) (bool, error) {
	if p.q.held != 1 {
		return false, errors.New("cancelled without the lock")
	}
	n := len(p.q.queue)
	p.q.queue = slices.DeleteFunc(p.q.queue, func(w W122QueueItem) bool { return w.ID() == id })
	return len(p.q.queue) < n, nil
}

func (q *expectedQueue) ids() (ids []string) {
	for _, w := range q.queue {
		ids = append(ids, w.ID())
	}
	return ids
}

// A message that arrives while Delete is on its way stays: the edit is refused with nothing changed, and one made on
// the new queue takes out only its target.
func TestQueueEditRefusesAnotherQueueThanExpected(t *testing.T) {
	item := func(id, text string) W122QueueItem { return NewW122QueueItem(id, text, nil, false, nil) }
	q := &expectedQueue{queue: []W122QueueItem{item("1", "A")}}
	q.arrive = func() { q.queue = append(q.queue, item("2", "B")) }
	_, err := W122QueueEdit(q, t.Context(), "s", []int{}, []string{"A"})
	if wantQueueChanged(t, err); !slices.Equal(q.ids(), []string{"1", "2"}) {
		t.Fatalf("queue %q; want both kept", q.ids())
	}
	if edit, err := W122QueueEdit(q, t.Context(), "s", []int{1}, []string{"A", "B"}); err != nil || !slices.Equal(edit.Queue, []string{"A", "B"}) || !slices.Equal(q.ids(), []string{"2"}) {
		t.Fatalf("edit = %+v, %v, queue %q; want only B kept", edit, err, q.ids())
	}
	_, err = W122QueueEdit(q, t.Context(), "s", []int{}, []string{}) // an empty expected queue is one too
	wantQueueChanged(t, err)
	if _, err := W122QueueEdit(q, t.Context(), "s", []int{}, nil); err != nil || len(q.queue) != 0 {
		t.Fatalf("an app that names no queue = %v, queue %q; want it emptied as before", err, q.ids())
	}
}

// The Codex queue is checked against the same read its deletions come from.
func TestCodexQueueEditRefusesAnotherQueueThanExpected(t *testing.T) {
	q := &expectedQueue{codex: []string{"A"}}
	if _, err := W122QueueEdit(q, t.Context(), "s", nil, []string{"B"}); err != nil || !slices.Equal(q.codex, []string{"B"}) {
		t.Fatalf("codex got %q, %v", q.codex, err)
	}
	var methods []string
	call := func(_ context.Context, method string, _ json.RawMessage, out any) error {
		methods = append(methods, method)
		return json.Unmarshal([]byte(`{"data":[{"id":"1","input":[{"type":"text","text":"A"}]},{"id":"2","input":[{"type":"text","text":"B"}]}]}`), out)
	}
	_, err := CodexEditQueue(t.Context(), call, nil, "thread", []int{1}, []string{"B"}, func() string { return "" })
	if wantQueueChanged(t, err); len(methods) != 1 {
		t.Fatalf("calls %q; want the read only", methods)
	}
}
