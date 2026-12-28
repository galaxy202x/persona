package healthhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
)

type stubToolTransport struct {
	writeHeader bool
	status      int
	body        string
	err         error
}

func (t *stubToolTransport) ServeInternalHTTP(w http.ResponseWriter, _ *http.Request, _, _ string, _ http.Header) error {
	if t.writeHeader {
		w.WriteHeader(t.status)
		_, _ = io.WriteString(w, t.body)
	}
	return t.err
}

func TestToolCompatPostReturnsTransportErrorWhenRecorderHasStatus(t *testing.T) {
	transportErr := context.DeadlineExceeded
	tr := &stubToolTransport{
		writeHeader: true,
		status:      http.StatusServiceUnavailable,
		body:        http.StatusText(http.StatusServiceUnavailable) + "\n",
		err:         transportErr,
	}
	client := NewToolCompat(tr)

	if _, err := client.InvokeNamedTool(context.Background(), Tool, "conv-1", "en", json.RawMessage(`{"action":"summary"}`)); !errors.Is(err, transportErr) {
		t.Fatalf("InvokeNamedTool error = %v, want %v", err, transportErr)
	}
	if _, err := client.SettleCard(context.Background(), NewCardActionRequest("card-1", "conv-1", "save", 1, "msg-1", true, "en")); !errors.Is(err, transportErr) {
		t.Fatalf("SettleCard error = %v, want %v", err, transportErr)
	}
	if _, err := client.WorkoutReport(context.Background(), "workout-1", "en"); !errors.Is(err, transportErr) {
		t.Fatalf("WorkoutReport error = %v, want %v", err, transportErr)
	}
}

func TestToolCompatPostReturnsTransportErrorWithoutResponseWrite(t *testing.T) {
	transportErr := errors.New("extension slot unavailable")
	tr := &stubToolTransport{
		writeHeader: false,
		err:         transportErr,
	}
	client := NewToolCompat(tr)

	if _, err := client.InvokeNamedTool(context.Background(), StrengthTool, "conv-1", "en", json.RawMessage(`{"action":"list"}`)); !errors.Is(err, transportErr) {
		t.Fatalf("InvokeNamedTool error = %v, want %v", err, transportErr)
	}
}

func TestToolCompatPostPreservesPluginHTTPErrorWhenTransportSucceeds(t *testing.T) {
	tr := &stubToolTransport{
		writeHeader: true,
		status:      http.StatusNotFound,
		body:        `{"error":"card missing","code":"not_found"}`,
	}
	client := NewToolCompat(tr)

	_, err := client.SettleCard(context.Background(), NewCardActionRequest("card-1", "conv-1", "save", 1, "msg-1", true, "en"))
	var httpErr *CompatHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("SettleCard error = %T (%v), want *CompatHTTPError", err, err)
	}
	if httpErr.Status() != http.StatusNotFound || httpErr.Error() != "card missing" {
		t.Fatalf("CompatHTTPError = status %d message %q, want 404 %q", httpErr.Status(), httpErr.Error(), "card missing")
	}
}
