package schedule

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Late state writeback (#42882). A run that is still its task's latest, unconfirmed run keeps the right to save its
// state after its watch ended: the five ways that right used to be lost each have a test here. Every test reads the
// saved state back from the store, because a tool answer alone does not show that anything was written.

const lateChat = "chat-late"

// lateRun is a recurring task's run as runTask starts it: its draft opened, the run recorded and its watcher started.
type lateRun struct {
	t       *testing.T
	c       *Component
	host    *transientTestHost
	base    *platformtest.FakeBase
	task    Task
	run     ScheduleRun
	key     string
	prompt  proto.Item
	machine assistantwire.Device
	sess    proto.Session
}

// newLateRun prepares the task, its saved state ("cursor-0", revision 1) and a conversation working on the run's
// prompt. Nothing is sent until start.
func newLateRun(t *testing.T, ctx context.Context, at time.Time) *lateRun {
	t.Helper()
	sess := proto.Session{MachineID: "mac", SessionID: lateChat, Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: at}
	c, host, base := newTransientHarness(t, "patrol", ctx, sess)
	c.SetTurnPoll(30 * time.Second)
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues.", Repeat: RepeatInterval,
		EveryMinutes: 24 * 60, Enabled: true, MachineID: "mac", SessionID: lateChat, LastSessionID: lateChat,
		StateNote: &TaskStateNote{Text: "cursor-0", Revision: 1, UpdatedAt: at.Add(-time.Hour)}}
	c.sched.Tasks = []Task{task}
	run := ScheduleRun{ID: "run_late", Kind: task.Kind(), RefID: task.ID, Title: task.Title, Due: at, At: at, Of: at,
		Status: RunOK, MachineID: "mac", SessionID: lateChat}
	return &lateRun{t: t, c: c, host: host, base: base, task: task, run: run, sess: sess,
		machine: assistantwire.Device{ID: "mac", Name: "Example computer", Online: true}}
}

// start sends the run: the draft, the run's prompt in the conversation, the record and the watcher.
func (r *lateRun) start() {
	r.t.Helper()
	r.task.promptRunID = r.run.ID
	r.key = r.c.OpenTaskStateDraftFor(r.task.ID, r.run.ID)
	r.task.StateRunKey = r.key
	r.prompt = settlementPrompt(r.task, r.key, r.run.At)
	r.host.setItems(r.prompt)
	r.c.StartScheduledRun(r.run, r.task, &r.machine)
}

func (r *lateRun) setSession(change func(*proto.Session)) {
	change(&r.sess)
	r.base.SetSessions("mac", r.sess)
}

// record is the run as the schedule holds it.
func (r *lateRun) record() ScheduleRun {
	r.t.Helper()
	_, runs := scheduleState(r.c)
	for _, run := range runs {
		if run.ID == r.run.ID {
			return run
		}
	}
	r.t.Fatalf("run %s is not recorded", r.run.ID)
	return ScheduleRun{}
}

func (r *lateRun) drafts() int {
	r.c.sched.Mu.Lock()
	defer r.c.sched.Mu.Unlock()
	return len(r.c.sched.StateDrafts)
}

// stored is the task's state as the store holds it, read without the schedule's memory.
func (r *lateRun) stored() TaskStateNote {
	r.t.Helper()
	var tasks []Task
	if ok, err := r.host.Store().Setting(context.Background(), TasksKey, &tasks); err != nil || !ok {
		r.t.Fatalf("read stored tasks: found=%t err=%v", ok, err)
	}
	for _, task := range tasks {
		if task.ID == r.task.ID && task.StateNote != nil {
			return *task.StateNote
		}
	}
	return TaskStateNote{}
}

func (r *lateRun) set(session, text string) (string, error) {
	return r.c.ToolScheduleStateSet(context.Background(), "mac", session, stateSetArgs(r.key, text))
}

// watchEnded checks that the run's watcher is gone and left the run unresolved, which is where every loss started.
func (r *lateRun) watchEnded(wantStatus string) {
	r.t.Helper()
	got := r.record()
	if got.Phase != assistantwire.ScheduleUnconfirmed || got.Status != wantStatus {
		r.t.Fatalf("run after its watch ended = phase %q status %q, want unconfirmed %q", got.Phase, got.Status, wantStatus)
	}
	if n := r.drafts(); n != 0 {
		r.t.Fatalf("%d state drafts outlived the watch", n)
	}
	if note := r.stored(); note.Text != "cursor-0" || note.Revision != 1 {
		r.t.Fatalf("stored state before the late write = %+v, want cursor-0 at revision 1", note)
	}
}

// mustSaveLate is the regression itself: the run's key is accepted, and the store holds the new state at the next
// revision.
func (r *lateRun) mustSaveLate(text string) {
	r.t.Helper()
	result, err := r.set(lateChat, text)
	if err != nil {
		r.t.Fatalf("the latest unconfirmed run could not save its state: %v", err)
	}
	if strings.Contains(result, "not yet saved") {
		r.t.Fatalf("the tool only staged the state after the watch ended, with nothing left to save it: %q", result)
	}
	if note := r.stored(); note.Text != text || note.Revision != 2 {
		r.t.Fatalf("stored state = %+v, want %q at revision 2 (tool answered %q)", note, text, result)
	}
}

func lateBubble(t *testing.T, body func(t *testing.T, ctx context.Context)) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		body(t, ctx)
	})
}

func advance(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// The run's prompt waits in a busy conversation's queue. A queued turn does not move the watch window, so the watch
// gives up after its first 30 minutes, and by the time the queue reaches the prompt the draft's two hours are over too.
func TestLateStateSavedAfterLongQueue(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		r := newLateRun(t, ctx, time.Now().UTC())
		r.setSession(func(s *proto.Session) { s.Queued = []string{"scheduled prompt"} })
		r.start()
		earlier := proto.Item{ID: "u-earlier", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Summarize the long report."}
		r.host.setItems(earlier) // the prompt is still in the queue, not in the transcript

		advance(RunWatchTimeout + time.Minute)
		r.watchEnded(RunFailed)

		advance(2 * time.Hour) // the queue drains long after the draft's deadline
		prompt := r.prompt
		prompt.Seq = 4
		r.host.setItems(earlier,
			proto.Item{ID: "a-earlier", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Here is the summary."},
			proto.Item{ID: "end-earlier", Seq: 3, Kind: TurnDurationKind},
			prompt)
		r.setSession(func(s *proto.Session) { s.Queued = nil; s.Rev++ })
		r.mustSaveLate("cursor-queued")
	})
}

// The run asks the owner something. The watch ends at once with the run unconfirmed; the run goes on when the owner
// answers and then saves its state.
func TestLateStateSavedAfterNeedsYou(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		r := newLateRun(t, ctx, time.Now().UTC())
		r.start()
		advance(time.Minute)
		r.host.setItems(r.prompt, proto.Item{ID: "ask", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Which of the two releases should I check?"})
		r.setSession(func(s *proto.Session) {
			s.Status, s.State, s.AwaitsReply, s.Rev = proto.StatusBlocked, proto.StateNeedsYou, true, s.Rev+1
		})
		advance(5 * time.Minute)
		r.watchEnded(RunOK)

		advance(3 * time.Hour) // the owner answers much later
		r.setSession(func(s *proto.Session) {
			s.Status, s.State, s.AwaitsReply, s.Rev = proto.StatusWorking, proto.StateWorking, false, s.Rev+1
		})
		r.mustSaveLate("cursor-answered")
	})
}

// The turn shows no progress for the first 30 minutes (one long tool call), so the watch times out while the run is
// still working.
func TestLateStateSavedAfterWatchTimeout(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		r := newLateRun(t, ctx, time.Now().UTC())
		r.start()
		r.host.setItems(r.prompt, proto.Item{ID: "tool", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, Text: "Bash"})

		advance(RunWatchTimeout + time.Minute)
		r.watchEnded(RunFailed)
		r.mustSaveLate("cursor-slow")
	})
}

// The turn keeps making progress, so the watch is extended step by step until its two-hour cap, where it has to stop.
func TestLateStateSavedPastTwoHours(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		r := newLateRun(t, ctx, time.Now().UTC())
		r.start()
		r.host.setItems(r.prompt, proto.Item{ID: "tool", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, Text: "Bash"})
		for elapsed := time.Duration(0); elapsed < runWatchCap; elapsed += 5 * time.Minute {
			advance(5 * time.Minute)
			r.setSession(func(s *proto.Session) { s.Rev++; s.UpdatedAt = time.Now() })
			if elapsed == time.Hour {
				if got := r.record(); got.Phase != assistantwire.ScheduleRunning {
					t.Fatalf("an hour in, the progressing run = phase %q, want its watch still running", got.Phase)
				}
			}
		}
		advance(5 * time.Minute)
		r.watchEnded(RunFailed)
		r.mustSaveLate("cursor-two-hours")
	})
}

// The hub stops while the run is under watch and comes back more than two hours after the run started. Recovery
// settles the watch as unknown and has no draft to restore; the run is recognized again from its stored record and
// the run id in its prompt.
func TestLateStateSavedAfterRestartPastTwoHours(t *testing.T) {
	lateBubble(t, func(t *testing.T, ctx context.Context) {
		first, stop := context.WithCancel(ctx)
		r := newLateRun(t, first, time.Now().UTC())
		r.start()
		r.host.setItems(r.prompt, proto.Item{ID: "tool", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, Text: "Bash"})
		watch := NewScheduledDispatchWait(r.task, r.run.At, r.run.At, r.run.At)
		watch.Claim = "interrupted"
		watch.Dispatch.SetWatching(r.record(), r.machine.Name, r.run.ID, false, r.key, r.task.StateNote.Rev())
		if err := r.c.PersistScheduledDispatches(ctx, []DelayedWait{watch}); err != nil {
			t.Fatal(err)
		}
		advance(time.Minute)
		stop() // the hub goes down with the run still under watch
		synctest.Wait()
		if got := r.record(); got.Phase != assistantwire.ScheduleAccepted && got.Phase != assistantwire.ScheduleRunning {
			t.Fatalf("the stopped hub left the run at phase %q, want it still in flight", got.Phase)
		}

		advance(runWatchCap + 10*time.Minute)
		r.host.runCtxMu.Lock()
		r.host.runCtx = ctx
		r.host.runCtxMu.Unlock()
		r.c = NewWithFeatures(r.host, nil, nil, r.host.PushRoutine) // a new hub process: no drafts, no rounds
		if !r.c.RestoreDelayedWaits(ctx) {
			t.Fatal("the restarted hub did not recover the stored watch")
		}
		synctest.Wait()
		r.watchEnded(RunFailed)
		r.mustSaveLate("cursor-restarted")
	})
}
