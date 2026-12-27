package volc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The transcription WebSocket must reject a cross-origin browser handshake
// unless the extension explicitly opts into that origin.
func TestTranscriptionWSRejectsCrossOrigin(t *testing.T) {
	pl := testPlugin(t, Form{}, "secret-key")
	srv := httptest.NewServer(pl.Handler())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/transcription/volc/ws"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	headers := http.Header{}
	headers.Set("Origin", "https://evil.example")
	conn, res, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if conn != nil {
		_ = conn.CloseNow()
	}
	if err == nil {
		t.Fatalf("cross-origin WebSocket upgrade was accepted (status %d)", res.StatusCode)
	}
	if res == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin handshake status = %v, want 403", res)
	}
}
