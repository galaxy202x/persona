package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestBeforeDeviceDispatch(t *testing.T) {
	if got := BeforeDeviceDispatch(t.Context(), nil); got != nil {
		t.Fatalf("nil error = %v, want nil", got)
	}
	plain := BeforeDeviceDispatch(t.Context(), errors.New("transient store read failure"))
	if !buswire.NotDispatched(plain) {
		t.Fatalf("plain error = %v, want buswire.NotDispatched", plain)
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	deadlineErr := BeforeDeviceDispatch(expired, context.DeadlineExceeded)
	var re *rpc.Error
	if !errors.As(deadlineErr, &re) || re.Code != devicewire.CodeDeadline || !buswire.NotDispatched(deadlineErr) {
		t.Fatalf("expired deadline error = %v, want %s + buswire.NotDispatched", deadlineErr, devicewire.CodeDeadline)
	}
	busy := BeforeDeviceDispatch(t.Context(), &rpc.Error{
		Code:    "busy",
		Message: "busy",
		Data:    json.RawMessage(`{"delivered":"none","retryable":true}`),
	})
	if !buswire.NotDispatched(busy) {
		t.Fatalf("busy error = %v, want buswire.NotDispatched", busy)
	}
	unknown := BeforeDeviceDispatch(t.Context(), &rpc.Error{
		Code: "in_doubt",
		Data: json.RawMessage(`{"delivered":"unknown"}`),
	})
	if buswire.NotDispatched(unknown) {
		t.Fatalf("unknown delivery error must not become not_dispatched: %v", unknown)
	}
}

func TestFinishLogicalError(t *testing.T) {
	pre := FinishLogicalError(errors.New("lease lost"), false, false)
	if !errors.Is(pre, rpc.ErrNotSent) || !buswire.NotDispatched(DispatchError(t.Context(), pre)) {
		t.Fatalf("pre-dispatch no-side-effect error = %v, want not_dispatched", pre)
	}
	post := FinishLogicalError(errors.New("transport lost"), true, false)
	if errors.Is(post, rpc.ErrNotSent) || buswire.NotDispatched(DispatchError(t.Context(), post)) {
		t.Fatalf("post-dispatch error must stay unknown: %v", post)
	}
	nested := rpc.NotSent(&rpc.Error{
		Code:    rpc.CodeLimitExceeded,
		Message: "inbound limit",
		Data:    json.RawMessage(`{"delivered":"none","not_dispatched":true}`),
	})
	afterSideEffect := FinishLogicalError(nested, false, true)
	if errors.Is(afterSideEffect, rpc.ErrNotSent) || buswire.NotDispatched(afterSideEffect) || buswire.NotDispatched(DispatchError(t.Context(), afterSideEffect)) || !buswire.DeliveredUnknown(afterSideEffect) {
		t.Fatalf("nested not_dispatched after side effect must stay unknown: %v", afterSideEffect)
	}
	// The computer's answer to the send itself says whether the message is there.
	for data, want := range map[string]string{
		`{"delivered":"none","launcher":"gw"}`:       "none",
		`{"delivered":"none","not_dispatched":true}`: "none",
		`{"delivered":"unknown"}`:                    "unknown",
		`{"launcher":"gw"}`:                          "unknown",
		`not json`:                                   "unknown",
	} {
		answered := FinishLogicalError(&rpc.Error{Code: "launcher_missing", Message: "gone", Data: json.RawMessage(data)}, true, true)
		if got := callerror.Delivered(answered); got != want || errors.Is(answered, rpc.ErrNotSent) || buswire.NotDispatched(answered) {
			t.Errorf("answered %s: delivered %q (%v), want %q", data, got, answered, want)
		}
	}
	for _, code := range []string{devicewire.CodeMachineOffline, devicewire.CodeNodeReconnecting, devicewire.CodeNoDevice} {
		afterRestore := FinishLogicalError(&rpc.Error{Code: code, Message: code}, true, true)
		if errors.Is(afterRestore, rpc.ErrNotSent) || buswire.NotDispatched(afterRestore) || !buswire.DeliveredUnknown(afterRestore) {
			t.Fatalf("%s after side effect must encode delivered:unknown, got %v", code, afterRestore)
		}
	}
}
