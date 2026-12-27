package startops

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// #42570: a refusal decided before anything was sent says that nothing was started, so the hub does not read a
// definite failure as a doubt. A retained start site, a cause that already speaks of delivery and every doubt keep
// what they say.
func TestDefiniteRefusalSaysNothingWasStarted(t *testing.T) {
	none := json.RawMessage(`{"delivered":"none","retryable":true}`)
	for _, tc := range []struct {
		name        string
		dispatched  bool // the failure came back from the start call, not from preparing it
		err         error
		status      int
		disposition outcomeDisposition
		delivered   string // "" when the body must not carry the field
	}{
		{name: "validation before the call", err: errors.New("launcher is not configured"), disposition: dispositionFailed, delivered: "none"},
		{name: "refused with its own status", err: errors.New("no model can run this"), status: 422, disposition: dispositionFailed, delivered: "none"},
		{name: "preparation that speaks of delivery", err: &rpc.Error{Code: proto.CodeLauncherMissing, Data: json.RawMessage(`{"delivered":"unknown"}`)},
			disposition: dispositionFailed, delivered: "unknown"},
		{name: "configuration refused by the computer", dispatched: true, err: &rpc.Error{Code: proto.CodeLauncherMissing, Data: none},
			disposition: dispositionFailed, delivered: "none"},
		{name: "limit reached", dispatched: true, err: &rpc.Error{Code: proto.TurnErrorUsageLimit, Data: none}, disposition: dispositionFailed, delivered: "none"},
		{name: "retry vetoed by the computer", dispatched: true,
			err:         &rpc.Error{Code: proto.CodeAgyPoolFull, Data: json.RawMessage(`{"delivered":"none","retryable":false}`)},
			disposition: dispositionFailed, delivered: "none"},
		{name: "start site retained", dispatched: true, err: &rpc.Error{Code: proto.CodeShellWaiting}, disposition: dispositionFailed},
		{name: "reply lost", dispatched: true, err: rpc.ErrDropped, disposition: dispositionUnknown, delivered: "unknown"},
		{name: "transient before the call", err: rpc.NotSent(rpc.ErrClosed), disposition: dispositionRetryable, delivered: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, attempt := Track(t.Context(), nil)
			err := tc.err
			if tc.dispatched {
				err = Dispatch(ctx, nil, false, func() error { return tc.err })
			}
			out := attempt.EncodeResult(i18n.En, nil, tc.status, err)
			var body map[string]any
			if json.Unmarshal(out.body, &body) != nil || out.disposition != tc.disposition {
				t.Fatalf("outcome %v %d %s, want %v", out.disposition, out.status, out.body, tc.disposition)
			}
			if got, said := body["delivered"]; said != (tc.delivered != "") || said && got != tc.delivered {
				t.Fatalf("delivered = %v (present %v) in %s, want %q", got, said, out.body, tc.delivered)
			}
			if tc.disposition == dispositionFailed && body["retryable"] == true {
				t.Fatalf("a definite refusal asks for another try: %s", out.body)
			}
			if tc.status != 0 && out.status != tc.status {
				t.Fatalf("status %d, want %d", out.status, tc.status)
			}
		})
	}
}
