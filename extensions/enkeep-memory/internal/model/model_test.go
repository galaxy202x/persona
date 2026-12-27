package model

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRefused(t *testing.T) {
	for msg, want := range map[string]bool{
		"model.complete: ai: the model declined to answer":           true,
		"model.complete: upstream stop_reason refusal":               true,
		"model.complete: finish_reason content_filter":               true,
		"model.complete: dial tcp 127.0.0.1:443: connection refused": false,
		"model.complete: 529 overloaded":                             false,
		`model.complete: ai: HTTP 400: {"error":{"message":"the request was rejected as invalid","type":"invalid_request_error"}}`: true,
	} {
		if got := refused(msg); got != want {
			t.Errorf("refused(%q) = %v, want %v", msg, got, want)
		}
	}
}

func TestFromInvalidOutput(t *testing.T) {
	r, ok := fromInvalidOutput([]byte(`{"problem":"$.observations[0]: missing \"facet\"","text":"{\"observations\":[{}]}","usage":{"input_tokens":10,"output_tokens":5}}`))
	if !ok || r.Text != `{"observations":[{}]}` || r.InTokens != 10 || r.OutTokens != 5 || r.Nonconforming == "" {
		t.Fatalf("reply: %+v %v", r, ok)
	}
	if _, ok := fromInvalidOutput([]byte(`{"problem":"empty","text":""}`)); ok {
		t.Fatal("an empty reply is not taken")
	}
	if _, ok := fromInvalidOutput(nil); ok {
		t.Fatal("no data is not a reply")
	}
}

func TestClassifyUpstreamErrorByHTTPStatusAndData(t *testing.T) {
	// Structured http_status in Data takes precedence over message text.
	err429Data := ClassifyUpstreamError(wire.ModelErrorCodeModelFailed, "quota exhausted", json.RawMessage(`{"http_status":429}`), []string{"m1"})
	if !errors.Is(err429Data, ErrRateLimited) || !errors.Is(err429Data, ErrUnavailable) {
		t.Fatalf("structured 429 = %v, want ErrRateLimited+ErrUnavailable", err429Data)
	}
	if cause, ok := SplitCauseOf(err429Data); ok {
		t.Fatalf("structured 429 must not be splittable, got cause=%q", cause)
	}
	err413Data := ClassifyUpstreamError(wire.ModelErrorCodeModelFailed, "request too large", json.RawMessage(`{"http_status":413}`), []string{"m1"})
	if cause, ok := SplitCauseOf(err413Data); !ok || cause != SplitCauseInput || !errors.Is(err413Data, ErrInputRejected) {
		t.Fatalf("structured 413 = (%v, cause=%q, ok=%v), want SplitCauseInput", err413Data, cause, ok)
	}
	if got := SplitModels(err413Data); !slices.Equal(got, []string{"m1"}) {
		t.Fatalf("SplitModels(413) = %v, want [m1]", got)
	}

	// Fallback to "HTTP <code>" tag from hub message.
	err429Msg := ClassifyUpstreamError(wire.ModelErrorCodeModelFailed, "model.complete: ai: HTTP 429: too many requests", nil, []string{"m1"})
	if !errors.Is(err429Msg, ErrRateLimited) || !errors.Is(err429Msg, ErrUnavailable) {
		t.Fatalf("HTTP 429 message = %v, want ErrRateLimited+ErrUnavailable", err429Msg)
	}
	for _, tc := range []struct {
		name   string
		code   string
		msg    string
		status int
	}{
		{"http_413", wire.ModelErrorCodeModelFailed, "model.complete: ai: HTTP 413: payload too large", 413},
		{"http_400", wire.ModelErrorCodeModelFailed, "model.complete: ai: HTTP 400: bad payload", 400},
		{"http_422", wire.ModelErrorCodeModelFailed, "model.complete: ai: HTTP 422: unprocessable entity", 422},
		{"invalid_params", wire.ModelErrorCodeInvalidParams, "invalid request shape", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyUpstreamError(tc.code, tc.msg, nil, []string{"m1"})
			var ie *InputError
			if !errors.As(got, &ie) || !errors.Is(got, ErrInputRejected) || ie.StatusCode != tc.status {
				t.Fatalf("%s = %v, want *InputError(status=%d)", tc.name, got, tc.status)
			}
			if cause, ok := SplitCauseOf(got); !ok || cause != SplitCauseInput {
				t.Fatalf("%s SplitCauseOf = (%q, %v), want (%q, true)", tc.name, cause, ok, SplitCauseInput)
			}
		})
	}

	// 502/503, model_not_found, and legacy error text without an HTTP status stay unclassified.
	for _, msg := range []string{
		"model.complete: ai: HTTP 502: bad gateway",
		"model.complete: ai: HTTP 503: backend down",
		"model.complete: ai: HTTP 400: model_not_found",
		"model.complete: ai: upstream closed stream unexpectedly",
		"dial tcp 127.0.0.1:443: connection reset by peer",
	} {
		if got := ClassifyUpstreamError(wire.ModelErrorCodeModelFailed, msg, nil, []string{"m1"}); got != nil {
			t.Fatalf("ClassifyUpstreamError(%q) = %v, want nil", msg, got)
		}
	}
}

func TestHubLegacyAndRouteHTTPStatusClassification(t *testing.T) {
	ctx := context.Background()
	req := Request{Step: "daily", Tier: Small, System: "sys", User: "hello"}

	// Legacy Hub path (no Route).
	for _, tc := range []struct {
		name     string
		err      *ext.Error
		wantRL   bool
		wantIn   bool
		wantRef  bool
		wantCode int
	}{
		{"legacy_429_data", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "busy", Data: json.RawMessage(`{"http_status":429}`)}, true, false, false, 429},
		{"legacy_413_msg", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "model.complete: ai: HTTP 413: payload too large"}, false, true, false, 413},
		{"legacy_400_msg", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "model.complete: ai: HTTP 400: invalid input"}, false, true, false, 400},
		{"legacy_422_msg", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "model.complete: ai: HTTP 422: unprocessable"}, false, true, false, 422},
		{"legacy_400_refusal", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "model.complete: ai: HTTP 400: rejected as invalid"}, false, false, true, 0},
		{"legacy_502_msg", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "model.complete: ai: HTTP 502: bad gateway"}, false, false, false, 0},
		{"legacy_no_status", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "model.complete: ai: upstream timeout"}, false, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := Hub{call: func(context.Context, any, any) error { return tc.err }}
			_, err := h.Complete(ctx, req)
			if err == nil {
				t.Fatal("expected error")
			}
			if got := errors.Is(err, ErrRateLimited); got != tc.wantRL {
				t.Fatalf("ErrRateLimited = %v, want %v (err=%v)", got, tc.wantRL, err)
			}
			if got := errors.Is(err, ErrInputRejected); got != tc.wantIn {
				t.Fatalf("ErrInputRejected = %v, want %v (err=%v)", got, tc.wantIn, err)
			}
			if got := errors.Is(err, ErrRefused); got != tc.wantRef {
				t.Fatalf("ErrRefused = %v, want %v (err=%v)", got, tc.wantRef, err)
			}
			if tc.wantIn {
				var ie *InputError
				if !errors.As(err, &ie) || ie.StatusCode != tc.wantCode {
					t.Fatalf("InputError status = %v, want %d", err, tc.wantCode)
				}
			}
		})
	}

	// Routed Hub path with single and multi-candidate failures.
	mkMulti := func(atts ...attempt) *ext.Error {
		b, _ := json.Marshal(candidatesFailed{Attempts: atts})
		return &ext.Error{Code: codeCandidatesFailed, Message: "all candidates failed", Data: b}
	}
	for _, tc := range []struct {
		name   string
		err    *ext.Error
		wantRL bool
		wantIn bool
	}{
		{"route_429_and_502", mkMulti(
			attempt{Model: "m1", Code: wire.ModelErrorCodeModelFailed, Message: "ai: HTTP 429: rate limit"},
			attempt{Model: "m2", Code: wire.ModelErrorCodeModelFailed, Message: "ai: HTTP 502: bad gateway"},
		), true, false},
		{"route_429_and_not_offered", mkMulti(
			attempt{Model: "m1", Code: wire.ModelErrorCodeModelFailed, Message: "ai: HTTP 429: rate limit"},
			attempt{Model: "m2", Code: wire.ModelErrorCodeModelUnavailable, Message: "not offered"},
		), true, false},
		{"route_413_and_not_offered", mkMulti(
			attempt{Model: "m1", Code: wire.ModelErrorCodeModelFailed, Message: "ai: HTTP 413: payload too large"},
			attempt{Model: "m2", Code: wire.ModelErrorCodeModelUnavailable, Message: "not offered"},
		), false, true},
		{"route_400_and_502_transient", mkMulti(
			attempt{Model: "m1", Code: wire.ModelErrorCodeModelFailed, Message: "ai: HTTP 400: bad payload"},
			attempt{Model: "m2", Code: wire.ModelErrorCodeModelFailed, Message: "ai: HTTP 502: bad gateway"},
		), false, false},
		{"route_single_data_429", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "quota", Data: json.RawMessage(`{"http_status":429}`)}, true, false},
		{"route_single_502", &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "ai: HTTP 502: bad gateway"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &Route{Short: "m1", Fallback: []string{"m2"}}
			h := Hub{Route: rt, call: func(context.Context, any, any) error { return tc.err }}
			_, err := h.Complete(ctx, req)
			if err == nil {
				t.Fatal("expected error")
			}
			if got := errors.Is(err, ErrRateLimited); got != tc.wantRL {
				t.Fatalf("ErrRateLimited = %v, want %v (err=%v)", got, tc.wantRL, err)
			}
			if got := errors.Is(err, ErrInputRejected); got != tc.wantIn {
				t.Fatalf("ErrInputRejected = %v, want %v (err=%v)", got, tc.wantIn, err)
			}
		})
	}
}
