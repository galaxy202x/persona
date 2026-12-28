package voice

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"pgregory.net/rapid"
)

// TestTrSessionLifecycleDropAndCloseProperty verifies that any ordering of read drop,
// polite close, force close, and duplicate sessionGone notifications leaves a started
// transcription session cleanly torn down (s.gone closed, s.rctx canceled, writer exited,
// and up.CloseNow invoked exactly once) without double-counting reconnects.
func TestTrSessionLifecycleDropAndCloseProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const (
			opDrop  = "drop"
			opClose = "polite_close"
			opForce = "force_close"
		)
		steps := rapid.SliceOfN(rapid.SampledFrom([]string{opDrop, opClose, opForce}), 1, 6).Draw(rt, "ops")
		stuckWrite := rapid.Bool().Draw(rt, "stuck_write")
		isOldSlot := rapid.Bool().Draw(rt, "is_old_slot")

		synctest.Test(t, func(t *testing.T) {
			j := newTestTrJob(context.Background(), modeLive, 0)
			j.over = true
			defer j.cancel()

			up := newFakeTrUpLink()
			writeEntered := make(chan struct{})
			if stuckWrite {
				j.buf.add(0, make([]byte, trChunkMost))
				up.writeHook = func(ctx context.Context, _ string) error {
					select {
					case <-writeEntered:
					default:
						close(writeEntered)
					}
					<-ctx.Done()
					return ctx.Err()
				}
			}

			sl := &trSlot{kind: trVerbatim}
			s := newTrSession(j, trVerbatim, sl, 0, "first")
			if isOldSlot {
				sl.old = []*trSession{s}
			} else {
				sl.cur = s
			}
			j.slots = []*trSlot{sl}
			j.all = []*trSession{s}
			s.run(up, 0)
			if stuckWrite {
				<-writeEntered
			} else {
				synctest.Wait()
			}

			closedBeforeDrop := false
			dropped := false
			drainRead := func() {
				select {
				case r := <-j.reads:
					j.fromSession(r)
				default:
				}
			}
			for _, op := range steps {
				switch op {
				case opDrop:
					if !dropped {
						dropped = true
						select {
						case up.readErrs <- errors.New("drop"):
						default:
						}
						synctest.Wait()
						drainRead()
						j.sessionGone(s, errors.New("duplicate drop"))
					}
				case opClose:
					if !dropped {
						closedBeforeDrop = true
					}
					s.close(false)
					synctest.Wait()
					drainRead()
				case opForce:
					if !dropped {
						closedBeforeDrop = true
					}
					s.close(true)
					synctest.Wait()
					drainRead()
				}
			}
			// Wait for any polite close timeout or remaining reader/writer exit to finish cleanly.
			synctest.Wait()
			drainRead()
			if !s.lost && s.closing.Load() {
				j.sessionGone(s, errors.New("eof"))
			}
			synctest.Wait()

			select {
			case <-s.gone:
			default:
				t.Fatalf("s.gone stayed open after %v", steps)
			}
			select {
			case <-s.writerDone:
			default:
				t.Fatalf("writer goroutine still running after %v", steps)
			}
			if s.rctx.Err() == nil {
				t.Fatalf("s.rctx not canceled after %v", steps)
			}
			if up.closeNowCnt.Load() == 0 {
				t.Fatalf("CloseNow was not called after %v", steps)
			}
			wantReconnects := 0
			if dropped && !closedBeforeDrop && !isOldSlot {
				wantReconnects = 1
			}
			if j.reconnects != wantReconnects {
				t.Fatalf("reconnects = %d, want %d after %v (closedBeforeDrop=%v isOldSlot=%v)",
					j.reconnects, wantReconnects, steps, closedBeforeDrop, isOldSlot)
			}
			drainRead()
			j.cancel()
			synctest.Wait()
		})
	})
}
