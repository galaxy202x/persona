package undelivered

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeRecoveryDrainsUnchangedIdleInOrder(t *testing.T) {
	c, h := newBook(t)
	var sends []string
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionSend {
			sends = append(sends, params.(map[string]any)["client_msg_id"].(string))
		}
		return nil, nil
	})
	idle := assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}}
	keep(t, c, "first", "First message")
	c.Seen(idle)
	keep(t, c, "second", "Second message")
	if err := c.ChangeKept("conv1", "first", func(k *KeptMessage) { k.NextAt = time.Now().Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	c.Seen(idle)
	c.WakeForMachine(t.Context(), "other")
	c.undeliveredPass(t.Context(), time.Now())
	if len(sends) != 0 {
		t.Fatal("unrelated reconnect or repeated list bypassed backoff")
	}
	c.WakeForMachine(t.Context(), "server")
	c.undeliveredPass(t.Context(), time.Now())
	if !slices.Equal(sends, []string{"first", "second"}) || c.KeptCountOf("conv1") != 0 {
		t.Fatalf("drain = %v, expected both messages in order", sends)
	}
}

func TestWakeForMachineCanonicalAliasAndInDoubtOnlyLooks(t *testing.T) {
	c, h := newBook(t)
	var sends, looks atomic.Int32
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		switch method {
		case assistantwire.DeviceSessionSend:
			sends.Add(1)
		case assistantwire.DeviceSessionItems:
			looks.Add(1)
			return map[string]any{"items": []proto.Item{{Role: "user", Kind: proto.KindText, ClientMsgID: "doubt-1", Text: "In doubt"}}}, nil
		}
		return nil, nil
	})
	keep(t, c, "doubt-1", "In doubt")
	if err := c.ChangeKept("conv1", "doubt-1", func(k *KeptMessage) {
		k.TriedAt = time.Now().Add(-10 * time.Second)
		k.LookUntil = time.Now().Add(2 * time.Minute)
		k.NextAt = time.Now().Add(time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
	// Passing raw alias + canonical id wakes the canonical machine and only runs undeliveredLook.
	c.WakeForMachine(t.Context(), "server-alias", "server")
	c.undeliveredPass(t.Context(), time.Now())
	if sends.Load() != 0 || looks.Load() == 0 || c.KeptCountOf("conv1") != 0 {
		t.Fatalf("in-doubt wake: sends=%d looks=%d remaining=%d, want 0/>0/0", sends.Load(), looks.Load(), c.KeptCountOf("conv1"))
	}
}

func TestWakeForMachineRespectsWaitFlags(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*KeptMessage)
	}{
		{"WaitAvailable", func(k *KeptMessage) { k.WaitAvailable = true }},
		{"WaitCompaction", func(k *KeptMessage) { k.WaitCompaction = true }},
		{"WaitBackground", func(k *KeptMessage) { k.WaitBackground = true }},
		{"WaitIdleWhenWorking", func(k *KeptMessage) { k.WaitIdle = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newBook(t)
			var sends atomic.Int32
			h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
				if method == assistantwire.DeviceSessionSend {
					sends.Add(1)
				}
				return nil, nil
			})
			c.Seen(assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}})
			keep(t, c, "held-1", "Waiting")
			if err := c.ChangeKept("conv1", "held-1", func(k *KeptMessage) {
				tc.mutate(k)
				k.NextAt = time.Now().Add(time.Hour)
			}); err != nil {
				t.Fatal(err)
			}
			c.WakeForMachine(t.Context(), "server")
			c.undeliveredPass(t.Context(), time.Now())
			if sends.Load() != 0 {
				t.Fatalf("%s was prematurely woken by NodeConnected", tc.name)
			}
		})
	}
}
