package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// doneSignalContext reports when a caller first asks for Done, which the wait
// select does only after taking its initial snapshot and arming its channels.
type doneSignalContext struct {
	context.Context
	called chan struct{}
	once   sync.Once
}

func (c *doneSignalContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.called) })
	return c.Context.Done()
}

func waitForWaitSelect(t *testing.T, called <-chan struct{}) {
	t.Helper()
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("origin wait did not enter select")
	}
}

// A failure that lands while the origin wait is registered relies on that wait
// to carry the result. If the caller cancels the wait without reading the
// terminal snapshot, the failure must still wake the origin conversation.
func TestCancelledOriginWaitStillDeliversTerminalFailure(t *testing.T) {
	a, hub, sched := newV044App(t)
	mt := newV044Task(hub, "running")
	mt.task.TaskID = "hp_wait_cancel_failure"
	v044RegisterTask(a, mt)

	baseCtx, cancel := context.WithCancel(withOriginConversationID(context.Background(), v044OriginConv))
	waitCtx := &doneSignalContext{Context: baseCtx, called: make(chan struct{})}
	waitErr := make(chan error, 1)
	go func() {
		_, _, err := a.runner.wait(waitCtx, mt.deviceID, mt.task.TaskID, 5)
		waitErr <- err
	}()
	waitForWaitSelect(t, waitCtx.called)

	mt.mu.Lock()
	mt.task.Status = "failed"
	mt.task.Reason = "device gone"
	mt.mu.Unlock()
	a.runner.maybeNotifyTerminal(mt, 5)
	if n := v044AssistantEventCount(hub); n != 0 {
		t.Fatalf("failure dispatched while origin waiter active: %d", n)
	}

	cancel()
	select {
	case err := <-waitErr:
		if err == nil {
			t.Fatal("cancelled wait returned nil error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not return after cancellation")
	}
	events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	if len(events) != 1 || events[0].State != "failed" {
		t.Fatalf("failure wake = %+v, want one failed event", events)
	}
	sched.fireAll()
	if n := v044AssistantEventCount(hub); n != 1 {
		t.Fatalf("failure wake duplicated: %d", n)
	}
}

// A cancelled wait on a done task must not schedule a second grace timer or
// dispatch a duplicate wake when the existing timer fires.
func TestCancelledOriginWaitDoesNotDuplicateDoneWake(t *testing.T) {
	a, hub, sched := newV044App(t)
	mt := newV044Task(hub, "running")
	mt.task.TaskID = "hp_wait_cancel_done"
	v044RegisterTask(a, mt)

	baseCtx, cancel := context.WithCancel(withOriginConversationID(context.Background(), v044OriginConv))
	waitCtx := &doneSignalContext{Context: baseCtx, called: make(chan struct{})}
	waitErr := make(chan error, 1)
	go func() {
		_, _, err := a.runner.wait(waitCtx, mt.deviceID, mt.task.TaskID, 5)
		waitErr <- err
	}()
	waitForWaitSelect(t, waitCtx.called)

	mt.mu.Lock()
	mt.task.Status = "done"
	mt.task.Answer = "done answer"
	mt.mu.Unlock()
	a.runner.maybeNotifyTerminal(mt, 3)
	if sched.pending() != 1 {
		t.Fatalf("pending grace timers = %d, want 1", sched.pending())
	}

	cancel()
	select {
	case err := <-waitErr:
		if err == nil {
			t.Fatal("cancelled wait returned nil error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not return after cancellation")
	}
	if sched.pending() != 1 {
		t.Fatalf("pending grace timers after cancelled wait = %d, want 1", sched.pending())
	}
	sched.fireAll()
	events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	if len(events) != 1 || events[0].State != "done" {
		t.Fatalf("done wake = %+v, want one done event", events)
	}
}

// Bounded state-machine property test for terminal wake acknowledgement:
// unread done/failed tasks always wake once, acknowledged or cancelled tasks
// never wake, and a cancelled origin wait re-checks the deferred wake.
func TestPropertyTerminalWakeStateMachine(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		a, hub, sched := newV044App(t)
		mt := newV044Task(hub, "running")
		mt.task.TaskID = fmt.Sprintf("hp_prop_wake_%d", seed)
		v044RegisterTask(a, mt)

		status := "running"
		originWaiter := false
		acked := false
		ops := 8 + r.IntN(6)
		for i := 0; i < ops; i++ {
			switch r.IntN(7) {
			case 0:
				if !originWaiter {
					mt.originWaiters.Add(1)
					originWaiter = true
				}
			case 1:
				if originWaiter {
					mt.originWaiters.Add(-1)
					originWaiter = false
					a.runner.abandonOriginWait(mt)
				}
			case 2:
				if isTerminalStatus(status) && !acked {
					if originWaiter {
						mt.originWaiters.Add(-1)
						originWaiter = false
					}
					if _, ok := a.runner.readStatus(mt.deviceID, mt.task.TaskID, v044OriginConv); !ok {
						t.Fatalf("seed %d op %d: readStatus failed", seed, i)
					}
					acked = true
				}
			case 3:
				if status == "running" {
					status = "done"
					if r.IntN(2) == 0 {
						status = "failed"
					}
					step := 2
					mt.mu.Lock()
					mt.task.Status = status
					mt.task.Step = &step
					if status == "failed" {
						mt.task.Reason = "failed in property run"
					}
					mt.mu.Unlock()
					a.runner.maybeNotifyTerminal(mt, 2)
				}
			case 4:
				if status == "running" {
					status = "cancelled"
					mt.mu.Lock()
					mt.task.Status = "cancelled"
					mt.mu.Unlock()
				}
			case 5:
				sched.fireAll()
			case 6:
				if isTerminalStatus(status) {
					if _, ok := a.runner.readStatus(mt.deviceID, mt.task.TaskID, "conv-other"); !ok {
						t.Fatalf("seed %d op %d: non-origin readStatus failed", seed, i)
					}
				}
			}
			mt.mu.Lock()
			cur := mt.task.Status
			read := mt.terminalRead
			notified := mt.terminalNotified
			mt.mu.Unlock()
			if cur != status {
				t.Fatalf("seed %d op %d: status = %q, want %q", seed, i, cur, status)
			}
			if read != acked {
				t.Fatalf("seed %d op %d: terminalRead = %t, model acked = %t", seed, i, read, acked)
			}
			if cur == "cancelled" && notified {
				t.Fatalf("seed %d op %d: cancelled task notified", seed, i)
			}
			if notified && cur != "done" && cur != "failed" {
				t.Fatalf("seed %d op %d: non-terminal task %q notified", seed, i, cur)
			}
			checked++
		}
		if originWaiter {
			mt.originWaiters.Add(-1)
			originWaiter = false
			a.runner.abandonOriginWait(mt)
		}
		sched.fireAll()
		mt.mu.Lock()
		cur := mt.task.Status
		read := mt.terminalRead
		notified := mt.terminalNotified
		mt.mu.Unlock()
		if !isTerminalStatus(cur) {
			if notified {
				t.Fatalf("seed %d: running task notified", seed)
			}
		} else if cur == "cancelled" {
			if notified {
				t.Fatalf("seed %d: cancelled task notified", seed)
			}
		} else {
			if !read && !notified {
				t.Fatalf("seed %d: unread terminal task %q never notified", seed, cur)
			}
			if notified {
				events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
				if len(events) != 1 || string(events[0].State) != cur {
					t.Fatalf("seed %d: events = %+v, want one %q event", seed, events, cur)
				}
			} else if n := v044AssistantEventCount(hub); n != 0 {
				t.Fatalf("seed %d: acknowledged task produced %d events", seed, n)
			}
		}
		checked += 2
	}
	if checked < propertySeeds*8 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*8)
	}
}
