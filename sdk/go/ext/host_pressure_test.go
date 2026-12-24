package ext

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// hostPressure is the typed Hub.HostPressure wrapper (and the raw call plus ReadPressure it wraps).
func hostPressure(h *Hub) (Pressure, error) {
	return h.HostPressure(context.Background())
}

// TypedHubHostPressureMatchesReadPressure: the wrapper is the raw call and ReadPressure, with no other behavior.
func TestHubHostPressureMatchesReadPressure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(method string, params json.RawMessage) (any, *Error)
	}{
		{"L1", func(string, json.RawMessage) (any, *Error) {
			return json.RawMessage(`{"tier":"L1","reasons":["io_psi"],"retry_after_ms":2000}`), nil
		}},
		{"unknown_method", func(method string, _ json.RawMessage) (any, *Error) {
			return nil, &Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown method " + method}
		}},
		{"method_not_found", func(method string, _ json.RawMessage) (any, *Error) {
			return nil, &Error{Code: "method_not_found", Message: "no method " + method}
		}},
		{"timeout", func(string, json.RawMessage) (any, *Error) { return nil, &Error{Code: "timeout", Message: "slow"} }},
		{"unknown_tier", func(string, json.RawMessage) (any, *Error) {
			return json.RawMessage(`{"tier":"L9","retry_after_ms":5000}`), nil
		}},
		{"undecodable", func(string, json.RawMessage) (any, *Error) { return json.RawMessage(`{"tier":2}`), nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked string
			var params json.RawMessage
			h := scriptedHub(t, func(method string, p json.RawMessage) (any, *Error) {
				asked, params = method, p
				return tc.answer(method, p)
			})
			got, gotErr := h.HostPressure(context.Background())
			if asked != MethodHostPressure || string(params) != "{}" {
				t.Fatalf("asked %q with %s", asked, params)
			}
			var rawP Pressure
			rawErr := h.Call(context.Background(), MethodHostPressure, struct{}{}, &rawP)
			want, wantErr := ReadPressure(rawP, rawErr)
			if (gotErr == nil) != (wantErr == nil) || got.Tier != want.Tier || got.RetryAfterMS != want.RetryAfterMS ||
				len(got.Reasons) != len(want.Reasons) {
				t.Fatalf("wrapper %+v, %v vs ReadPressure %+v, %v", got, gotErr, want, wantErr)
			}
			for i := range got.Reasons {
				if got.Reasons[i] != want.Reasons[i] {
					t.Fatalf("reasons %v vs %v", got.Reasons, want.Reasons)
				}
			}
		})
	}
}

// The typed wrapper against an older hub: L0 with no error, whichever way the hub says it does not know the method.
func TestHubHostPressureOlderHubIsL0NoError(t *testing.T) {
	for _, code := range []string{wire.ErrorCodeUnknownMethod, "method_not_found"} {
		h := scriptedHub(t, func(method string, _ json.RawMessage) (any, *Error) {
			return nil, &Error{Code: code, Message: "unknown method " + method}
		})
		p, err := h.HostPressure(context.Background())
		if err != nil || p.Tier != PressureL0 || len(p.Reasons) != 1 || p.Reasons[0] != PressureReasonUnsupported {
			t.Fatalf("%s: %+v, %v", code, p, err)
		}
	}
}

// The typed wrapper reads an unknown tier as L0, with no RetryAfterMS and the unknown_tier reason.
func TestHubHostPressureUnknownTierIsL0(t *testing.T) {
	h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) {
		return json.RawMessage(`{"tier":"L7","reasons":["mem_soft_limit"],"retry_after_ms":9000}`), nil
	})
	p, err := h.HostPressure(context.Background())
	if err != nil || p.Tier != PressureL0 || p.RetryAfterMS != 0 ||
		len(p.Reasons) != 2 || p.Reasons[1] != PressureReasonUnknownTier {
		t.Fatalf("%+v, %v", p, err)
	}
}

// A hub without host.pressure is L0 with no error, whichever way it says it does not know the method.
func TestHostPressureOlderHubIsL0(t *testing.T) {
	for _, code := range []string{wire.ErrorCodeUnknownMethod, "method_not_found"} {
		h := scriptedHub(t, func(method string, _ json.RawMessage) (any, *Error) {
			return nil, &Error{Code: code, Message: "unknown method " + method}
		})
		p, err := hostPressure(h)
		if err != nil || p.Tier != PressureL0 || len(p.Reasons) != 1 || p.Reasons[0] != PressureReasonUnsupported {
			t.Fatalf("%s: %+v, %v", code, p, err)
		}
	}
}

// Another failure is returned, with L0 to act on.
func TestHostPressureOtherErrorsReturnL0AndTheError(t *testing.T) {
	h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) {
		return nil, &Error{Code: "timeout", Message: "slow"}
	})
	p, err := hostPressure(h)
	if err == nil || p.Tier != PressureL0 || p.Reasons == nil {
		t.Fatalf("%+v, %v", p, err)
	}
}

func TestHostPressureDecodesTheAnswer(t *testing.T) {
	var asked string
	h := scriptedHub(t, func(method string, _ json.RawMessage) (any, *Error) {
		asked = method
		return json.RawMessage(`{"version":1,"tier":"L2","reasons":["db_fg_wait","io_psi"],"retry_after_ms":15000,
			"sampled_at":"2026-01-02T03:04:05Z","sampled_at_unix":1767323045,"sampled_at_unix_ms":1767323045000,
			"db_fg_waiting":2,"db_fg_utilization":0.75,"io_full_avg10":20.5,"manager_mem_ratio":0.5,"foreground_known":true,
			"future_field":true}`), nil
	})
	p, err := hostPressure(h)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "host.pressure" || p.Tier != PressureL2 || len(p.Reasons) != 2 || p.RetryAfterMS != 15000 ||
		p.SampledAtUnix != 1767323045 || p.DBFgWaiting != 2 || p.DBFgUtilization != 0.75 || p.IOFullAvg10 != 20.5 ||
		p.ManagerMemRatio != 0.5 || !p.ForegroundKnown {
		t.Fatalf("%+v", p)
	}
}

// An empty tier, and a tier from a newer hub this SDK does not know, read as L0 (fail open).
func TestHostPressureNormalizesTiers(t *testing.T) {
	for raw, want := range map[string]PressureTier{`{"retry_after_ms":5000}`: PressureL0, `{"tier":"L1","retry_after_ms":2000}`: PressureL1,
		`{"tier":"L9","retry_after_ms":5000}`: PressureL0} {
		h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) { return json.RawMessage(raw), nil })
		p, err := hostPressure(h)
		if err != nil || p.Tier != want || p.Reasons == nil {
			t.Fatalf("%s: %+v, %v", raw, p, err)
		}
		if (want == PressureL0) != (p.RetryAfterMS == 0) {
			t.Fatalf("%s: retry_after_ms %d", raw, p.RetryAfterMS)
		}
		if raw == `{"tier":"L9","retry_after_ms":5000}` && p.Reasons[len(p.Reasons)-1] != PressureReasonUnknownTier {
			t.Fatalf("%s: reasons %v", raw, p.Reasons)
		}
	}
}

// An answer that does not decode (a tier that is no string, a malformed document) is L0 with nothing to wait for,
// and the decoding error.
func TestHostPressureUndecodableAnswerIsL0(t *testing.T) {
	for _, raw := range []string{`{"tier":2,"retry_after_ms":5000}`, `{"tier":"L2","retry_after_ms":"soon"}`, `[1,2]`} {
		h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) { return json.RawMessage(raw), nil })
		p, err := hostPressure(h)
		if err == nil || p.Tier != PressureL0 || p.RetryAfterMS != 0 || p.Reasons == nil {
			t.Fatalf("%s: %+v, %v", raw, p, err)
		}
	}
}
