package nodekit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// answerWire records like sentWireRec, and reads SentList.pending while an answer is being written.
type answerWire struct {
	sentWireRec
	s      *SentList
	fail   bool
	during chan int32

	ctxMu  sync.Mutex
	reqCtx context.Context
}

func (w *answerWire) setReqCtx(ctx context.Context) {
	w.ctxMu.Lock()
	w.reqCtx = ctx
	w.ctxMu.Unlock()
}

func (w *answerWire) Write(b []byte) (int, error) {
	if bytes.HasPrefix(b, []byte(`{"id":`)) {
		w.ctxMu.Lock()
		reqCtx := w.reqCtx
		w.ctxMu.Unlock()
		if reqCtx != nil && reqCtx.Err() != nil {
			// Request context already ended before write: wait briefly for AfterFunc to decrement pending.
			deadline := time.NewTimer(time.Second)
			ticker := time.NewTicker(time.Millisecond)
			for w.s.PendingCounter().Load() != 0 {
				select {
				case <-deadline.C:
					goto doneWait
				case <-ticker.C:
				}
			}
		doneWait:
			deadline.Stop()
			ticker.Stop()
		}
		w.during <- w.s.PendingCounter().Load()
		if w.fail {
			return 0, io.ErrClosedPipe
		}
	}
	return w.sentWireRec.Write(b)
}

// An answer stays pending until it is written (or cannot be), and the next list then goes although its bytes match.
func TestAnsweringLastsUntilTheReplyWrite(t *testing.T) {
	for _, tc := range []struct {
		name        string
		track, fail bool
	}{{name: "untracked"}, {name: "tracked", track: true}, {name: "failed write", fail: true}} {
		t.Run(tc.name, func(t *testing.T) {
			var s SentList
			w := &answerWire{s: &s, fail: tc.fail, during: make(chan int32, 1)}
			peer := rpc.New("n", w)
			peer.TrackReplies = tc.track
			peer.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
				w.setReqCtx(ctx)
				s.Answering(ctx)
				return true, nil
			}
			list := sentTestRows(2)
			s.Send(peer, list, false, false, false, nil, 0)
			in, request := io.Pipe() // kept open: the second list goes on the very connection that was answered
			defer func() { _ = request.Close() }()
			go func() { _ = peer.Serve(t.Context(), in) }()
			if _, err := io.WriteString(request, `{"id":"h1","method":"sessions.list"}`+"\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case n := <-w.during:
				if n != 1 {
					t.Errorf("%d answers pending during the write, want 1", n)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no answer")
			}
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for s.PendingCounter().Load() != 0 {
				select {
				case <-deadline.C:
					t.Fatal("the answer is still pending")
				case <-ticker.C:
				}
			}
			if e := s.epoch.Load(); e != 1 {
				t.Fatalf("epoch %d after one answer, want 1", e)
			}
			if tc.fail {
				return // a failed write may have ended the connection: nothing more to send on it
			}
			s.Send(peer, list, false, false, false, nil, 0)
			if got := len(w.changed()); got != 2 {
				t.Fatalf("%d lists written, want 2", got)
			}
		})
	}
}
