package main

import (
	"net/http"
	"testing"
)

// TestNewClientBoundsTLSHandshake ensures the custom transport sets a positive
// TLS handshake timeout. A zero value would mean the handshake can hang
// indefinitely; the whole-request client timeout must not be relied on for that.
func TestNewClientBoundsTLSHandshake(t *testing.T) {
	client := newClient(func(string) (string, bool) { return "", false })
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport has type %T, want *http.Transport", client.Transport)
	}
	if transport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("TLSHandshakeTimeout = %v, want a positive duration", transport.TLSHandshakeTimeout)
	}
	if transport.ResponseHeaderTimeout <= 0 {
		t.Fatalf("ResponseHeaderTimeout = %v, want the existing positive bound to be preserved", transport.ResponseHeaderTimeout)
	}
	if transport.MaxIdleConnsPerHost != 2 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want existing value 2", transport.MaxIdleConnsPerHost)
	}
	if transport.Proxy == nil {
		t.Fatal("Proxy must be preserved")
	}
}
