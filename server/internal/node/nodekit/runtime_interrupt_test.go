package nodekit

import (
	"errors"
	"testing"
)

func TestRuntimeInterruptParams(t *testing.T) {
	if got := InterruptParams("agy-1", true); got["session_id"] != "agy-1" || got["interactive"] != true || got["source"] != nil || got["reason"] != nil {
		t.Fatalf("interactive params = %v", got)
	}
	if got := InterruptParams("agy-1", false); got["session_id"] != "agy-1" || got["interactive"] != nil || got["source"] != nil || got["reason"] != nil {
		t.Fatalf("programmatic params = %v, want no interactive/source/reason fields", got)
	}
	got := InterruptParams("agy-1", true, "user_interrupt", "interactive stop\ninjected")
	if got["source"] != "user_interrupt" || got["reason"] != "interactive_stop_injected" {
		t.Fatalf("annotated params = %v", got)
	}
}

func TestResolveCancelAndInterruptMeta(t *testing.T) {
	if s, r := ResolveInterruptMeta(true); s != "user_interrupt" || r != "interactive_stop" {
		t.Fatalf("interactive defaults = (%q, %q)", s, r)
	}
	if s, r := ResolveInterruptMeta(false); s != "rpc_interrupt" || r != "interrupt" {
		t.Fatalf("programmatic defaults = (%q, %q)", s, r)
	}
	if s, r := ResolveInterruptMeta(false, " steer ", "line1\nline2"); s != "steer" || r != "line1_line2" {
		t.Fatalf("sanitized override = (%q, %q)", s, r)
	}
	if got := DefaultSourceReason(nil, "assistant_interrupt", "stop"); len(got) != 2 || got[0] != "assistant_interrupt" || got[1] != "stop" {
		t.Fatalf("DefaultSourceReason(nil) = %v", got)
	}
	if got := DefaultSourceReason([]string{"a2a_urgent", "urgent_delivery"}, "assistant_interrupt", "stop"); len(got) != 2 || got[0] != "a2a_urgent" {
		t.Fatalf("DefaultSourceReason(explicit) = %v", got)
	}
}

func TestRuntimeInterruptAnswer(t *testing.T) {
	if got := InterruptAnswer(errors.New("no runtime"), false); got != nil {
		t.Fatalf("error answer = %v, want nil", got)
	}
	settled, ok := InterruptAnswer(nil, true).(map[string]any)
	if !ok || settled["ok"] != true || settled["settled"] != true || settled["state"] != nil {
		t.Fatalf("settled answer = %v", settled)
	}
	cancelling, ok := InterruptAnswer(nil, false).(map[string]any)
	if !ok || cancelling["ok"] != true || cancelling["state"] != "cancelling" || cancelling["settled"] != nil {
		t.Fatalf("cancelling answer = %v", cancelling)
	}
}

func TestCancelledTurnEnds(t *testing.T) {
	for _, tc := range []struct {
		name               string
		cancelled, working bool
		want               bool
	}{
		{"no acknowledged cancel", false, true, false},
		{"cancel still working", true, true, false},
		{"cancel on a non-working status", true, false, true},
	} {
		if got := CancelledTurnEnds(tc.cancelled, tc.working); got != tc.want {
			t.Errorf("%s: CancelledTurnEnds(%v, %v) = %v, want %v", tc.name, tc.cancelled, tc.working, got, tc.want)
		}
	}
}
