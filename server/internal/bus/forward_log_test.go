package bus

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestForwardFailureEvidence(t *testing.T) {
	ctx, slot := causaltrace.BeginRequest(t.Context())
	offline := errors.New("sensitive destination")
	dropped := fmt.Errorf("sensitive request: %w", offline)
	for _, tc := range []struct {
		name   string
		status int
		err    error
		want   string
	}{
		{"offline", 0, rpc.NotSent(offline), "stage=forward code=offline sent=no delivered=none"},
		{"lost after dispatch", 0, dropped, "stage=forward code=disconnected sent=possible delivered=unknown"},
		{"remote code", 0, &rpc.Error{Code: "untrusted", Message: "sensitive message"}, "stage=forward code=transport sent=possible delivered=unknown"},
		{"manager gateway failure", 502, nil, "stage=http_reply code=bad_gateway sent=yes delivered=unknown"},
		{"success", 200, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			LogForwardResult(ctx, func(f string, args ...any) { got += fmt.Sprintf(f, args...) }, time.Now(), tc.status, tc.err, dropped, offline)
			if tc.want == "" && got == "" {
				return
			}
			want := "http_forward_failure trace_id=" + slot.Snapshot().TraceID() + " " + tc.want + " elapsed_ms="
			var elapsed int64
			if _, err := fmt.Sscanf(got, want+"%d", &elapsed); err != nil || elapsed < 0 || got != fmt.Sprintf("%s%d", want, elapsed) {
				t.Fatalf("unexpected diagnostic: %q", got)
			}
		})
	}
}
