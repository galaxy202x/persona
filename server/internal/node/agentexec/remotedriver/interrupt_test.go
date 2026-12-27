package remotedriver

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What an interrupt sends and how its reply is read. The driver did not advertise the capability: whether to ask such a
// runtime is up to the caller. Only a settled that is exactly true says the turn ended; a reply of another shape is
// still an accepted cancel, never an error.
func TestDriverInterrupt(t *testing.T) {
	const plain, person = `{"session_id":"sess-1"}`, `{"interactive":true,"reason":"why","session_id":"sess-1","source":"who"}`
	program, stop := agentexec.InterruptRequest{}, agentexec.InterruptRequest{Interactive: true, Source: "who", Reason: "why"}
	for _, c := range []struct {
		answer string
		req    agentexec.InterruptRequest
		sent   string
		want   agentexec.InterruptOutcome
	}{
		{`{"ok":true,"settled":true}`, program, plain, agentexec.InterruptSettled},
		{`{"ok":true,"settled":true}`, stop, person, agentexec.InterruptSettled},
		{`{"ok":true}`, agentexec.InterruptRequest{Source: "who"}, `{"session_id":"sess-1","source":"who"}`, agentexec.InterruptCancelling},
		{`{"ok":true}`, agentexec.InterruptRequest{Reason: "why"}, `{"reason":"why","session_id":"sess-1"}`, agentexec.InterruptCancelling},
		{`{"ok":true,"settled":false}`, program, plain, agentexec.InterruptCancelling},
		{`{"ok":true}`, stop, person, agentexec.InterruptCancelling},
		{`{"settled":"true"}`, program, plain, agentexec.InterruptCancelling},
		{`{"Settled":true}`, program, plain, agentexec.InterruptCancelling},
		{`true`, program, plain, agentexec.InterruptCancelling},
		{`null`, program, plain, agentexec.InterruptCancelling},
		{``, program, plain, agentexec.InterruptCancelling},
	} {
		conn := newFakeConn()
		conn.handler = func(_ context.Context, _ string, _, out any) error {
			if c.answer == "" { // a reply without a result leaves out as it was
				return nil
			}
			return json.Unmarshal([]byte(c.answer), out)
		}
		got, err := New(conn, Capabilities{}).Interrupt(t.Context(), testBinding(), c.req)
		if err != nil || got != c.want {
			t.Errorf("%q: %v, %v, want %v", c.answer, got, err, c.want)
		}
		calls := conn.snapshot()
		if len(calls) != 1 || calls[0].method != methodInterrupt {
			t.Fatalf("%q: calls %+v", c.answer, calls)
		}
		if sent, _ := json.Marshal(calls[0].params); string(sent) != c.sent {
			t.Errorf("%q: sent %s, want %s", c.answer, sent, c.sent)
		}
	}
}

// An interrupt's error is the one the connection returned, the same value, not the driver's typed family.
func TestDriverInterruptKeepsTheError(t *testing.T) {
	for _, want := range []error{
		&rpc.Error{Code: "busy", Message: "not now", Data: json.RawMessage(`{"retry":true}`)},
		&rpc.Error{Code: CodeUnsupported}, &rpc.Error{Code: CodeRuntimeAway},
		rpc.ErrDropped, rpc.ErrClosed, io.EOF, context.DeadlineExceeded,
	} {
		conn := newFakeConn()
		conn.handler = func(context.Context, string, any, any) error { return want }
		if got, err := New(conn, allCaps()).Interrupt(t.Context(), testBinding(), agentexec.InterruptRequest{}); err != want || got != 0 {
			t.Errorf("got %v, %v, want the error %v itself", got, err, want)
		}
	}
}

// The bridge registers the driver the connection holds, not another one for the same connection.
func TestAttachNodeRegistersTheHellosDriver(t *testing.T) {
	registry := &agentexec.Registry{}
	bridge := NewBridge(registry)
	peer := rpc.New("acme", nil)
	hello := NewNodeHello(peer, "acme", "acme", "Acme", true, true, true, true, true, nil, 1)
	registration, err := bridge.AttachNode(hello)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bridge.DetachPeer(peer) })
	if registration.Driver() != hello.Driver() {
		t.Error("the registration has a driver of its own")
	}
	if registered, ok := registry.Interrupters.Lookup(registration.Key()); !ok || registered != agentexec.Interrupter(hello.Driver()) {
		t.Errorf("registered %v, want the hello's driver", registered)
	}
}
