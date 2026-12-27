package voice

import (
	"net/http"
	"testing"
)

func TestDirectClientBoundsTLSHandshake(t *testing.T) {
	transport, ok := directClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport type = %T, want *http.Transport", directClient.Transport)
	}
	if transport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("TLSHandshakeTimeout = %v, want a positive duration", transport.TLSHandshakeTimeout)
	}
}

func TestTTSHTTPClientBoundsTLSHandshake(t *testing.T) {
	client := newTTSHTTPClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport type = %T, want *http.Transport", client.Transport)
	}
	if transport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("TLSHandshakeTimeout = %v, want a positive duration", transport.TLSHandshakeTimeout)
	}
}
