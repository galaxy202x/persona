package startops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// A request races its own deadline, a duplicate caller and a successor slot.
// The model has a single send and a single terminal answer. When a recovered
// slot commits first, the old relay must return that durable answer even if
// its own status check subsequently loses contact with the node.
func TestLateReceiptScheduleProperties(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type virtualTB struct{ *testing.T }
		rapid.Check(virtualTB{t}, func(rt *rapid.T) {
			const id = "00000000-0000-4000-8000-000000045413"
			const local = `{"session":{"machine_id":"first","session_id":"only"}}`
			const winner = `{"session":{"machine_id":"first","session_id":"only","launcher":"original"}}`
			restart := rapid.SampledFrom([]string{"none", "before timeout", "during probe"}).Draw(rt, "restart")
			peerWins := restart != "none" && rapid.Bool().Draw(rt, "successor wins")
			duplicateLate := rapid.Bool().Draw(rt, "duplicate after timeout")
			abandonDuplicate := rapid.Bool().Draw(rt, "caller canceled")
			evidence := rapid.SampledFrom([]string{"confirmed", "unavailable", "pending"}).Draw(rt, "original probe")
			pending := rapid.IntRange(0, 5).Draw(rt, "pending checks")
			originalWins := restart != "none" && !peerWins && evidence == "confirmed" && rapid.Bool().Draw(rt, "original commits during retry")
			peerEvidence := rapid.SampledFrom([]string{"confirmed", "unavailable", "pending"}).Draw(rt, "successor probe")
			st, d := NewMemStore(nil, 4), New()
			bound, checking, answer := make(chan struct{}), make(chan struct{}), make(chan struct{})
			peerChecking, peerAnswer := make(chan struct{}), make(chan struct{})
			var sends, probes, peerProbes atomic.Int32
			var wrongTarget atomic.Bool
			run := func(ctx context.Context, _ i18n.Lang, op proto.StartOpID) Outcome {
				if sends.Add(1) != 1 {
					return Failed(409, nil)
				}
				ok, err := st.BindAssistantStartTarget(ctx, op, "first")
				close(bound)
				if !ok || err != nil || op != id {
					return Failed(500, nil)
				}
				<-ctx.Done()
				return Unknown(http.StatusBadGateway, []byte(`{"delivered":"unknown"}`))
			}
			serve := func(ctx context.Context, owner *Deduper) *httptest.ResponseRecorder {
				r := startReq(id, "full", "", "phone").WithContext(ctx)
				ctx, cancel := ConversationContext(ctx, false)
				defer cancel()
				w := httptest.NewRecorder()
				limit := DefaultExecTimeout
				if owner == d {
					limit = time.Second
				}
				owner.ServeStart(ctx, st, w, r, samplePayload("one"), limit, run, func(ctx context.Context, _ i18n.Lang, op proto.StartOpID, m wireids.MachineID) (Outcome, bool) {
					if m != "first" || op != id || ctx.Err() != nil {
						wrongTarget.Store(true)
					}
					if owner != d {
						if peerProbes.Add(1) != 1 {
							return Outcome{}, false
						}
						if originalWins {
							close(peerChecking)
							<-peerAnswer
							switch peerEvidence {
							case "unavailable":
								return Outcome{}, false
							case "pending":
								return Unknown(0, nil), true
							}
						}
						return Done(200, []byte(winner)), true
					}
					n := probes.Add(1)
					if n == 1 {
						close(checking)
						<-answer
					}
					if int(n) <= pending || evidence == "pending" {
						return Unknown(0, nil), true
					}
					if evidence == "unavailable" {
						return Outcome{}, false
					}
					return Done(200, []byte(local)), true
				})
				return w
			}
			relay := make(chan *httptest.ResponseRecorder, 1)
			go func() { relay <- serve(assistantwire.WithStartReceiptWait(t.Context()), d) }()
			<-bound
			if restart == "before timeout" {
				_ = st.RecoverAssistantStartOps(t.Context())
			}
			if duplicateLate {
				<-checking
			}
			join, stop := context.WithCancel(t.Context())
			defer stop()
			duplicate := make(chan *httptest.ResponseRecorder, 1)
			go func() { duplicate <- serve(join, d) }()
			synctest.Wait()
			if abandonDuplicate {
				stop()
				synctest.Wait()
			}
			if !duplicateLate {
				<-checking
			}
			if restart == "during probe" {
				_ = st.RecoverAssistantStartOps(t.Context())
			}
			var successor *httptest.ResponseRecorder
			retry := make(chan *httptest.ResponseRecorder, 1)
			if peerWins || originalWins {
				<-time.After(time.Millisecond)
				go func() { retry <- serve(t.Context(), New(WithLateFinishGrace(time.Nanosecond))) }()
				if originalWins {
					<-peerChecking
				} else {
					successor = <-retry
				}
			}
			close(answer)
			got, joined := <-relay, <-duplicate
			if originalWins {
				close(peerAnswer)
				successor = <-retry
			}
			row, err := st.AssistantStartOp(t.Context(), id)
			if err != nil || row == nil || row.TargetMachineID != "first" || sends.Load() != 1 || wrongTarget.Load() || probes.Load() > 15 {
				rt.Fatalf("receipt=%+v err=%v sends=%d probes=%d wrong target=%t", row, err, sends.Load(), probes.Load(), wrongTarget.Load())
			}
			want := ""
			if peerWins {
				want = winner
			} else if evidence == "confirmed" {
				want = local
			}
			if want == "" {
				if row.State != db.AssistantStartOpUnknown || got.Code == 200 || joined.Code == 200 {
					rt.Fatalf("no proof: %v, %d/%d", row.State, got.Code, joined.Code)
				}
				return
			}
			var result storedResult
			if row.State != db.AssistantStartOpDone || json.Unmarshal(row.Result, &result) != nil || result.Status != 200 || string(result.Body) != want || got.Code != 200 || got.Body.String() != want {
				rt.Fatalf("stored=%s relay=%d %s want=%s", result.Body, got.Code, got.Body, want)
			}
			if abandonDuplicate && joined.Code != 502 || !abandonDuplicate && (joined.Code != 200 || joined.Body.String() != want) {
				rt.Fatalf("duplicate %d %s, canceled=%t", joined.Code, joined.Body, abandonDuplicate)
			}
			if successor != nil && (successor.Code != 200 || successor.Body.String() != want) {
				rt.Fatalf("successor %d %s, want %s", successor.Code, successor.Body, want)
			}
			before := peerProbes.Load()
			replay := serve(t.Context(), New())
			if replay.Code != 200 || replay.Body.String() != want || sends.Load() != 1 || peerProbes.Load() != before {
				rt.Fatalf("replay %d %s, sends=%d, probes=%d/%d", replay.Code, replay.Body, sends.Load(), peerProbes.Load(), before)
			}
		})
	})
}

type readbackStore struct {
	Store
	row *db.AssistantStartOp
	err error
}

func (s readbackStore) AssistantStartOp(context.Context, proto.StartOpID) (*db.AssistantStartOp, error) {
	return s.row, s.err
}

func TestLateReceiptNeedsDurableWinner(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000045413"
	raw, err := json.Marshal(storedResult{Status: 200, Body: []byte("other result")})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"expired", "error", "absent", "id", "caller", "digest", "target", "pending", "unknown", "invalid"} {
		t.Run(change, func(t *testing.T) {
			st := readbackStore{row: &db.AssistantStartOp{OpID: id, Caller: "caller", Digest: "digest", TargetMachineID: "first", State: db.AssistantStartOpDone, Result: raw}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch change {
			case "expired":
				cancel()
			case "error":
				st.err = errors.New("unavailable")
			case "absent":
				st.row = nil
			case "id":
				st.row.OpID = ""
			case "caller":
				st.row.Caller = "other"
			case "digest":
				st.row.Digest = "other"
			case "target":
				st.row.TargetMachineID = "other"
			case "pending":
				st.row.State = db.AssistantStartOpPending
			case "unknown":
				st.row.State = db.AssistantStartOpUnknown
			case "invalid":
				st.row.Result = nil
			}
			out := winningReceipt(ctx, st, i18n.En, id, "caller", "digest", "first", Done(200, []byte("local")))
			if out.status != http.StatusBadGateway || out.disposition != dispositionUnknown {
				t.Fatalf("unverified result: %d %s", out.status, out.body)
			}
		})
	}
}

func TestLateReceiptMissingRowCannotRestartJoinedAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const id = "00000000-0000-4000-8000-000000045413"
		d, st := New(), NewMemStore(nil, 4)
		var sends, probes atomic.Int32
		serve := func() int {
			ctx := assistantwire.WithStartReceiptWait(t.Context())
			r := startReq(id, "full", "", "phone").WithContext(ctx)
			ctx, cancel := ConversationContext(ctx, false)
			defer cancel()
			w := httptest.NewRecorder()
			d.ServeStart(ctx, st, w, r, samplePayload("one"), time.Second, func(ctx context.Context, _ i18n.Lang, op proto.StartOpID) Outcome {
				sends.Add(1)
				if ok, err := st.BindAssistantStartTarget(ctx, op, "first"); err != nil || !ok {
					t.Errorf("bind = %v, %v", ok, err)
				}
				<-ctx.Done()
				return Unknown(http.StatusBadGateway, nil)
			}, func(ctx context.Context, _ i18n.Lang, op proto.StartOpID, _ wireids.MachineID) (Outcome, bool) {
				probes.Add(1)
				if err := st.ForgetAssistantStartOp(ctx, op); err != nil {
					t.Error(err)
				}
				return Done(200, []byte("uncommitted")), true
			})
			return w.Code
		}
		results := make(chan int, 2)
		go func() { results <- serve() }()
		synctest.Wait()
		go func() { results <- serve() }()
		synctest.Wait()
		first, second := <-results, <-results
		row, err := st.AssistantStartOp(t.Context(), id)
		if first != 502 || second != 502 || sends.Load() != 1 || probes.Load() != 1 || row != nil || err != nil {
			t.Fatalf("replies %d/%d, sends=%d probes=%d receipt=%+v err=%v", first, second, sends.Load(), probes.Load(), row, err)
		}
	})
}

// A successor may commit before the original deadline or while another
// explicit retry of an already-unknown operation cannot reach the node.
func TestLateReceiptWinnerOutsideTimeout(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000045413"
	for _, retry := range []bool{false, true} {
		st, d := NewMemStore(nil, 4), New()
		win := func(ctx context.Context) {
			raw, _ := json.Marshal(storedResult{Status: 200, Body: []byte("winner")})
			if won, err := st.ReconcileAssistantStartOp(ctx, id, "first", raw); err != nil || !won {
				t.Errorf("reconcile = %v, %v", won, err)
			}
		}
		var sends atomic.Int32
		run := func(ctx context.Context) Outcome {
			sends.Add(1)
			if ok, err := st.BindAssistantStartTarget(ctx, id, "first"); err != nil || !ok {
				t.Errorf("bind = %v, %v", ok, err)
			}
			if retry {
				return Unknown(502, []byte("old"))
			}
			if err := st.RecoverAssistantStartOps(ctx); err != nil {
				t.Error(err)
			}
			win(ctx)
			return Done(200, []byte("local"))
		}
		do := func() (Outcome, error) {
			return d.Do(t.Context(), st, i18n.En, id, "caller", "digest", time.Second, run, func(ctx context.Context, _ wireids.MachineID) (Outcome, bool) {
				win(ctx)
				return Outcome{}, false
			})
		}
		if retry {
			if out, err := do(); err != nil || out.status != 502 {
				t.Fatalf("original %d, %v", out.status, err)
			}
		}
		if out, err := do(); err != nil || out.status != 200 || string(out.body) != "winner" || sends.Load() != 1 {
			t.Fatalf("retry=%v reply=%d %s, sends=%d, err=%v", retry, out.status, out.body, sends.Load(), err)
		}
	}
}

type interruptedFinishStore struct {
	*MemStore
	commit bool
	reads  atomic.Int32
}

func (s *interruptedFinishStore) FinishAssistantStartOp(ctx context.Context, id proto.StartOpID, state db.AssistantStartOpState, raw []byte) (bool, error) {
	if s.commit {
		_, _ = s.MemStore.FinishAssistantStartOp(ctx, id, state, raw)
	}
	return false, errors.New("write response lost")
}

func (s *interruptedFinishStore) AssistantStartOp(ctx context.Context, id proto.StartOpID) (*db.AssistantStartOp, error) {
	if s.reads.Add(1) == 3 { // original readback, joined lookup, then a failed poll
		return nil, errors.New("poll failed")
	}
	return s.MemStore.AssistantStartOp(ctx, id)
}

func TestLateReceiptInterruptedFinish(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000045413"
	for _, refused := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			st := &interruptedFinishStore{MemStore: NewMemStore(nil, 4), commit: refused}
			d := New()
			var sends atomic.Int32
			release := make(chan struct{})
			results := make(chan Outcome, 2)
			serve := func() {
				out, err := d.Do(t.Context(), st, i18n.En, id, "caller", "digest", time.Second, func(ctx context.Context) Outcome {
					<-release
					if refused {
						return Failed(409, []byte("refused before dispatch"))
					}
					if ok, err := st.BindAssistantStartTarget(ctx, id, "first"); !ok || err != nil {
						t.Errorf("bind = %v, %v", ok, err)
					}
					sends.Add(1)
					return Done(200, []byte("sent"))
				}, nil)
				if err != nil {
					t.Error(err)
				}
				results <- out
			}
			go serve()
			synctest.Wait()
			go serve()
			synctest.Wait()
			close(release)
			for range 2 {
				out := <-results
				if refused {
					if out.status != 409 || string(out.body) != "refused before dispatch" || sends.Load() != 0 {
						t.Fatalf("unbound refusal = %d %s, sends=%d", out.status, out.body, sends.Load())
					}
					continue
				}
				var body struct {
					Delivered string
					Retryable *bool
				}
				if out.status != 502 || json.Unmarshal(out.body, &body) != nil || body.Delivered != "unknown" || body.Retryable == nil || *body.Retryable || sends.Load() != 1 {
					t.Fatalf("lost reply = %d %s, sends=%d", out.status, out.body, sends.Load())
				}
			}
			if !refused && st.reads.Load() != 3 {
				t.Fatalf("missed poll after %d reads", st.reads.Load())
			}
		})
	}
}
