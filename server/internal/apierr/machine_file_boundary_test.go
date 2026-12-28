package apierr

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMachineFileBoundaryMapsToForbiddenNonRetryable(t *testing.T) {
	refusal := &rpc.Error{
		Code:    proto.CodeMachineFileBoundary,
		Message: "this path holds secrets and is not readable remotely",
	}
	rec := httptest.NewRecorder()
	Call(rec, refusal)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("Call status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON body %q: %v", rec.Body.String(), err)
	}
	if body["code"] != proto.CodeMachineFileBoundary {
		t.Fatalf("code = %v, want %q", body["code"], proto.CodeMachineFileBoundary)
	}
	if body["retryable"] != false {
		t.Fatalf("retryable = %v, want false", body["retryable"])
	}
}
