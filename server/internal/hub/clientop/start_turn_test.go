package clientop

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// The FIFO turn belongs to the relay until dispatch or definitive exit, even
// if the HTTP caller has already gone away. Vary the cutoff, dispatch, and a
// canceled waiter between the first and last real handover turns.
func TestStartTurnReleaseProperties(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type virtualTB struct{ *testing.T }
		rapid.Check(virtualTB{t}, func(rt *rapid.T) {
			beforeWrite := time.Duration(rapid.SampledFrom([]int{0, 1, 109, 111, 149}).Draw(rt, "delay")) * time.Second
			dispatch := rapid.Bool().Draw(rt, "dispatch")
			middle := rapid.Bool().Draw(rt, "cancel middle")
			var hold bus.HandoverHold
			defer hold.Close()
			const manager = "assistant"
			if err := hold.Begin(manager, 10, 11, time.Minute, nil); err != nil {
				rt.Fatal(err)
			}
			type ticket struct {
				release func()
				err     error
			}
			enqueue := func(ctx context.Context) <-chan ticket {
				acquired := make(chan ticket, 1)
				go func() {
					_, release, err := hold.WaitTurn(ctx, manager)
					acquired <- ticket{release, err}
				}()
				synctest.Wait()
				return acquired
			}
			first := enqueue(t.Context())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var skipped <-chan ticket
			if middle {
				skipped = enqueue(ctx)
			}
			next := enqueue(t.Context())
			if err := hold.Confirm(manager, 11); err != nil {
				rt.Fatal(err)
			}
			turn := <-first
			if turn.err != nil {
				rt.Fatal(turn.err)
			}
			defer turn.release()
			if middle {
				cancel()
				if result := <-skipped; result.err != context.Canceled {
					rt.Fatalf("cancel = %v", result.err)
				}
			}

			// A real RPC writes successfully, then cannot receive a reply until Close.
			peer := rpc.New("h", io.Discard)
			defer peer.Close(rpc.ErrClosed)
			var released atomic.Int32
			r, finish := WithStartTurn(httptest.NewRequest(http.MethodPost, "/", nil), func() { released.Add(1); turn.release() })
			reply := httptest.NewRecorder()
			returned := make(chan struct{})
			write := make(chan struct{})
			go func() {
				defer close(returned)
				defer finish()
				ServeStart(reply, r, i18n.En, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					<-write
					if dispatch {
						_ = peer.Call(req.Context(), assistantwire.MethodHTTP, nil, nil)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
			}()
			synctest.Wait()
			<-time.After(beforeWrite)
			synctest.Wait()
			timedOut := beforeWrite > assistantwire.ConversationStartTimeout
			// Save observations before unblocking the relay, including on a broken build.
			earlyRelease, earlyNext := released.Load(), len(next)
			earlyReturn := false
			select {
			case <-returned:
				earlyReturn = true
			default:
			}
			close(write)
			synctest.Wait()
			afterWrite := len(next)
			var waited bool
			select {
			case <-returned:
			default:
				waited = true
			}
			peer.Close(rpc.ErrClosed)
			<-returned
			synctest.Wait()
			if earlyRelease != 0 || earlyNext != 0 || earlyReturn != timedOut {
				rt.Fatalf("before dispatch at %v: released=%d successor=%d returned=%v", beforeWrite, earlyRelease, earlyNext, earlyReturn)
			}
			if afterWrite != 1 || released.Load() != 1 || waited != (dispatch && !timedOut) {
				rt.Fatalf("successor=%d releases=%d waiting=%v at dispatch=%v, cutoff=%v", afterWrite, released.Load(), waited, dispatch, timedOut)
			}
			successor := <-next
			if successor.err != nil {
				rt.Fatal(successor.err)
			}
			successor.release()
			if timedOut && reply.Code != http.StatusBadGateway || !timedOut && reply.Code != http.StatusServiceUnavailable {
				rt.Fatalf("caller cutoff=%v, status=%d", timedOut, reply.Code)
			}
		})
	})
}

func TestStartTurnEarlyReturnWithoutWorker(t *testing.T) {
	calls := 0
	_, finish := WithStartTurn(httptest.NewRequest(http.MethodPost, "/", nil), func() { calls++ })
	finish()
	if calls != 1 {
		t.Fatalf("early refusal released %d turns", calls)
	}
}
