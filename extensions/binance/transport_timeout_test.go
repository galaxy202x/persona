package main

import (
	"net/http"
	"testing"
)

// The hub notifier uses a self-built transport; a missing handshake timeout
// would pin a worker goroutine on a half-open TLS handshake.
func TestHubNotifierTransportBoundsTLSHandshake(t *testing.T) {
	notifier := newHubNotifier("https://example.com", "token")
	transport, ok := notifier.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport type = %T, want *http.Transport", notifier.http.Transport)
	}
	if transport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("TLSHandshakeTimeout = %v, want a positive duration", transport.TLSHandshakeTimeout)
	}
}
