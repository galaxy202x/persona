package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The cue that a task is past its estimate has to queue while the supervisor's conversation is at work. It is told once
// that is free, and only once, also when the manager starts anew while it waits or after.
func TestAnEstimateCueThatQueuedIsTold(t *testing.T) {
	const cue = "todo_estimate_due_going_on"
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	for _, restart := range []bool{false, true} {
		name := map[bool]string{false: "same manager", true: "manager started anew"}[restart]
		t.Run(name, func(t *testing.T) {
			w := newWatchedTasks(t, "going_on")
			supervisor := func(s *assistant.Service, status, state string) {
				row := proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: status, State: state, Cwd: "/home/u/.persona/assistant"}
				w.hub.setSessions("server", row)
				if s != nil {
					rr5NodeSessions(s, "server", row)
				}
			}
			start := func() (*assistant.Service, func()) {
				s := newStopGateService(t, w.hub, w.store, nil, nil)
				ctx, cancel := context.WithCancel(t.Context())
				stopped := make(chan struct{})
				go func() { defer close(stopped); s.Run(ctx) }()
				return s, func() { cancel(); <-stopped; s.Close() }
			}
			queued := func() bool {
				var state struct{ Queue map[string]json.RawMessage }
				_, err := w.store.Setting(t.Context(), "assistant.relay", &state)
				return err == nil && strings.Contains(string(state.Queue["main0001"]), cue)
			}
			supervisor(nil, proto.StatusWorking, proto.StateWorking)
			s, stop := start()
			if !pollUntil(20*time.Second, func() bool { return queued() && !slices.Contains(w.waiting(t), cue) }) { // it is the queue's now
				stop()
				t.Fatal("the cue did not queue")
			}
			if w.told()[cue] != 0 {
				t.Error("told while the supervisor was at work")
			}
			if !pollUntil(20*time.Second, func() bool { return cueMarked(t, w, cue) }) {
				stop()
				t.Fatal("the cue that the queue took was not marked as told")
			}
			if restart {
				stop()
				s, stop = start()
			}
			supervisor(s, proto.StatusIdle, proto.StateIdle)
			pollUntil(30*time.Second, func() bool { return w.told()[cue] != 0 && !queued() })
			stop()
			if got := w.told()[cue]; got != 1 {
				t.Errorf("told %d times once the supervisor was free, want once", got)
			}
			select {
			case <-w.store.attended: // an earlier pass
			default:
			}
			_, stop = start()
			select {
			case <-w.store.attended:
			case <-time.After(30 * time.Second):
				stop()
				t.Fatal("no pass of the watch after the last start")
			}
			if !pollUntil(20*time.Second, func() bool { return !slices.Contains(w.waiting(t), cue) && !queued() }) {
				t.Error("the cue waits again after the last start")
			}
			stop()
			if got := w.told()[cue]; got != 1 {
				t.Errorf("told %d times after another start, want once", got)
			}
		})
	}
}

// cueMarked says whether the estimate cue of a task is marked as told in its stored brief.
func cueMarked(t *testing.T, w watchedTasks, todo string) bool {
	t.Helper()
	rows, _, err := w.store.ListTaskBriefs(t.Context())
	if err != nil {
		t.Error(err)
		return false
	}
	return slices.ContainsFunc(rows, func(row db.TaskBriefRow) bool {
		var state struct {
			Log []struct{ Kind string }
		}
		return row.ID == "brief_"+todo && json.Unmarshal(row.State, &state) == nil &&
			slices.ContainsFunc(state.Log, func(event struct{ Kind string }) bool { return event.Kind == "estimate_due" })
	})
}
