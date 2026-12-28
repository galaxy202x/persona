package bot

import (
	"errors"
	"net/http"
	"testing"

	"pgregory.net/rapid"
)

// T12 classification property: an error after dispatch is either definitively not accepted (the same ref
// may be retried) or its outcome is unknown (never resend). Only clear rejections and rate limits are
// retryable; server errors, "message being sent" and transport failures are unknown.
func TestSendOutcomeClassificationProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		status := pick(t,
			http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable)
		code := pick(t, 0, 99991400, 230020, codeMessageBeingSent, 230001)
		transport := rapid.Bool().Draw(t, "transport")

		err := error(&platformError{status: status, code: code, transport: transport})
		if transport {
			err = &platformError{transport: true}
		}
		state, _ := classifySendError(err)

		wantUnknown := transport || status >= 500 || code == codeMessageBeingSent
		wantFailed := !wantUnknown
		switch state {
		case segUnknown:
			if !wantUnknown {
				t.Fatalf("status=%d code=%d transport=%v classified unknown but should be definite", status, code, transport)
			}
		case segFailed:
			if !wantFailed {
				t.Fatalf("status=%d code=%d transport=%v classified failed but outcome may be unknown", status, code, transport)
			}
		default:
			t.Fatalf("unexpected state %q", state)
		}
	})
}

func TestClassificationDoesNotSwallowUnknownErrors(t *testing.T) {
	state, _ := classifySendError(errors.New("boom"))
	if state != segUnknown {
		t.Fatalf("plain error = %q, want unknown", state)
	}
}
