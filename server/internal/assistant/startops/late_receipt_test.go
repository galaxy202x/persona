package startops

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestLateReceiptNeedsBoundTimeoutAndPositiveProof(t *testing.T) {
	const op = "00000000-0000-4000-8000-000000045349"
	for _, tc := range []struct {
		name                           string
		optedIn, bind, expire, pending bool
		result                         Outcome
		wantProbes                     int
		state                          db.AssistantStartOpState
	}{
		{"older hub", false, true, true, false, Unknown(http.StatusBadGateway, nil), 0, db.AssistantStartOpUnknown},
		{"no target", true, false, true, false, Unknown(http.StatusBadGateway, nil), 0, db.AssistantStartOpUnknown},
		{"before deadline", true, true, false, false, Unknown(http.StatusBadGateway, nil), 0, db.AssistantStartOpUnknown},
		{"definite refusal", true, true, true, false, Failed(http.StatusConflict, nil), 0, db.AssistantStartOpFailed},
		{"no evidence", true, true, true, false, Unknown(http.StatusBadGateway, nil), 1, db.AssistantStartOpUnknown},
		{"still pending", true, true, true, true, Unknown(http.StatusBadGateway, nil), -1, db.AssistantStartOpUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, st := New(), NewMemStore(nil, 4)
				r := startReq(op, "full", "", "phone")
				r.Header.Set("Wait-For-Start-Receipt", "true")
				r = r.WithContext(assistantwire.HTTPRequest{WaitForStartReceipt: tc.optedIn}.WithContext(t.Context()))
				ctx, cancel := ConversationContext(r.Context(), false)
				defer cancel()
				w := httptest.NewRecorder()
				began := time.Now()
				sends, probes := 0, 0
				d.ServeStart(ctx, st, w, r, samplePayload("first"), time.Second, func(ctx context.Context, _ i18n.Lang, id proto.StartOpID) Outcome {
					sends++
					if tc.bind {
						if ok, err := st.BindAssistantStartTarget(ctx, id, "first"); err != nil || !ok {
							t.Errorf("target binding = %v, %v", ok, err)
						}
					}
					if tc.expire {
						<-ctx.Done()
					}
					return tc.result
				}, func(ctx context.Context, _ i18n.Lang, id proto.StartOpID, target wireids.MachineID) (Outcome, bool) {
					probes++
					if ctx.Err() != nil || id != op || target != "first" {
						t.Errorf("status on %s for %s: %v", target, id, ctx.Err())
					}
					return Unknown(0, nil), tc.pending
				})
				row, err := st.AssistantStartOp(t.Context(), op)
				if sends != 1 || w.Code != tc.result.status || err != nil || row == nil || row.State != tc.state {
					t.Fatalf("sends=%d, status=%d, row=%+v, err=%v", sends, w.Code, row, err)
				}
				if tc.pending {
					if probes < 2 || probes > 15 || time.Since(began) != time.Second+lateReceiptWait {
						t.Fatalf("pending checked %d times, elapsed %v", probes, time.Since(began))
					}
				} else if probes != tc.wantProbes {
					t.Fatalf("probes=%d, want %d", probes, tc.wantProbes)
				}
			})
		})
	}
}

func TestLateReceiptCanFinishRecoveredClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const id = "00000000-0000-4000-8000-000000045349"
		st, d := NewMemStore(nil, 4), New()
		r := startReq(id, "full", "", "phone").WithContext(assistantwire.WithStartReceiptWait(t.Context()))
		ctx, cancel := ConversationContext(r.Context(), false)
		defer cancel()
		w := httptest.NewRecorder()
		d.ServeStart(ctx, st, w, r, samplePayload("first"), time.Second, func(exec context.Context, _ i18n.Lang, op proto.StartOpID) Outcome {
			if bound, err := st.BindAssistantStartTarget(exec, op, "original"); err != nil || !bound {
				t.Errorf("bind = %v, %v", bound, err)
			}
			if err := st.RecoverAssistantStartOps(exec); err != nil {
				t.Error(err)
			}
			<-exec.Done()
			return Unknown(http.StatusBadGateway, nil)
		}, func(_ context.Context, _ i18n.Lang, op proto.StartOpID, target wireids.MachineID) (Outcome, bool) {
			if op != id || target != "original" {
				t.Errorf("recovering %s on %s", op, target)
			}
			return Done(http.StatusOK, []byte(`{"session":{"session_id":"original"}}`)), true
		})
		row, err := st.AssistantStartOp(t.Context(), id)
		if w.Code != http.StatusOK || err != nil || row == nil || row.State != db.AssistantStartOpDone {
			t.Fatalf("after recovery = %d, %+v, %v", w.Code, row, err)
		}
	})
}
