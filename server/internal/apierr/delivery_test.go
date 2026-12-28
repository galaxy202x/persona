package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type completedWriteErr struct{}

func (completedWriteErr) Error() string               { return "write completed" }
func (completedWriteErr) SessionWriteCompleted() bool { return true }

func TestDeliveryFailures(t *testing.T) {
	for _, code := range []string{"node_restarting", "node_reconnecting", "machine_offline", "no_device", "assistant_offline", "busy", "conversation_busy", "compacting", "runtime_away", "handover"} {
		for data, want := range map[string]DeliveryFailure{
			"":                                   DeliveryNotReachedTransient,
			`{}`:                                 DeliveryNotReachedTransient,
			`{"delivered":"none"}`:               DeliveryNotReachedTransient,
			"   ":                                DeliveryInDoubt,
			"null":                               DeliveryInDoubt,
			"[]":                                 DeliveryInDoubt,
			"1":                                  DeliveryInDoubt,
			"true":                               DeliveryInDoubt,
			`"none"`:                             DeliveryInDoubt,
			`{bad`:                               DeliveryInDoubt,
			`{"delivered":""}`:                   DeliveryInDoubt,
			`{"delivered":"no\u006ee"}`:          DeliveryInDoubt,
			`{"delivered":"NONE"}`:               DeliveryInDoubt,
			`{"delivered":" none "}`:             DeliveryInDoubt,
			`{"delivered":"unknown"}`:            DeliveryInDoubt,
			`{"delivered":"yes"}`:                DeliveryInDoubt,
			`{"delivered":false}`:                DeliveryInDoubt,
			`{"delivered":null}`:                 DeliveryInDoubt,
			`{"delivered":1}`:                    DeliveryInDoubt,
			`{"delivered":"none","ok":true}`:     DeliveryInDoubt,
			`{"delivered":"none","queued":true}`: DeliveryInDoubt,
			`{"delivered":"none","held":true}`:   DeliveryInDoubt,
			`{"delivered":"none","waits_on_computer":true}`:  DeliveryInDoubt,
			`{"delivered":"none","compact_after_turn":true}`: DeliveryInDoubt,
			`{"delivered":"none","compacted":true}`:          DeliveryInDoubt,
			`{"delivered":"none","duplicate":true}`:          DeliveryInDoubt,
			`{"queued":true}`:                                DeliveryInDoubt,
		} {
			err := &rpc.Error{Code: code, Data: json.RawMessage(data)}
			if got := ClassifyDeliveryError(fmt.Errorf("wrapped: %w", err)); got != want {
				t.Errorf("%s %s: got %v, want %v", code, data, got, want)
			}
		}
	}
	for _, code := range []string{devicewire.CodeDeadline, devicewire.CodeNodeClosed} {
		for data, want := range map[string]DeliveryFailure{
			"":                                       DeliveryInDoubt,
			`{}`:                                     DeliveryInDoubt,
			"   ":                                    DeliveryInDoubt,
			"null":                                   DeliveryInDoubt,
			`{"delivered":""}`:                       DeliveryInDoubt,
			`{"delivered":"no\u006ee"}`:              DeliveryInDoubt,
			`{"delivered":null}`:                     DeliveryInDoubt,
			`{"delivered":1}`:                        DeliveryInDoubt,
			`{"delivered":"unknown"}`:                DeliveryInDoubt,
			`{"delivered":"none"}`:                   DeliveryNotReachedTransient,
			`{"delivered":"none","retryable":true}`:  DeliveryNotReachedTransient,
			`{"delivered":"none","retryable":false}`: DeliveryPermanentRefusal,
			`{"delivered":"none","queued":true}`:     DeliveryInDoubt,
		} {
			err := &rpc.Error{Code: code, Data: json.RawMessage(data)}
			if got := ClassifyDeliveryError(err); got != want {
				t.Errorf("%s %s: got %v, want %v", code, data, got, want)
			}
		}
	}
	for want, cases := range map[DeliveryFailure][]error{
		DeliveryNotReachedTransient: {
			ErrOffline, ErrReconnecting, fmt.Errorf("wrapped: %w", ErrReconnecting), rpc.ErrSuspended,
			rpc.NotSent(context.DeadlineExceeded),
			rpc.NotSent(&rpc.Error{Code: rpc.CodeLimitExceeded, Data: json.RawMessage(`{"delivered":"none","not_dispatched":true}`)}),
			rpc.NotSent(&rpc.Error{Code: "custom_refusal"}),
		},
		DeliveryInDoubt: {
			context.DeadlineExceeded, io.EOF, rpc.NotSent(rpc.ErrDropped),
			rpc.NotSent(completedWriteErr{}),
			rpc.NotSent(&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"unknown"}`)}),
			rpc.NotSent(&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":null}`)}),
			rpc.NotSent(&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":""}`)}),
			rpc.NotSent(&rpc.Error{Code: "busy", Data: json.RawMessage("null")}),
			rpc.NotSent(&rpc.Error{Code: "busy", Data: json.RawMessage("   ")}),
			errors.Join(&rpc.Error{Code: "busy"}, rpc.ErrDropped),
			&rpc.Error{Code: assistantwire.CodeChannelSendInDoubt},
			&rpc.Error{Code: assistantwire.CodeChannelStartEpoch},
			&rpc.Error{Code: assistantwire.CodeDeliveryUnknown},
			&rpc.Error{Code: proto.CodeStartOutcomeUnknown},
			&rpc.Error{Code: proto.CodeEchoUnconfirmed},
			rpc.NotSent(&rpc.Error{Code: assistantwire.CodeDeliveryUnknown}),
		},
		DeliveryPermanentRefusal: {
			rpc.NotSent(rpc.ErrMessageTooLarge),
			&rpc.Error{Code: "conversation_deleted"}, &rpc.Error{Code: "client_msg_id_reused"},
			&rpc.Error{Code: "forbidden"}, errors.New("HTTP 409"),
		},
	} {
		for _, err := range cases {
			if got := ClassifyDeliveryError(err); got != want {
				t.Errorf("%#v: got %v, want %v", err, got, want)
			}
		}
	}
}

func TestHasInDoubtEvidenceCodes(t *testing.T) {
	for _, code := range []string{
		assistantwire.CodeChannelSendInDoubt,
		assistantwire.CodeChannelStartEpoch,
		assistantwire.CodeDeliveryUnknown,
		proto.CodeStartOutcomeUnknown,
		proto.CodeEchoUnconfirmed,
	} {
		err := rpc.NotSent(&rpc.Error{Code: code})
		if !HasInDoubtEvidence(err) {
			t.Errorf("HasInDoubtEvidence(%s) = false, want true", code)
		}
	}
	if HasInDoubtEvidence(&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"none"}`)}) {
		t.Error("clean busy refusal must not report in-doubt evidence")
	}
}

func TestNodeSendErrorProtectsInDoubtEvidence(t *testing.T) {
	for _, err := range []error{
		errors.Join(ErrReconnecting, rpc.ErrDropped),
		errors.Join(ErrReconnecting, &rpc.Error{Code: assistantwire.CodeDeliveryUnknown}),
		errors.Join(ErrOffline, rpc.ErrDropped),
		errors.Join(ErrOffline, &rpc.Error{Code: proto.CodeStartOutcomeUnknown}),
		&rpc.Error{Code: "node_reconnecting", Data: json.RawMessage(`{"delivered":""}`)},
		&rpc.Error{Code: "machine_offline", Data: json.RawMessage("null")},
		&rpc.Error{Code: "no_device", Data: json.RawMessage("   ")},
		&rpc.Error{Code: "machine_offline", Data: json.RawMessage(`{"delivered":"no\u006ee"}`)},
	} {
		_, body := NodeSendError(httptest.NewRecorder(), err)
		if body["delivered"] != "unknown" || body["retryable"] != false {
			t.Errorf("NodeSendError(%v): delivered=%v retryable=%v, want unknown/false", err, body["delivered"], body["retryable"])
		}
	}
	for _, err := range []error{
		ErrReconnecting,
		ErrOffline,
		&rpc.Error{Code: "node_reconnecting", Data: json.RawMessage(`{"delivered":"none"}`)},
		&rpc.Error{Code: "machine_offline"},
	} {
		status, body := NodeSendError(httptest.NewRecorder(), err)
		if status != http.StatusServiceUnavailable || body["delivered"] != "none" || body["retryable"] != true {
			t.Errorf("clean NodeSendError(%v): status=%d delivered=%v retryable=%v", err, status, body["delivered"], body["retryable"])
		}
	}
	for _, tc := range []struct {
		err           error
		wantDelivered string
		wantRetryable bool
	}{
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":""}`)}, "unknown", false},
		{&rpc.Error{Code: "node_restarting", Data: json.RawMessage("null")}, "unknown", false},
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"none"}`)}, "none", true},
	} {
		status, body := NodeSendError(httptest.NewRecorder(), tc.err)
		if status != http.StatusConflict || body["delivered"] != tc.wantDelivered || body["retryable"] != tc.wantRetryable {
			t.Errorf("busy NodeSendError(%v): status=%d delivered=%v retryable=%v, want 409 %s/%v", tc.err, status, body["delivered"], body["retryable"], tc.wantDelivered, tc.wantRetryable)
		}
	}
}

func TestRestartingAndHeldNotWritten(t *testing.T) {
	for data, want := range map[string]bool{
		"": true, `{"delivered":"none"}`: true,
		`{"delivered":"yes"}`: false, `{"delivered":"unknown"}`: false,
		`{"queued":true}`: false, `{"delivered":null}`: false,
	} {
		err := &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(data)}
		if IsRestartingRefusal(err) != want || IsHeldNotWritten(err) != want {
			t.Errorf("restart %s: restarting=%v held=%v, want %v", data, IsRestartingRefusal(err), IsHeldNotWritten(err), want)
		}
	}
	if IsHeldNotWritten(&rpc.Error{Code: "busy"}) {
		t.Error("busy refusal must not be treated as held-not-written")
	}
	if IsHeldNotWritten(rpc.ErrNotWritten) || IsHeldNotWritten(rpc.ErrClosed) || IsHeldNotWritten(rpc.NotSent(rpc.ErrDropped)) {
		t.Error("ambiguous transport error must not be treated as held-not-written")
	}
	if !IsHeldNotWritten(ErrOffline) || !IsHeldNotWritten(rpc.NotSent(rpc.ErrClosed)) || !IsHeldNotWritten(rpc.ErrSuspended) {
		t.Error("offline/not-sent/suspended must be eligible for holding")
	}
}
