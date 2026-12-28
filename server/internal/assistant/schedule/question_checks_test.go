package schedule

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduledQuestionDispatch(t *testing.T) {
	ctx := t.Context()
	c, host, _ := newTransientHarness(t, "job", ctx)
	task := Task{ID: "job", Title: "Patrol", Enabled: true, Repeat: RepeatInterval, RunMachineID: "mac", RunSessionID: "chat-1"}
	r, items := priorRunFixture(time.Now().UTC())
	c.sched.Tasks = []Task{task}
	c.noteRunRound(r.MachineID, r.SessionID, task.ID, "", r.ID, r.At, task)
	if !c.QuestionRound(ctx, r.MachineID, r.SessionID) {
		t.Fatal("live context would rotate a second batch")
	}
	host.setItems(items[:1]...)
	if id, _ := c.QuestionCheckRun(ctx, r.MachineID, r.SessionID); id != r.ID {
		t.Fatal("unbound input")
	}
	host.setItems(items[3:]...)
	if id, _ := c.QuestionCheckRun(ctx, r.MachineID, r.SessionID); id != "" {
		t.Fatal("ordinary input claimed the scheduled check")
	}
	c.sourceChecks.selectBatch = func(context.Context, string, string) prompts.Snapshot {
		return prompts.Snapshot{Asked: []prompts.SnapshotAsked{
			{TodoID: "todo_ask_mine", Mine: true, NeedsRecheck: true},
			{TodoID: "todo_ask_older", NeedsRecheck: true},
			{TodoID: "todo_ask_skip"},
		}}
	}
	params := TaskResumeParamsFor(task, "Check status", TaskExecution{}, false)
	r.QuestionChecks = c.attachQuestionChecks(ctx, task, params)
	sent := params["text"].(string)
	if !strings.HasPrefix(sent, "Check status") || strings.Count(sent, "todo_ask_mine") != 1 || strings.Count(sent, "todo_ask_older") != 1 || strings.Contains(sent, "todo_ask_skip") {
		t.Fatalf("wrong input: %s", sent)
	}
	var watch, restored ScheduledRunDispatch
	watch.SetWatching(r, "mac", r.ID, false, "", 0)
	buf, err := json.Marshal(watch)
	if err != nil || json.Unmarshal(buf, &restored) != nil || restored.QuestionChecks != (checkBatch{"todo_ask_mine", "todo_ask_older"}) {
		t.Fatal("watch lost dispatched checks")
	}
	public, err := json.Marshal(historyResponse([]ScheduleRun{r}))
	if err != nil || strings.Contains(string(public), "todo_ask") {
		t.Fatal("internal checks leaked into run history")
	}
	for _, change := range []func(*Task){
		func(t *Task) { t.Visitor = true }, func(t *Task) { t.Repeat = RepeatOnce },
		func(t *Task) { t.PageID = "page" }, func(t *Task) { t.Space = "space" },
		func(t *Task) { t.SessionID = "external" }, func(t *Task) { t.FreshEachRun = true },
	} {
		other := task
		change(&other)
		if c.attachQuestionChecks(ctx, other, params) != (checkBatch{}) {
			t.Fatal("unrelated task was assigned checks")
		}
	}
}

func TestScheduledQuestionReceipts(t *testing.T) {
	for _, path := range []string{"watch", "reconnect", "prior"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, h, r := recoveredStateFixture(t, true, true)
				task := c.sched.Tasks[0]
				if path == "prior" {
					var items []proto.Item
					r, items = priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
					h.setItems(items...)
				}
				r.QuestionChecks = checkBatch{"todo_ask_pending"}
				c.sourceChecks.confirmed = func(context.Context, ScheduleRun) (bool, bool) { return false, true }
				c.sched.Runs = []ScheduleRun{r}
				if path == "watch" {
					c.SetTurnPoll(time.Millisecond)
					r.Phase = assistantwire.ScheduleAccepted
					c.sched.Runs[0] = r
					c.WatchScheduledRun(r, task, assistantwire.Device{ID: r.MachineID, Name: "mac", Online: true}, ScheduledRunWatch{rebuilt: true})
				} else {
					c.ReconcileRun(t.Context(), r.MachineID, r.SessionID)
				}
				synctest.Wait()
				got := c.sched.Runs[0]
				if got.Phase != assistantwire.ScheduleFailed || got.Status != RunFailed || got.Error == "" || c.sched.Tasks[0].StateNote != nil {
					t.Fatalf("missing receipt accepted: %s / %s (%s)", got.Phase, got.Status, got.Error)
				}
				if sends, _ := h.sendRecords(); len(sends) != 0 {
					t.Fatalf("replayed a completed turn %d times", len(sends))
				}
			})
		})
	}
}

func TestScheduledQuestionOriginAndLegacyKey(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	c, host, _ := newTransientHarness(t, "job", ctx)
	source := &turnOriginTestHost{Host: host}
	c.host = source
	task := Task{ID: "job", Title: "Patrol", Prompt: "Check", Enabled: true, Repeat: RepeatInterval, RunMachineID: "mac", RunSessionID: "chat", Tier: "standard", promptRunID: "run-one"}
	c.sched.Tasks = []Task{task}
	c.noteRunRound("mac", "chat", task.ID, task.GrantBasis(), task.promptRunID, now)
	key := c.OpenTaskStateDraftFor(task.ID, task.promptRunID)
	open := settlementPrompt(task, key, now)
	source.page = proto.TurnOriginPage{Items: makeCappedAssistantTail(), TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &open, UserItems: []proto.Item{open}}}
	check := func(want string) {
		t.Helper()
		runID, granted := c.QuestionCheckRun(ctx, "mac", "chat")
		if runID != want || granted != (want != "") {
			t.Fatalf("identity = %q, grant = %t, want %q", runID, granted, want)
		}
	}
	check("run-one")
	source.page.TurnOrigin.UserItems = append(source.page.TurnOrigin.UserItems, proto.Item{Role: "user", Kind: proto.KindText, Text: "owner joined"})
	check("")
	source.page.TurnOrigin.UserItems = []proto.Item{open}
	source.page.TurnOrigin.Complete = false
	check("")
	task.promptRunID = ""
	source.page = proto.TurnOriginPage{Items: []proto.Item{settlementPrompt(task, key, now)}}
	check("run-one")
	source.page.Fallback = true
	check("")
	source.page.Fallback = false
	source.page.Items[0] = settlementPrompt(task, c.OpenTaskStateDraftFor(task.ID, "other-run"), now)
	check("")
	task.promptRunID = "other-run"
	source.page.Items[0] = settlementPrompt(task, key, now)
	check("")
}

func TestScheduledQuestionUnreadableThenConfirmed(t *testing.T) {
	for _, path := range []string{"reconnect", "prior"} {
		t.Run(path, func(t *testing.T) {
			c, h, r := recoveredStateFixture(t, true, true)
			if path == "prior" {
				var items []proto.Item
				r, items = priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
				h.setItems(items...)
			}
			r.QuestionChecks = checkBatch{"todo_ask_pending"}
			c.sched.Runs = []ScheduleRun{r}
			readable := false
			c.sourceChecks.confirmed = func(context.Context, ScheduleRun) (bool, bool) { return readable, readable }
			c.ReconcileRun(t.Context(), r.MachineID, r.SessionID)
			if c.sched.Runs[0].Phase != assistantwire.ScheduleUnconfirmed || c.sched.Tasks[0].StateNote != nil {
				t.Fatal("receipt read error became a verdict")
			}
			readable = true
			c.ReconcileRun(t.Context(), r.MachineID, r.SessionID)
			if c.sched.Runs[0].Phase != assistantwire.ScheduleSucceeded || len(h.sendTimes) != 0 {
				t.Fatal("failed to confirm after recovery without replay")
			}
		})
	}
}

func TestScheduledQuestionWatcherUnreadable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h, r := recoveredStateFixture(t, true, true)
		r.QuestionChecks = checkBatch{"todo_ask_pending"}
		r.StateClaim.Bound = true
		r.Phase = assistantwire.ScheduleAccepted
		c.sched.Runs[0] = r
		c.sourceChecks.confirmed = func(context.Context, ScheduleRun) (bool, bool) { return false, false }
		c.SetTurnPoll(time.Millisecond)
		c.WatchScheduledRun(r, c.sched.Tasks[0], assistantwire.Device{ID: r.MachineID, Name: "mac", Online: true}, ScheduledRunWatch{rebuilt: true})
		if c.sched.Runs[0].Phase != assistantwire.ScheduleUnconfirmed {
			t.Fatalf("receipt read error became %s", c.sched.Runs[0].Phase)
		}
		c.sourceChecks.confirmed = func(context.Context, ScheduleRun) (bool, bool) { return true, true }
		c.ReconcileRun(t.Context(), r.MachineID, r.SessionID)
		if c.sched.Runs[0].Phase != assistantwire.ScheduleSucceeded || len(h.sendTimes) != 0 {
			t.Fatal("watcher outcome could not be confirmed without replay")
		}
	})
}
