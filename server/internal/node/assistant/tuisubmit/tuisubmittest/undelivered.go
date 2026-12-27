package tuisubmittest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// UndeliveredBridge is what CheckUndelivered needs of a bridge. Mu guards its translator.
type UndeliveredBridge struct {
	Mu   *sync.Mutex
	Out  *tuisubmit.Stream
	Tr   *tuisubmit.Translator
	Loop func(ctx context.Context, inputs <-chan []byte)
}

// CheckUndelivered: an untypeable message fails its turn and the messages behind it; one found during a turn fails that
// turn at its end.
func CheckUndelivered(t *testing.T, open func(out io.Writer, dir string, typeText func(context.Context, string) error) UndeliveredBridge) {
	waitFor := func(t *testing.T, what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no %s", what)
			}
		}
	}
	var out bytes.Buffer
	var typedMu sync.Mutex
	var typed []string
	typedCount := func() int { typedMu.Lock(); defer typedMu.Unlock(); return len(typed) }
	b := open(&out, t.TempDir(), func(_ context.Context, text string) error {
		typedMu.Lock()
		defer typedMu.Unlock()
		typed = append(typed, text)
		return errors.New("the input box did not take a message")
	})
	inputs := make(chan []byte, 4)
	inputs <- []byte(`{"type":"user","message":{"content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%%%"}}]}}`)
	inputs <- []byte(`{"type":"user","message":{"content":"after it"}}`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.Loop(ctx, inputs); close(done) }()
	await := func(what string) string {
		t.Helper()
		var s string
		waitFor(t, what, func() bool {
			b.Mu.Lock()
			defer b.Mu.Unlock()
			s = out.String()
			return strings.Contains(s, what)
		})
		return s
	}
	got := await(`"type":"result"`)
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"subtype":"init"`) || !strings.Contains(lines[1], `"is_error":true`) ||
		!strings.Contains(lines[1], "last 2 messages") || !strings.Contains(lines[1], "image") {
		t.Fatalf("output:\n%s", got)
	}
	if typedCount() != 0 {
		t.Fatalf("a message behind the undelivered one was typed: %q", typed)
	}

	// during a turn: no result until the turn ends, then the turn's result is the failure
	b.Mu.Lock()
	out.Reset()
	for _, ev := range b.Tr.Row([]byte(`{"type":"user","message":{"content":"first"}}`)) {
		b.Out.Emit(ev)
	}
	b.Mu.Unlock()
	inputs <- []byte(`{"type":"user","message":{"content":"meanwhile"}}`)
	waitFor(t, "the running turn to hold the undelivered message", func() bool {
		b.Mu.Lock()
		defer b.Mu.Unlock()
		return b.Tr.HasUndelivered()
	})
	b.Mu.Lock()
	if strings.Contains(out.String(), `"type":"result"`) {
		b.Mu.Unlock()
		t.Fatalf("the running turn ended at an undelivered message:\n%s", out.String())
	}
	for _, ev := range b.Tr.Row([]byte(`{"type":"system","subtype":"turn_duration"}`)) {
		b.Out.Emit(ev)
	}
	b.Mu.Unlock()
	got = await(`"type":"result"`)
	if !strings.Contains(got, `"is_error":true`) || !strings.Contains(got, "did not get your message (the input box did not take a message)") {
		t.Fatalf("output:\n%s", got)
	}
	cancel()
	<-done
}
