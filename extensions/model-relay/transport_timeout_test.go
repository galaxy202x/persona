package main

import (
	"net/http"
	"testing"
	"time"
)

func TestNewUpstreamTransportBoundsTLSHandshake(t *testing.T) {
	transport := newUpstreamTransport(5 * time.Second)
	if transport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("TLSHandshakeTimeout = %v, want a positive duration", transport.TLSHandshakeTimeout)
	}
	if transport.DialContext == nil {
		t.Fatal("DialContext = nil, want bounded dialer")
	}
	if transport.IdleConnTimeout <= 0 {
		t.Fatalf("IdleConnTimeout = %v, want a positive duration", transport.IdleConnTimeout)
	}
	if transport.ExpectContinueTimeout <= 0 {
		t.Fatalf("ExpectContinueTimeout = %v, want a positive duration", transport.ExpectContinueTimeout)
	}
	if transport.MaxIdleConns <= 0 || transport.MaxIdleConnsPerHost <= 0 {
		t.Fatalf("idle pool limits = %d/%d, want positive bounds", transport.MaxIdleConns, transport.MaxIdleConnsPerHost)
	}
	// Streaming proxies must not be bounded by a whole-request timeout.
	if transport.ResponseHeaderTimeout != 5*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want %v", transport.ResponseHeaderTimeout, 5*time.Second)
	}
	var _ http.RoundTripper = transport
}
