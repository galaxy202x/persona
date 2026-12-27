package assistant

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// RunnerTrace retains only the bounded send correlation across the event reader and stop goroutines.
type RunnerTrace struct{ id atomic.Pointer[string] }

func (t *RunnerTrace) Begin(id string) {
	trace := proto.SendTraceID(id)
	t.id.Store(&trace)
}

// Clear drops the completed turn before an idle stop can inherit its trace.
func (t *RunnerTrace) Clear() { t.id.Store(nil) }

func (t *RunnerTrace) fields(conv string, pid int) string {
	if strings.ContainsAny(conv, "/\\\n\r\t ") || len(conv) > 96 {
		conv = proto.SendTraceID(conv)
	}
	trace := "none"
	if id := t.id.Load(); id != nil {
		trace = *id
	}
	return fmt.Sprintf("conv=%q proc=%d trace=%s", conv, pid, trace)
}

// Never log a wire diagnostic or a transport error string. Both can include private paths.
func errorClass(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, io.ErrClosedPipe):
		return "closed_pipe"
	case errors.Is(err, io.EOF):
		return "eof"
	default:
		return fmt.Sprintf("%T", err)
	}
}

func (t *RunnerTrace) Signal(conv string, pid int, client *noderunner.Client, force bool) error {
	signal := "term"
	if force {
		signal = "kill"
	}
	err := client.Send(runnerproto.Request{Type: runnerproto.RequestSignal, Signal: signal})
	log.Printf("runner %s reason=signal_request signal=%s error=%s", t.fields(conv, pid), signal, errorClass(err))
	return err
}

func (t *RunnerTrace) ControlError(conv string, pid int, err error) error {
	log.Printf("runner %s reason=control_failure error=%s", t.fields(conv, pid), errorClass(err))
	return err
}

func (t *RunnerTrace) Hand(conv string, pid int, stderr bool, seq uint64, streams *sessionexec.RunnerStreams, data []byte) error {
	stream := sessionexec.RunnerStdout
	if stderr {
		stream = sessionexec.RunnerStderr
	}
	err := streams.Hand(stream, seq, data)
	if err != nil {
		log.Printf("runner %s reason=stream_delivery_failed stderr=%t seq=%d error=%s", t.fields(conv, pid), stderr, seq, errorClass(err))
	}
	return err
}

func (t *RunnerTrace) Exit(conv string, pid, code int, message string) error {
	signal := "none"
	switch message {
	case "signal: killed":
		signal = "SIGKILL"
	case "signal: terminated":
		signal = "SIGTERM"
	case "signal: segmentation fault", "signal: segmentation fault (core dumped)":
		signal = "SIGSEGV"
	case "signal: aborted", "signal: aborted (core dumped)":
		signal = "SIGABRT"
	default:
		if code < 0 {
			signal = "unknown"
		}
	}
	log.Printf("runner %s reason=child_exit exit_code=%d signal=%s", t.fields(conv, pid), code, signal)
	if message != "" || code != 0 {
		return errors.New("runner child ended")
	}
	return nil
}

// ExitSnapshot reads the identity assigned by thread startup and its turn
// state under the same process lock used by the startup writer.
func ExitSnapshot(p Proc) (string, bool) {
	p.W122Lock()
	defer p.W122Unlock()
	return p.W122ID(), p.W122Busy()
}

// BeginStop records the winning stop request once, before any signal is sent.
func BeginStop(stopped *atomic.Bool, conv string, cmd *exec.Cmd, restart bool, trace *RunnerTrace, child int) bool {
	if stopped.Swap(true) {
		return false
	}
	if trace == nil {
		trace = &RunnerTrace{}
		if cmd != nil && cmd.Process != nil {
			child = cmd.Process.Pid
		}
	}
	reason := "stop"
	if restart {
		reason = "restart"
	}
	log.Printf("runner %s reason=%s", trace.fields(conv, child), reason)
	return true
}

func WaitRunner(prepared *noderunner.Prepared, meta runnerproto.Metadata) {
	if prepared != nil {
		prepared.Wait()
	} else {
		noderunner.Settle(meta)
	}
}

// ExitFailure describes a failed child after the caller has excluded intentional stops.
func ExitFailure(unreadErr error, tail []string, waitErr error, redact func(string) string) (string, string) {
	var text, kind string
	switch {
	case unreadErr != nil:
		text = "Assistant process stopped: unreadable output (" + redact(unreadErr.Error()) + ")"
		kind = proto.TurnErrorUser
	case len(tail) > 0:
		rawTail := redact(strings.Join(tail, " | "))
		text = "Assistant process exited unexpectedly: " + rawTail
		if assistantwire.UserTurnErrorText(rawTail) {
			kind = proto.TurnErrorUser
		}
	case waitErr != nil:
		text = "Assistant process exited unexpectedly (" + redact(waitErr.Error()) + ")"
	default:
		text = "Assistant process exited unexpectedly before replying"
	}
	return text, kind
}
