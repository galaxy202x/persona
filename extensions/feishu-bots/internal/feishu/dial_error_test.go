package feishu

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestSanitizeDialErrorBoundsAndRedacts(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header: http.Header{
			"Handshake-Status": []string{"514\r\nInjected"},
			"Handshake-Msg":    []string{"retry\x00 wss://u:p@example.com/ws?ticket=secret-tok&access_key=k123 /path?ticket=secret-tok " + strings.Repeat("中", 60)},
		},
	}
	got := sanitizeDialError(errors.New("expected status 101 but got 403"), resp)
	msg := got.Error()
	if !strings.HasPrefix(msg, "handshake: ") {
		t.Fatalf("got %q, want handshake prefix", msg)
	}
	detail := strings.TrimPrefix(msg, "handshake: ")
	if len(detail) > maxHandshakeHeaderBytes {
		t.Fatalf("handshake detail length = %d, want <= %d: %q", len(detail), maxHandshakeHeaderBytes, detail)
	}
	if !utf8.ValidString(detail) {
		t.Fatalf("handshake detail split UTF-8 rune: %q", detail)
	}
	for _, r := range msg {
		if unicode.IsControl(r) {
			t.Fatalf("handshake error contains control rune %U: %q", r, msg)
		}
	}
	for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "u:p"} {
		if strings.Contains(msg, forbidden) {
			t.Errorf("handshake error leaked %q: %q", forbidden, msg)
		}
	}
	if !strings.Contains(msg, "514") || !strings.Contains(msg, "wss://example.com/ws") {
		t.Errorf("handshake error lost status or sanitized URL: %q", msg)
	}

	canceled := sanitizeDialError(&url.Error{Op: "Get", URL: "wss://u:p@example.com/ws?ticket=x", Err: context.Canceled}, resp)
	if !errors.Is(canceled, context.Canceled) {
		t.Fatalf("handshake error lost context.Canceled: %v", canceled)
	}

	controlOnly := &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header:     http.Header{"Handshake-Status": []string{"\r\n\t\x00"}},
	}
	joined := errors.Join(
		&url.Error{Op: "Get", URL: "https://u:p@example.com/ws?access_key=k123", Err: errors.New("upstream rejected")},
		context.DeadlineExceeded,
	)
	fallback := sanitizeDialError(joined, controlOnly)
	fmsg := fallback.Error()
	if !strings.HasPrefix(fmsg, "dial: HTTP 503:") {
		t.Fatalf("got %q, want dial HTTP 503 prefix", fmsg)
	}
	for _, forbidden := range []string{"k123", "access_key=", "u:p"} {
		if strings.Contains(fmsg, forbidden) {
			t.Fatalf("fallback dial error leaked %q: %q", forbidden, fmsg)
		}
	}
	if !errors.Is(fallback, context.DeadlineExceeded) {
		t.Fatal("fallback error lost errors.Is(context.DeadlineExceeded)")
	}
}
