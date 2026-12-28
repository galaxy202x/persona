package logicalhistorytest

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Events drives the real fleet through its test ports, with the worker held
// at a known position. A fence waits for all callbacks of preceding lists.
type Events struct {
	Order func(func())
	Emit  func(string, ...proto.Session)
}

func (e Events) Hold() func() {
	start, release := make(chan struct{}), make(chan struct{})
	e.Order(func() { close(start); <-release })
	<-start
	return func() { close(release) }
}

func (e Events) Fence(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	e.Order(func() { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ordered queue stalled")
	}
}

func (e Events) Turn(t *testing.T, row proto.Session, burst bool) {
	release := e.Hold()
	row.Status, row.Rev = proto.StatusWorking, 2
	e.Emit("mac", row)
	if !burst {
		release()
		e.Fence(t)
	}
	row.Status, row.Rev = proto.StatusDone, 3
	e.Emit("mac", row)
	if burst {
		release()
	}
	e.Fence(t)
	e.Fence(t) // SessionsChanged queues behind the lists that were waiting
}

func (e Events) Reconnect(t *testing.T, reconnect func(bool), check func() time.Time) {
	row := proto.Session{SessionID: "x", Status: proto.StatusWorking, Rev: 1}
	e.Emit("mac", row)
	e.Fence(t)
	release := e.Hold()
	row.Rev++
	e.Emit("mac", row)
	reconnect(true)
	release()
	e.Fence(t)
	if got := check(); !got.IsZero() {
		t.Fatalf("old list stamped new connection %v", got)
	}
	reconnect(false)
	row.Status = proto.StatusDone
	e.Emit("mac", row)
	e.Fence(t)
}

func (e Events) Reply(t *testing.T, row proto.Session, register func(proto.Session), count func() int) {
	row.Status = proto.StatusWorking
	e.Emit("mac", row)
	e.Fence(t)
	release := e.Hold()
	row.Status, row.Rev, row.UpdatedAt = proto.StatusDone, 2, time.Now().Add(-time.Second)
	e.Emit("mac", row)
	register(row)
	release()
	e.Fence(t)
	if n := count(); n != 0 {
		t.Fatalf("old done settled a new wait: %d wakes", n)
	}
	row.Status, row.Rev = proto.StatusWorking, 3
	e.Emit("mac", row)
	e.Fence(t)
	row.Status, row.Rev, row.UpdatedAt = proto.StatusDone, 4, time.Now()
	e.Emit("mac", row)
	e.Fence(t)
	if n := count(); n != 1 {
		t.Fatalf("new turn produced %d wakes, want 1", n)
	}
}

func NewEvents(order func(func()), emit func(string, ...proto.Session)) Events {
	return Events{Order: order, Emit: emit}
}
