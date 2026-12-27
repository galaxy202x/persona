package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestModelCallErrorAddsHTTPStatusData(t *testing.T) {
	for _, tc := range []struct {
		name            string
		status          int
		body            string
		wantExplanation string
	}{
		{
			name:   "bad request",
			status: http.StatusBadRequest,
			body:   `{"error":{"code":"future_code","message":"synthetic bad request"}}`,
		},
		{
			name:            "context too long",
			status:          http.StatusBadRequest,
			body:            `{"type":"error","code":"context_length_exceeded","message":"synthetic context too long"}`,
			wantExplanation: "context window",
		},
		{
			name:            "model unavailable",
			status:          http.StatusNotFound,
			body:            `{"error":{"code":"model_not_found","message":"synthetic missing model"}}`,
			wantExplanation: "gateway is reachable",
		},
		{
			name:   "payload too large",
			status: http.StatusRequestEntityTooLarge,
			body:   `{"error":{"code":"request_too_large","message":"synthetic payload too large"}}`,
		},
		{
			name:   "unprocessable",
			status: http.StatusUnprocessableEntity,
			body:   `{"error":{"code":"invalid_request","message":"synthetic unprocessable request"}}`,
		},
		{
			// A recognized non-limit code keeps the HTTP error instead of turning a 429 into model_paused.
			name:   "rate limit response with a non-limit code",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"code":"unsupported_endpoint","message":"synthetic rate limited"}}`,
		},
		{
			name:   "service unavailable response with a non-limit code",
			status: http.StatusServiceUnavailable,
			body:   `{"error":{"code":"unsupported_endpoint","message":"synthetic unavailable"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer gw.Close()

			client := ai.New(ai.Config{BaseURL: gw.URL, APIKey: "synthetic-key", Model: "synthetic-model"})
			_, callErr := client.Chat(context.Background(), ai.Request{
				Messages:  []ai.Message{{Role: ai.RoleUser, Content: "hello"}},
				MaxTokens: 16,
			})
			if callErr == nil {
				t.Fatal("the synthetic upstream failure produced no error")
			}
			if got := ai.HTTPStatus(callErr); got != tc.status {
				t.Fatalf("ai.HTTPStatus(%v) = %d, want %d", callErr, got, tc.status)
			}
			if a := attemptOf("synthetic-model", callErr); a.HTTPStatus != tc.status {
				t.Fatalf("attemptOf direct ai error = %+v, want http_status %d", a, tc.status)
			}

			err := ModelCallError(context.Background(), i18n.En, callErr)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != assistantwire.CodeModelFailed {
				t.Fatalf("ModelCallError = %v, want %s", err, assistantwire.CodeModelFailed)
			}
			if tc.wantExplanation != "" && !strings.Contains(re.Message, tc.wantExplanation) {
				t.Fatalf("message %q does not contain %q", re.Message, tc.wantExplanation)
			}
			var failed assistantwire.ModelFailed
			if len(re.Data) == 0 {
				t.Fatalf("model_failed carried no data: %+v", re)
			}
			if err := json.Unmarshal(re.Data, &failed); err != nil {
				t.Fatalf("data %s: %v", re.Data, err)
			}
			if failed.HTTPStatus != tc.status || string(re.Data) != fmt.Sprintf(`{"http_status":%d}`, tc.status) {
				t.Fatalf("data = %s, want only http_status %d", re.Data, tc.status)
			}
		})
	}
}

func TestModelCallErrorOmitsDataWithoutHTTPStatus(t *testing.T) {
	cause := errors.New("connection reset")
	err := ModelCallError(context.Background(), i18n.En, cause)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeModelFailed {
		t.Fatalf("ModelCallError = %v, want %s", err, assistantwire.CodeModelFailed)
	}
	if len(re.Data) != 0 {
		t.Fatalf("non-HTTP failure acquired data %s", re.Data)
	}
	if re.Message != "model.complete: connection reset" {
		t.Fatalf("message changed: %q", re.Message)
	}
}

func TestAttemptOfReadsModelFailedHTTPStatus(t *testing.T) {
	data, _ := json.Marshal(assistantwire.ModelFailed{HTTPStatus: 429})
	a := attemptOf("m-http", &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "failed", Data: data})
	if a.Code != assistantwire.CodeModelFailed || a.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("attempt = %+v, want http_status 429", a)
	}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"no data", &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "empty"}},
		{"empty object", &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "empty", Data: json.RawMessage(`{}`)}},
		{"malformed", &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "empty", Data: json.RawMessage(`{"http_status":"429"}`)}},
		{"another code", &rpc.Error{Code: assistantwire.CodeModelPaused, Message: "held", Data: data}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if a := attemptOf("m", tc.err); a.HTTPStatus != 0 {
				t.Fatalf("attempt = %+v, want no http_status", a)
			}
		})
	}
}

func TestSingleCandidateHTTPStatusKeepsErrorData(t *testing.T) {
	s, _, _ := extensionModelService(t, "unused")
	candidateGateways(t, s, map[string]string{"m-fail": "fail"})
	_, err := completeAs(s, "kb-curator", `{"messages":[{"role":"user","content":"hi"}],"models":["m-fail"]}`)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeModelFailed {
		t.Fatalf("error = %v, want model_failed", err)
	}
	var failed assistantwire.ModelFailed
	if err := json.Unmarshal(re.Data, &failed); err != nil || failed.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("data %s (%v), want http_status 400", re.Data, err)
	}
}
