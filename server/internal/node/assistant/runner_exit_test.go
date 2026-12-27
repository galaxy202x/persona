package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
)

func captureRunnerLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func TestRunnerExitDiagnostics(t *testing.T) {
	buf := captureRunnerLog(t)
	var trace RunnerTrace
	trace.Begin("private-input")
	streams := sessionexec.NewRunnerStreams(0)
	streams.CloseWrite()
	if err := trace.Hand("fixture", 42, false, 7, streams, []byte("private-body")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("delivery error = %v", err)
	}
	if trace.Exit("fixture", 42, -1, "signal: killed") == nil {
		t.Fatal("missing child failure")
	}
	trace.Exit("fixture", 42, 1, "private-path")
	trace.ControlError("/private-path", 42, errors.New("private-credential"))
	var stopped atomic.Bool
	if !BeginStop(&stopped, "fixture", nil, false, &trace, 42) || BeginStop(&stopped, "fixture", nil, true, &trace, 42) {
		t.Fatal("duplicate stop won")
	}
	got := buf.String()
	for _, want := range []string{`conv="fixture" proc=42 trace=` + proto.SendTraceID("private-input"), "reason=stream_delivery_failed stderr=false seq=7 error=closed_pipe", "reason=child_exit exit_code=-1 signal=SIGKILL", "exit_code=1 signal=none", "reason=stop"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "private-") || strings.Count(got, "reason=stop") != 1 {
		t.Fatalf("unsafe or duplicate diagnostic: %s", got)
	}
}

// Keep runner cleanup blocked until the hub has received the child failure.
type exitSink struct {
	W123RunnerAttachSink
	trace                           RunnerTrace
	meta                            runnerproto.Metadata
	streams                         *sessionexec.RunnerStreams
	once                            sync.Once
	exited, release, done, settling chan struct{}
	applied                         uint64
	err                             error
}

func (s *exitSink) W123AttachInit(_ *noderunner.Client, m runnerproto.Metadata, base uint64) {
	s.meta = m
	s.streams = sessionexec.NewRunnerStreams(base)
}
func (s *exitSink) W123HandedOff() bool   { return false }
func (s *exitSink) W123BeginRetire()      {}
func (s *exitSink) W123ForgetInput()      {}
func (s *exitSink) W123StreamCloseWrite() { s.streams.CloseWrite() }
func (s *exitSink) W123WaitPrepared()     { <-s.release }
func (s *exitSink) W123FinishChild() {
	s.once.Do(func() {
		s.applied = s.streams.Cursor()
		s.streams.CloseWrite()
		close(s.exited)
	})
}
func (s *exitSink) W123Retire()                   {}
func (s *exitSink) W123Cleanup()                  {}
func (s *exitSink) W123CloseDone()                { close(s.done) }
func (s *exitSink) W123RecordReadError(err error) { s.err = err }
func (s *exitSink) W123RecordExit(code int, message string) {
	s.err = s.trace.Exit(s.meta.Conv, s.meta.ChildPID, code, message)
}
func (s *exitSink) W123CacheBase() string { return "" }
func (s *exitSink) W123StreamSettle(deadline time.Time) {
	close(s.settling)
	s.streams.Settle(deadline)
}
func (s *exitSink) W123StreamHand(stderr bool, seq uint64, data []byte) error {
	return s.trace.Hand(s.meta.Conv, s.meta.ChildPID, stderr, seq, s.streams, data)
}

func attachExitFixture(t *testing.T, command ...string) (*exitSink, *noderunner.Client) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix child")
	}
	dir := testhome.ShortTempDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	const id = "fixture"
	hostDone := make(chan error, 1)
	go func() { hostDone <- noderunner.Run(ctx, noderunner.NewOptions(dir, id, "test", command)) }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var client *noderunner.Client
	var meta runnerproto.Metadata
	for client == nil {
		select {
		case err := <-hostDone:
			t.Fatalf("runner ended before attach: %v", err)
		case <-ctx.Done():
			t.Fatal("runner attach timed out")
		case <-tick.C:
			client, meta, _ = noderunner.Attach(ctx, dir, id, 0)
		}
	}
	t.Cleanup(func() { _ = client.Close() })
	s := &exitSink{settling: make(chan struct{}), exited: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	W123RunnerAttach(s, client, meta, 0)
	t.Cleanup(func() {
		close(s.release)
		select {
		case <-s.done:
		case <-ctx.Done():
			t.Error("event reader did not retire")
		}
		select {
		case <-hostDone:
		case <-ctx.Done():
			t.Error("runner did not retire")
		}
	})
	return s, client
}

func TestRunnerActiveExitReachesHub(t *testing.T) {
	buf := captureRunnerLog(t)
	s, client := attachExitFixture(t, "/bin/cat")
	id, meta := s.meta.Conv, s.meta
	var sent nodekit.SentList
	var hub bytes.Buffer
	peer := rpc.New("hub", &hub)
	active := []proto.Session{{SessionID: id, Assistant: true, Status: proto.StatusWorking}}
	sent.Send(peer, active, false, false, false, nil, 0)
	hub.Reset()
	if err := s.trace.Signal(id, meta.ChildPID, client, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("child exit waited for cleanup")
	}
	if s.err == nil {
		t.Fatal("missing child failure")
	}
	failure, kind := ExitFailure(nil, nil, s.err, func(text string) string { return text })
	sent.SendExit(peer, func() []proto.Session { return active }, id, failure, kind)
	for _, want := range []string{"sessions.changed", id, "exited unexpectedly"} {
		if !strings.Contains(hub.String(), want) {
			t.Fatalf("missing %q in %s", want, hub.String())
		}
	}
	if !strings.Contains(buf.String(), "reason=signal_request signal=kill error=none") || !strings.Contains(buf.String(), "reason=child_exit") {
		t.Fatalf("missing termination diagnostics: %s", buf.String())
	}
}

func TestRunnerExitWaitsForFinalResult(t *testing.T) {
	s, client := attachExitFixture(t, "/bin/sh", "-c", `read input && echo '{"type":"result","subtype":"success"}'`)
	s.trace.Begin("turn")
	stdout := s.streams.Reader(sessionexec.RunnerStdout)
	defer stdout.Close()
	if err := client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("start\n")}); err != nil {
		t.Fatal(err)
	}
	read := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 256)
		n, _ := stdout.Read(buf)
		read <- buf[:n]
	}()
	select {
	case <-s.settling:
	case <-time.After(3 * time.Second):
		t.Fatal("exit skipped pending result settlement")
	}
	select {
	case <-s.exited:
		t.Fatal("child failure released while the result was pending")
	default:
	}
	var result struct{ Type, Subtype string }
	if err := json.Unmarshal(<-read, &result); err != nil || result.Type != "result" || result.Subtype != "success" {
		t.Fatalf("invalid final result: %+v, %v", result, err)
	}
	s.trace.Clear()
	// Returning for the next line acknowledges the result to RunnerStreams.
	if _, err := stdout.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF after final result, got %v", err)
	}
	<-s.exited
	if s.err != nil || s.applied == 0 {
		t.Fatalf("exit before result: cursor=%d error=%v", s.applied, s.err)
	}
	if got := s.trace.fields("fixture", 42); !strings.HasSuffix(got, "trace=none") {
		t.Fatalf("idle stop inherited the completed trace: %s", got)
	}
}
