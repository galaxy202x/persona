package tuisubmittest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WithdrawNode is a node's side of a busy interactive conversation.
type WithdrawNode struct {
	Read  func(printed io.Reader) // what the bridge printed
	Write func(id, text string, midTurn bool, images ...proto.Image) error
	Row   func() proto.Session
	Call  func(method string, params map[string]any) (edit proto.QueueEdit, code string, err error)
}

// WithdrawBridge is the node's stdin: the bridge's control and waiting list, whose messages wait until Type. An Old one
// has no waiting list.
type WithdrawBridge struct {
	Journal string
	Out     *tuisubmit.Stream
	Waiting *tuisubmit.Waiting
	Control func(line []byte) bool
	Old     bool

	node    WithdrawNode
	journal *tuisubmit.InputJournal
	lines   map[string][]byte
	mu      sync.Mutex
	out     bytes.Buffer
}

func (b *WithdrawBridge) Close() error { return nil }

func (b *WithdrawBridge) Write(l []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	line := bytes.TrimSpace(l)
	if b.Old {
		line = bytes.ReplaceAll(line, []byte(tuisubmit.WithdrawRequest), []byte("unknown_to_it"))
	}
	if !b.Control(line) {
		var m struct {
			ID string `json:"client_msg_id"`
		}
		_ = json.Unmarshal(line, &m)
		b.lines[m.ID] = line
		if !b.Old {
			b.Waiting.Add(line)
		}
	}
	b.deliver()
	return len(l), nil
}

func (b *WithdrawBridge) deliver() {
	printed := bytes.Clone(b.out.Bytes())
	b.out.Reset()
	b.node.Read(bytes.NewReader(printed))
}

// Type types the message id, as the submit loop does.
func (b *WithdrawBridge) Type(ctx context.Context, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	inputs := make(chan []byte, 1)
	inputs <- b.lines[id]
	close(inputs)
	tuisubmit.NewSubmitter(b.journal, b.Journal, tuisubmit.InputPane{}).
		Typing("", func(context.Context, string) error { return nil }, func() string { return "" }).Withdrawing(b.Waiting).
		Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(error, int) {}).Loop(ctx, nil, inputs)
	b.deliver()
}

type zhWriter struct{ *httptest.ResponseRecorder }

func (zhWriter) Lang() i18n.Lang { return i18n.ZhHans }

// ChineseAnswer is what the hub answers a Chinese client with when the node refuses with err.
func ChineseAnswer(err error) (status int, code, words string) {
	rec := httptest.NewRecorder()
	apierr.Call(zhWriter{rec}, err)
	var body struct{ Code, Error string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.Code, body.Error
}

// CheckWithdraw drives a node and its bridge through the owner's withdrawals. open connects a new node to b.
func CheckWithdraw(t *testing.T, open func(t *testing.T, b *WithdrawBridge) WithdrawNode) {
	const words = "the same words" // only the delivery ID says which message goes
	photo := proto.Image{Mime: "image/png", Data: "iVBORw0KGgo="}
	refused := map[string]string{ // the client's words, not the node's
		"queue_edit_unsupported": "这个 Agent 排队的消息不能在这里修改，它们会按顺序发出。",        // i18n-ignore
		"queue_taken":            "Agent 已经收到这条消息，无法再撤回。",                  // i18n-ignore
		"queue_changed":          "排队消息在此期间已有变化，因此没有进行任何更改。请查看最新的排队消息后再试。", // i18n-ignore
	}
	start := func(t *testing.T, old, midTurn bool, ids ...string) (*WithdrawBridge, func(...string), func(id, code string) proto.QueueEdit) {
		b := &WithdrawBridge{Journal: t.TempDir() + "/inputs.json", Old: old, lines: map[string][]byte{}}
		b.Out = tuisubmit.NewStream(&b.out)
		journal, err := tuisubmit.OpenInputJournal(b.Journal)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = journal.Close() })
		b.journal, b.Waiting = journal, tuisubmit.NewWaiting(journal, b.Out.EmitWaiting)
		b.node = open(t, b)
		for _, id := range ids {
			images := []proto.Image{photo}
			if id != "photo" {
				images = nil
			}
			if err := b.node.Write(id, words, midTurn, images...); err != nil {
				t.Fatal(err)
			}
		}
		waiting := func(want ...string) {
			t.Helper()
			row := b.node.Row()
			c := row.Capabilities
			if c == nil || c.QueueWithdraw == nil || c.QueueEdit == nil || *c.QueueEdit || len(row.Queued) != 0 {
				t.Fatalf("an interactive row names its waiting messages and offers no positional edit: %+v", c)
			}
			var got []string
			for _, q := range *c.QueueWithdraw {
				if q.Text != words {
					t.Fatalf("text %q", q.Text)
				}
				got = append(got, string(q.ClientMsgID))
			}
			if !slices.Equal(got, want) {
				t.Fatalf("waiting %q, want %q", got, want)
			}
		}
		withdraw := func(id, code string) proto.QueueEdit {
			t.Helper()
			edit, got, err := b.node.Call(proto.MethodSessionQueueWithdraw, map[string]any{"client_msg_id": id})
			if got != code || (code == "") != (err == nil) || err != nil && len(edit.Queue) != 0 {
				t.Fatalf("withdraw %s = %+v, %v; want %q", id, edit, err, code)
			}
			if err != nil {
				if status, sent, words := ChineseAnswer(err); status != http.StatusConflict || sent != code || words != refused[code] {
					t.Fatalf("a Chinese client hears %d %s %q", status, sent, words)
				}
			}
			return edit
		}
		return b, waiting, withdraw
	}
	t.Run("by id", func(t *testing.T) {
		b, waiting, withdraw := start(t, false, true, "first", "second", "photo", "last")
		waiting("first", "second", "photo", "last")
		b.Type(t.Context(), "first")
		waiting("second", "photo", "last")
		withdraw("first", "queue_taken")
		if edit := withdraw("photo", ""); edit.ClientMsgID != "photo" || !slices.Equal(edit.Queue, []string{words}) || len(edit.Images) != 1 || !slices.Equal(edit.Images[0], []proto.Image{photo}) {
			t.Fatalf("withdrawn %+v", edit)
		}
		waiting("second", "last")
		withdraw("photo", "queue_changed")
		withdraw("never sent", "queue_changed")
		row := b.node.Row() // other clients drop their copy
		if got := row.WithdrawnQueuedIDs(); !slices.Equal(got, []wireids.ClientMsgID{"photo"}) {
			t.Fatalf("withdrawn ids %q", got)
		}
	})
	t.Run("the message that started the turn", func(t *testing.T) { // without it nothing would end that turn
		_, waiting, withdraw := start(t, false, false, "starter")
		waiting()
		withdraw("starter", "queue_taken")
	})
	t.Run("a bridge without its journal", func(t *testing.T) { // nothing would report the cancellation to the hub
		b, waiting, withdraw := start(t, false, true)
		b.Waiting = tuisubmit.NewWaiting(nil, b.Out.EmitWaiting)
		if err := b.node.Write("first", words, true); err != nil {
			t.Fatal(err)
		}
		waiting()
		withdraw("first", "queue_edit_unsupported")
	})
	t.Run("an older bridge or client", func(t *testing.T) {
		b, waiting, _ := start(t, true, true, "first")
		waiting()
		if edit, _, err := b.node.Call(proto.MethodSessionQueueWithdraw, map[string]any{"client_msg_id": "first"}); err == nil {
			t.Fatalf("an old bridge withdrew %+v", edit)
		}
		if _, code, _ := b.node.Call("session.queue.edit", map[string]any{"keep": []int{}}); code != "nothing_queued" {
			t.Fatalf("a positional edit = %q", code)
		}
	})
}
