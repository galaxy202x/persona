package volc

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// ttsStreamServer answers one synthesis request with the given JSON lines.
func ttsStreamServer(t *testing.T, lines ...string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, strings.Join(lines, "\n"))
	}))
	t.Cleanup(server.Close)
	return server
}

func useTTSURL(t *testing.T, url string) {
	t.Helper()
	old := ttsURL
	ttsURL = url
	t.Cleanup(func() { ttsURL = old })
}

func TestSynthesizeOneStreamsWithinTotalLimit(t *testing.T) {
	pcm := base64.StdEncoding.EncodeToString([]byte{0x01, 0x02, 0x03, 0x04})
	server := ttsStreamServer(t,
		`{"code":0,"data":"`+pcm+`"}`,
		`{"code":20000000}`,
	)
	useTTSURL(t, server.URL)

	var chunks atomic.Int32
	err := synthesizeOne(t.Context(), &http.Client{}, credentials{key: "test-key"}, Voices[0], "hello",
		func(data []byte) error {
			if len(data) != 4 {
				t.Fatalf("decoded audio length = %d, want 4", len(data))
			}
			chunks.Add(1)
			return nil
		})
	if err != nil {
		t.Fatalf("synthesizeOne: %v", err)
	}
	if got := chunks.Load(); got != 1 {
		t.Fatalf("audio chunks emitted = %d, want 1", got)
	}
}

func TestSynthesizeOneRejectsStreamOverTotalLimit(t *testing.T) {
	// A small total cap and a body far larger than it. The cap is tested with
	// a variable, as ttsFirstAudio is, so the test stays fast and offline.
	oldLimit := ttsStreamMost
	ttsStreamMost = 64
	t.Cleanup(func() { ttsStreamMost = oldLimit })

	// One long data line (still below ttsLineMost) followed by the done line.
	longData := `{"code":0,"data":"` + strings.Repeat("A", 4096) + `"}`
	server := ttsStreamServer(t, longData, `{"code":20000000}`)
	useTTSURL(t, server.URL)

	err := synthesizeOne(t.Context(), &http.Client{}, credentials{key: "test-key"}, Voices[0], "hello",
		func([]byte) error { return nil })
	if err == nil {
		t.Fatal("oversized answer stream was accepted; want an explicit failure")
	}
	if !errors.Is(err, errTTSTooLarge) {
		t.Fatalf("error %v does not wrap errTTSTooLarge", err)
	}
	if kindOf(err) != failFailed {
		t.Fatalf("failure kind = %q, want %q", kindOf(err), failFailed)
	}
}
