package undelivered

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func keepRestartRefusal(t *testing.T, c *Component) {
	t.Helper()
	// Exercise both wire replies. Only the old node's admission refusal is synthetic.
	a, b := net.Pipe()
	hub, manager := rpc.New("hub", a), rpc.New("manager", b)
	manager.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.DeviceSessionSend:
			return nil, &rpc.Error{Code: nodeproto.CodeRestarting, Message: "restarting", Data: json.RawMessage(`{"delivered":"none"}`)}
		case assistantwire.MethodKeepUndelivered:
			var params assistantwire.KeepUndeliveredParams
			if err := json.Unmarshal(raw, &params); err != nil {
				return nil, err
			}
			row, err := c.KeepUndelivered(ctx, params)
			return assistantwire.KeepUndeliveredResult{Undelivered: &row}, err
		}
		return nil, fmt.Errorf("unexpected method %s", method)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var peers sync.WaitGroup
	peers.Go(func() { _ = hub.Serve(ctx, a) })
	peers.Go(func() { _ = manager.Serve(ctx, b) })
	defer func() { cancel(); a.Close(); b.Close(); peers.Wait() }()
	msg := map[string]any{"client_msg_id": "restart-message", "text": "synthetic update"}
	err := hub.Call(ctx, assistantwire.DeviceSessionSend, msg, nil)
	status, body := apierr.NodeSendError(httptest.NewRecorder(), err)
	code, _ := body["code"].(string)
	if status != http.StatusConflict || !clientop.KeepableConflictCode(status, code) || clientop.SendOutcome(err) != "" {
		t.Fatalf("unsafe conflict classification: %d %v", status, body)
	}
	for range 2 {
		reply, err := buswire.Call(ctx, hub, assistantwire.KeepUndeliveredMethod, assistantwire.KeepUndeliveredParams{
			MachineID: "server", SessionID: "conv1", Code: code, Human: true, Lang: "en",
			Params: msg})
		kept := reply.Undelivered
		if err != nil || kept == nil || kept.State != proto.UndeliveredWaiting || kept.ID != "restart-message" {
			t.Fatalf("keep = %+v, err = %v", kept, err)
		}
		if status, _ := clientop.LaterBody(kept); status != http.StatusAccepted {
			t.Fatalf("keep status %d", status)
		}
	}
	if n := c.KeptCountOf("conv1"); n != 1 {
		t.Fatalf("duplicate retry kept %d messages", n)
	}
}

func TestKeptRestartConflictReconcilesWithoutResending(t *testing.T) {
	for _, data := range []string{`{"delivered":"yes"}`, `{"delivered":"unknown"}`, `{"queued":true}`, `{"ok":true}`, `{"held":true}`, `{"delivered":null}`, `{"delivered":1}`, `{`} {
		t.Run(data, func(t *testing.T) {
			c, h := newBook(t)
			keepRestartRefusal(t, c)
			var sends, looks int
			h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
				switch method {
				case assistantwire.DeviceSessionSend:
					sends++
					return nil, fmt.Errorf("retry: %w", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(data)})
				case assistantwire.DeviceSessionItems:
					looks++
				}
				return nil, nil
			})
			c.WakeForMachine(t.Context(), "server")
			c.RunKeptPass(t.Context(), time.Now())
			views, _ := c.Views(t.Context())
			if q := views["conv1"]; len(q) != 1 || !q[0].inDoubt() || q[0].TriedAt.IsZero() {
				t.Fatalf("missing reconciliation marker: %+v", q)
			}
			restored := New(h, nil)
			restored.WakeForMachine(t.Context(), "server")
			restored.RunKeptPass(t.Context(), time.Now().Add(time.Minute))
			if sends != 1 || looks < 2 {
				t.Fatalf("sends=%d transcript checks=%d", sends, looks)
			}
		})
	}
}

func TestKeptRestartWakesImmediately(t *testing.T) {
	for _, edge := range []string{"identical idle list", "connection without list"} {
		t.Run(edge, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, h := newBook(t)
				keepRestartRefusal(t, c)
				start := time.Now()
				list := assistantwire.DeviceSessions{MachineID: "server", Connected: start, Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}}
				attempts, delivered := 0, 0
				h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
					if method != assistantwire.DeviceSessionSend {
						return nil, nil
					}
					attempts++
					if attempts == 1 {
						return nil, &rpc.Error{Code: nodeproto.CodeRestarting, Message: "model_not_found", Data: json.RawMessage(`{"delivered":"none"}`)}
					}
					if params.(map[string]any)["client_msg_id"] != "restart-message" {
						return nil, fmt.Errorf("message identity changed")
					}
					delivered++
					return nil, nil
				})
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() { defer close(done); c.Loop(ctx) }()
				defer func() { cancel(); <-done }()
				synctest.Wait()
				c.Seen(list)
				synctest.Wait()
				c.Seen(list)
				c.WakeForMachine(ctx, "other")
				synctest.Wait()
				if attempts != 1 || delivered != 0 {
					t.Fatalf("stale list or unrelated reconnect triggered a retry: %d attempts", attempts)
				}
				<-time.After(2 * time.Second)
				if edge == "identical idle list" {
					list.Connected = time.Now()
					c.Seen(list)
				} else {
					c.WakeForMachine(ctx, "server")
				}
				synctest.Wait()
				c.WakeForMachine(ctx, "server")
				synctest.Wait()
				if time.Since(start) != 2*time.Second || delivered != 1 || attempts != 2 || c.KeptCountOf("conv1") != 0 {
					t.Fatalf("elapsed=%s attempts=%d delivered=%d waiting=%d", time.Since(start), attempts, delivered, c.KeptCountOf("conv1"))
				}
			})
		})
	}
}
