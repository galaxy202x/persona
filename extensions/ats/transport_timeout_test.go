package main

import (
	"net/http"
	"testing"
	"time"
)

func TestModelsProbeClientBoundsTLSHandshake(t *testing.T) {
	client := newModelsProbeClient(time.Second)
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport type = %T, want *http.Transport", client.Transport)
	}
	if transport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("TLSHandshakeTimeout = %v, want a positive duration", transport.TLSHandshakeTimeout)
	}
}
